package nodee2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	awgconn "github.com/amnezia-vpn/amneziawg-go/v3/conn"
	"github.com/amnezia-vpn/amneziawg-go/v3/device"
	"github.com/amnezia-vpn/amneziawg-go/v3/tun/netstack"

	"github.com/mhsanaei/3x-ui/v3/internal/nodeegress"
	"github.com/mhsanaei/3x-ui/v3/internal/util/wireguard"
)

func TestManagedKernelPeerEgress(t *testing.T) {
	if os.Getenv("XUI_KERNEL_EGRESS_E2E") != "1" {
		t.Skip("run in an isolated VM with the AmneziaWG kernel module")
	}
	ifs, err := net.Interfaces()
	if err != nil || len(ifs) != 1 || ifs[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("requires a loopback-only test guest")
	}
	exerciseManagedNodeClientEgress(t, panelBinary(t), false, kernelPeer)
}

func exerciseKernelPeerPolicy(t *testing.T, master, node *panel, nodeID int, pool string) {
	t.Helper()
	priv, pub, err := wireguard.GenerateWireguardKeypair()
	if err != nil {
		t.Fatal(err)
	}
	cpriv, cpub, err := wireguard.GenerateWireguardKeypair()
	if err != nil {
		t.Fatal(err)
	}
	const email = "kernel-client"
	port := freePort(t)
	srv := map[string]any{"privateKey": priv, "publicKey": pub, "kernelMode": true, "subnetIp": "10.57.0.0", "subnetCidr": 24, "externalInterface": "lo", "mtu": 1380, "jc": 4, "jmin": 40, "jmax": 70, "s1": 20, "s2": 30, "s3": 20, "s4": 20, "h1": "1001", "h2": "1002", "h3": "1003", "h4": "1004"}
	clients := []any{map[string]any{"email": email, "privateKey": cpriv, "publicKey": cpub, "allowedIPs": []string{"10.57.0.2/32"}, "enable": true}}
	raw, _ := json.Marshal(map[string]any{"server": srv, "clients": clients})
	master.call(http.MethodPost, fmt.Sprintf("/panel/api/nodes/probe/%d", nodeID), nil)
	master.call(http.MethodPost, "/panel/api/inbounds/add", map[string]any{"nodeId": nodeID, "remark": "kernel routing", "port": port, "protocol": "amneziawg", "enable": true, "settings": string(raw), "streamSettings": "{}", "sniffing": "{}"})
	var ib inboundView
	eventually(t, 25*time.Second, "satellite kernel interface serves the peer", func() (bool, string) {
		var ok bool
		ib, ok = node.inboundOnPort(port)
		if !ok {
			return false, "no local row"
		}
		_, err := net.InterfaceByName(fmt.Sprintf("xui-awg%d", ib.Id))
		return err == nil, fmt.Sprint(err)
	})
	// Run the same kernel lookup protocol as a real remote client.
	client := newAmneziaPeer(t, cpriv, pub, port, "10.57.0.2")
	target := kernelSourceEcho(t)
	exchange := func(network string) (string, error) { return amneziaPeerExchange(t, client, target, network) }
	want := func(source string) {
		t.Helper()
		for _, network := range []string{"tcp", "udp"} {
			attempts := 0
			eventually(t, 10*time.Second, network+" after acknowledged policy", func() (bool, string) {
				attempts++
				got, err := exchange(network)
				if err != nil {
					return false, err.Error()
				}
				if got != source {
					t.Fatalf("successful %s flow after acknowledgement got %q, want %q", network, got, source)
				}
				return true, got
			})
			t.Logf("%s flow observed expected source %s on attempt %d", network, source, attempts)
		}
	}
	guard := func(want bool) {
		t.Helper()
		table := fmt.Sprintf("xui_relay_xui_awg%d", ib.Id)
		out, err := exec.Command("nft", "list", "tables").CombinedOutput()
		if err != nil || strings.Contains(string(out), "table inet "+table) != want {
			t.Fatalf("capture guard %s after acknowledged update: %s %v, wanted installed=%v", table, out, err, want)
		}
		if want {
			rules, err := exec.Command("nft", "list", "table", "inet", table).CombinedOutput()
			if err != nil || !strings.Contains(string(rules), "10.57.0.2 drop") {
				t.Fatalf("missing authenticated peer capture rule after ACK: %s %v", rules, err)
			}
		}
	}
	settings := func(p *panel, target string) {
		t.Helper()
		o := egressJSON[map[string]any](t, p.call(http.MethodPost, "/panel/api/setting/all", nil))
		o["defaultOutboundTag"] = target
		p.call(http.MethodPost, "/panel/api/setting/update", o)
	}
	guard(false)
	want("10.57.0.2")
	// Local settings on a running satellite change the actual nft/packet
	// path before this HTTP request returns, independent of the 10s job.
	settings(node, "direct")
	guard(true)
	want("127.0.0.9")
	settings(node, "")
	guard(false)
	want("10.57.0.2")
	node.call(http.MethodPost, "/panel/api/clients/update/"+email, map[string]any{"outboundTag": "direct"})
	guard(true)
	want("127.0.0.9")
	node.call(http.MethodPost, "/panel/api/clients/update/"+email, map[string]any{"outboundTag": ""})
	guard(false)
	want("10.57.0.2")
	// The first node-sync ACK must guard native traffic even before the
	// master opens the matching reverse tunnel.
	ch := newUUID("orphan-channel")
	route := nodeegress.Route{Inbound: ib.Tag, User: email, ID: newUUID("orphan-route")}
	node.call(http.MethodPost, "/panel/api/clientEgress/policy", nodeegress.Policy{Channel: ch, Routes: []nodeegress.Route{route}})
	guard(true)
	for _, network := range []string{"tcp", "udp"} {
		if got, err := exchange(network); err == nil || got != "" {
			t.Fatalf("first orphaned %s transfer escaped the satellite: %q, %v", network, got, err)
		}
	}
	node.call(http.MethodPost, "/panel/api/clientEgress/policy", nodeegress.Policy{Channel: ch})
	guard(false)
	want("10.57.0.2")
	master.call(http.MethodPost, "/panel/api/clients/update/"+email, map[string]any{"outboundTag": pool})
	guard(true)
	want("127.0.0.2")
	master.call(http.MethodPost, "/panel/api/clients/update/"+email, map[string]any{"outboundTag": ""})
	guard(false)
	want("10.57.0.2")
	settings(master, pool)
	guard(true)
	want("127.0.0.2")
	settings(master, "")
	guard(false)
	want("10.57.0.2")
}

