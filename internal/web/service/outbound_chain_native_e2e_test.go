package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	stats "github.com/xtls/xray-core/app/stats/command"
	"golang.org/x/net/proxy"

	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// The kernel can give a port on 127.0.0.1 whose number is already in use on
// 127.0.0.2 by another Xray's sendThrough socket. Hold both addresses and
// protocols for every listener until the child is about to open its config.
type chainTestPorts struct {
	sockets []io.Closer
}

func newChainTestPorts(t *testing.T) *chainTestPorts {
	t.Helper()
	if os.Getenv("XRAY_E2E_BINARY") == "" {
		t.Skip("set XRAY_E2E_BINARY to run the packaged Xray chain tests")
	}
	p := &chainTestPorts{}
	t.Cleanup(p.release)
	return p
}

func (p *chainTestPorts) port(t *testing.T) int {
	t.Helper()
	for range 64 {
		base, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := base.Addr().(*net.TCPAddr).Port
		second := net.JoinHostPort("127.0.0.2", strconv.Itoa(port))
		sockets := []io.Closer{base}
		other, err := net.Listen("tcp4", second)
		if err == nil {
			sockets = append(sockets, other)
			for _, addr := range []string{base.Addr().String(), second} {
				var udp net.PacketConn
				udp, err = net.ListenPacket("udp4", addr)
				if err != nil {
					break
				}
				sockets = append(sockets, udp)
			}
		}
		if err == nil {
			p.sockets = append(p.sockets, sockets...)
			return port
		}
		for _, socket := range sockets {
			socket.Close()
		}
		if errors.Is(err, syscall.EADDRNOTAVAIL) && runtime.GOOS != "linux" && runtime.GOOS != "android" {
			t.Skipf("this host has no second IPv4 loopback address: %v", err)
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatal(err)
		}
	}
	t.Fatal("could not reserve a loopback port for both TCP and UDP")
	return 0
}

func (p *chainTestPorts) release() {
	for _, socket := range p.sockets {
		socket.Close()
	}
	p.sockets = nil
}

