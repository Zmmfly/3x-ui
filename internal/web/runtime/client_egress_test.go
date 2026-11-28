package runtime

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mhsanaei/3x-ui/v3/internal/nodeegress"
	"github.com/mhsanaei/3x-ui/v3/internal/util/crypto"
)

func TestNodeClientEgressRequiresCapability(t *testing.T) {
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/panel/api/server/status" && r.URL.Path != "/panel/api/inbounds/list" {
			t.Errorf("unexpected request to old node: %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"success":true,"obj":[]}`)
	}))
	defer old.Close()
	r := NewRemote(nodeForPlainServer(t, old, "verify", "token"), nil)
	p := nodeegress.Policy{Channel: uuid.NewString()}
	if err := r.SyncClientEgress(t.Context(), p, 0); err != nil {
		t.Fatal("ordinary unbound legacy node failed", err)
	}
	p.Routes = []nodeegress.Route{{Inbound: "managed", User: "alice", ID: uuid.NewString()}}
	if err := r.SyncClientEgress(t.Context(), p, 1000); !errors.Is(err, nodeegress.ErrUnsupported) {
		t.Fatalf("bound legacy node: %v", err)
	}
	if err := r.CheckClientEgress(t.Context()); !errors.Is(err, nodeegress.ErrUnsupported) {
		t.Fatalf("opt-in on old node: %v", err)
	}
}

func TestNodeClientEgressStreamUsesNodeCredentials(t *testing.T) {
	ca, err := crypto.GenerateNodeCA("fixture")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := crypto.IssueClientCert(ca, "test master")
	if err != nil {
		t.Fatal(err)
	}
	master, err := tls.X509KeyPair(leaf.CertPEM, leaf.KeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	SetMasterClientCertProvider(func() (tls.Certificate, error) { return master, nil })
	t.Cleanup(func() { SetMasterClientCertProvider(nil) })
	for _, mode := range []string{"pin", "mtls"} {
		t.Run(mode, func(t *testing.T) {
			broker, err := nodeegress.NewBroker()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(broker.Close)
			channel := uuid.NewString()
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authorized := r.Header.Get("Authorization") == "Bearer token"
				if mode == "mtls" {
					authorized = len(r.TLS.VerifiedChains) > 0 && r.Header.Get("Authorization") == ""
				}
				if !authorized {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				if r.Header.Get("X-3x-Egress-Channel") != channel {
					http.NotFound(w, r)
					return
				}
				broker.ServeHTTP(w, r)
			})
			srv := httptest.NewUnstartedServer(handler)
			if mode == "mtls" {
				roots := x509.NewCertPool()
				if !roots.AppendCertsFromPEM(ca.CertPEM) {
					t.Fatal("invalid test CA")
				}
				srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
			}
			srv.StartTLS()
			t.Cleanup(srv.Close)
			n := nodeForServer(t, srv, mode, leafPinBase64(srv))
			if mode == "mtls" {
				n.ApiToken = ""
			}
			rt := NewRemote(n, nil)
			if mode == "mtls" {
				// Keep production's verified client-certificate configuration and add the
				// test server's CA to its trusted roots, independent of the host trust store.
				cfg, err := tlsConfigForNode(n)
				if err != nil {
					t.Fatal(err)
				}
				cfg.RootCAs = x509.NewCertPool()
				cfg.RootCAs.AddCert(srv.Certificate())
				rt.clientOnce.Do(func() { rt.client = &http.Client{Transport: newNodeTransport(cfg)} })
				t.Cleanup(rt.client.CloseIdleConnections)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			if stream, err := rt.openClientEgress(ctx, uuid.NewString()); err == nil || stream != nil {
				t.Fatal("unknown channel was accepted")
			}
			if mode == "pin" {
				bad := *n
				bad.PinnedCertSha256 = strings.Repeat("00", 32)
				if _, err := NewRemote(&bad, nil).openClientEgress(ctx, channel); err == nil {
					t.Fatal("incorrect server certificate pin was accepted")
				}
				bad = *n
				bad.ApiToken = "invalid"
				if _, err := NewRemote(&bad, nil).openClientEgress(ctx, channel); err == nil {
					t.Fatal("incorrect bearer was accepted")
				}
			}
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(broker.Port())))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			due, _ := ctx.Deadline()
			_ = conn.SetDeadline(due)
			stream, err := rt.openClientEgress(ctx, channel)
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			for _, direction := range []struct {
				src io.Writer
				dst io.Reader
			}{{conn, stream}, {stream, conn}} {
				if _, err := io.WriteString(direction.src, "roundtrip"); err != nil {
					t.Fatal(err)
				}
				var b [9]byte
				if _, err := io.ReadFull(direction.dst, b[:]); err != nil || string(b[:]) != "roundtrip" {
					t.Fatalf("authenticated bytes: %q %v", b, err)
				}
			}
		})
	}
}

func TestCurrentClientEgressSnapshotIsSerialized(t *testing.T) {
	r := &Remote{}
	resolved := errors.New("finished snapshot check")
	err := r.SyncCurrentClientEgress(t.Context(), func() (nodeegress.Policy, int, error) {
		if r.clientEgress.mu.TryLock() {
			r.clientEgress.mu.Unlock()
			t.Fatal("heartbeat read its snapshot outside the satellite publication lock")
		}
		return nodeegress.Policy{}, 0, resolved
	})
	if !errors.Is(err, resolved) {
		t.Fatalf("snapshot error was not returned: %v", err)
	}
}