func newAmneziaPeer(t *testing.T, cpriv, pub string, port int, clientIP string) *netstack.Net {
	t.Helper()
	tun, client, err := netstack.CreateNetTUN([]netip.Addr{netip.MustParseAddr(clientIP)}, nil, 1380)
	if err != nil {
		t.Fatal(err)
	}
	d := device.NewDevice(tun, awgconn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
	t.Cleanup(d.Close)
	privHex, _ := wireguard.KeyToHex(cpriv)
	pubHex, _ := wireguard.KeyToHex(pub)
	if err := d.IpcSet(fmt.Sprintf("private_key=%s\njc=4\njmin=40\njmax=70\ns1=20\ns2=30\ns3=20\ns4=20\nh1=1001\nh2=1002\nh3=1003\nh4=1004\npublic_key=%s\nendpoint=127.0.0.1:%d\nallowed_ip=0.0.0.0/0\n", privHex, pubHex, port)); err != nil {
		t.Fatal(err)
	}
	if err := d.Up(); err != nil {
		t.Fatal(err)
	}
	return client
}

func amneziaPeerExchange(t *testing.T, client *netstack.Net, target, network string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	conn, err := client.DialContext(ctx, network, target)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	due, _ := ctx.Deadline()
	conn.SetDeadline(due)
	if _, err := conn.Write([]byte("?")); err != nil {
		return "", err
	}
	var buf [64]byte
	n, err := conn.Read(buf[:])
	return string(buf[:n]), err
}

func kernelSourceEcho(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp4", "10.57.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u, err := net.ListenPacket("udp4", l.Addr().String())
	if err != nil {
		l.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close(); _ = u.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var b [1]byte
				c.SetDeadline(time.Now().Add(4 * time.Second))
				if _, err := c.Read(b[:]); err == nil {
					_, _ = c.Write([]byte(c.RemoteAddr().(*net.TCPAddr).IP.String()))
				}
			}()
		}
	}()
	go func() {
		var b [64]byte
		for {
			_, a, err := u.ReadFrom(b[:])
			if err != nil {
				return
			}
			_, _ = u.WriteTo([]byte(a.(*net.UDPAddr).IP.String()), a)
		}
	}()
	return net.JoinHostPort("10.57.0.1", strconv.Itoa(l.Addr().(*net.TCPAddr).Port))
}