// Run the same core binary as the panel. A race in the child must fail its Go
// test even when the proxy has already returned the expected payload.
func (p *chainTestPorts) startCore(t *testing.T, cfg *xray.Config, addr string) {
	t.Helper()
	bin := os.Getenv("XRAY_E2E_BINARY")
	dir := t.TempDir()
	bin, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, filepath.Join(dir, xray.GetBinaryName())); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XUI_BIN_FOLDER", dir)
	// Exercise the splice path even on a host configured to prefer readv.
	t.Setenv("xray.buf.splice", "enable")
	reportPrefix := filepath.Join(dir, "race")
	t.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" halt_on_error=1 atexit_sleep_ms=0 log_path="+reportPrefix))
	proc := xray.NewTestProcess(cfg, filepath.Join(dir, "config.json"))
	p.release()
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !proc.IsRunning() {
			t.Errorf("Xray exited during the test: %v (%s)", proc.GetErr(), proc.GetResult())
		} else if err := proc.Stop(); err != nil {
			t.Error(err)
		}
		reports, err := filepath.Glob(reportPrefix + ".*")
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range reports {
			report, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Errorf("Xray race detector:\n%s", report)
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp4", addr, 200*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		if time.Now().After(deadline) || !proc.IsRunning() {
			t.Fatalf("Xray listener %s: %v (%s)", addr, err, proc.GetResult())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// This uses only public Xray JSON. Each TCP exchange runs the SOCKS client's
// response goroutine at the same time as its freedom dialerProxy reads data.
func TestNativeSOCKSFreedomDialerProxy(t *testing.T) {
	ports := newChainTestPorts(t)
	client, udp, apiPort := ports.port(t), ports.port(t), ports.port(t)
	exit, forbidden := ports.port(t), ports.port(t)
	peer := startPoolPeer(t, 'N')
	addr := func(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }
	var cfg xray.Config
	// Only 127.0.0.2 may use a TCP exit. The client uses that source address,
	// so the request succeeds only if the preceding hop retains sendThrough=srcip.
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{
		"log":{"loglevel":"warning"},
		"api":{"tag":"api","listen":%q,"services":["StatsService"]},
		"policy":{"levels":{"0":{"statsUserUplink":true,"statsUserDownlink":true}}},"stats":{},
		"inbounds":[
			{"listen":"127.0.0.1","port":%d,"tag":"client","protocol":"socks","settings":{"auth":"password","accounts":[{"user":"meter","pass":"test"}]}},
			{"listen":"127.0.0.1","port":%d,"tag":"udp","protocol":"tunnel","settings":{"network":"udp","address":"127.0.0.1","port":1}},
			{"listen":"127.0.0.1","port":%d,"tag":"exit","protocol":"socks","settings":{"udp":true,"ip":"127.0.0.1"}},
			{"listen":"127.0.0.1","port":%d,"tag":"forbidden","protocol":"socks","settings":{}}
		],
		"outbounds":[
			{"tag":"drop","protocol":"blackhole"},
			{"tag":"leaf","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":%d}]},
			 "streamSettings":{"sockopt":{"dialerProxy":"hop"}}},
			{"tag":"restricted","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":%d}]},
			 "streamSettings":{"sockopt":{"dialerProxy":"hop"}}},
			{"tag":"hop","protocol":"freedom","sendThrough":"srcip","settings":{"finalRules":[{"action":"block","ip":["127.0.0.0/8"],"port":%d,"delay":0}]}},
			{"tag":"marker","protocol":"freedom","settings":{"redirect":%q}}
		],
		"routing":{"rules":[
			{"inboundTag":["client"],"port":2,"outboundTag":"restricted"},
			{"inboundTag":["client","udp"],"outboundTag":"leaf"},
			{"inboundTag":["exit","forbidden"],"network":"tcp","source":["127.0.0.2/32"],"outboundTag":"marker"},
			{"inboundTag":["exit"],"network":"udp","outboundTag":"marker"}
		]}
	}`, addr(apiPort), client, udp, exit, forbidden, exit, forbidden, forbidden, peer.addr)), &cfg); err != nil {
		t.Fatal(err)
	}
	ports.startCore(t, &cfg, addr(client))
	source := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2)}, Timeout: 2 * time.Second}
	request := func(port int, user *proxy.Auth, destination string) (byte, error) {
		d, err := proxy.SOCKS5("tcp4", addr(port), user, source)
		if err != nil {
			return 0, err
		}
		conn, err := d.Dial("tcp", destination)
		if err != nil {
			return 0, err
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := conn.Write([]byte{'?'}); err != nil {
			return 0, err
		}
		var got [1]byte
		_, err = io.ReadFull(conn, got[:])
		return got[0], err
	}
	user := &proxy.Auth{User: "meter", Password: "test"}
	const exchanges = 32
	for i := range exchanges {
		if got, err := request(client, user, addr(1)); err != nil || got != 'N' {
			t.Fatalf("TCP exchange %d got %q: %v", i, got, err)
		}
	}
	api := &xray.XrayAPI{}
	if err := api.Init(apiPort); err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	for _, direction := range []string{"uplink", "downlink"} {
		count, err := (*api.StatsServiceClient).GetStats(t.Context(), &stats.GetStatsRequest{Name: "user>>>meter>>>traffic>>>" + direction})
		if err != nil || count.GetStat().GetValue() != exchanges {
			t.Fatalf("user %s got %d bytes, want %d: %v", direction, count.GetStat().GetValue(), exchanges, err)
		}
	}
	if got, err := poolRequest("udp4", addr(udp), 3*time.Second); err != nil || got != 'N' {
		t.Fatalf("UDP exchange got %q: %v", got, err)
	}
	// Reach the second live exit directly, then require the parent's explicit
	// private-port rule to block that same peer when the leaf dials through it.
	if got, err := request(forbidden, nil, addr(2)); err != nil || got != 'N' {
		t.Fatalf("ACL control got %q: %v", got, err)
	}
	if got, err := request(client, user, addr(2)); err == nil {
		t.Fatalf("freedom finalRules permitted restricted peer, got %q", got)
	}
}
