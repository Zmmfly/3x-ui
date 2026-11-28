//go:build linux

package amneziawgkern

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	awgconn "github.com/amnezia-vpn/amneziawg-go/v3/conn"
	"github.com/amnezia-vpn/amneziawg-go/v3/device"
	"github.com/amnezia-vpn/amneziawg-go/v3/tun/netstack"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawg"
	"github.com/mhsanaei/3x-ui/v3/internal/amneziawgnet"
	"github.com/mhsanaei/3x-ui/v3/internal/util/wireguard"
)

func TestKernelPeerRelayEncryptedTCPUDP(t *testing.T) {
	if os.Getenv("XUI_KERNEL_EGRESS_E2E") != "1" {
		t.Skip("run in a NET_ADMIN/NET_RAW Linux container with --network none")
	}
	ifs, err := net.Interfaces()
	if err != nil || len(ifs) != 1 || ifs[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("this test needs an isolated loopback-only network namespace")
	}
	cmd := func(input, bin string, args ...string) {
		t.Helper()
		c := exec.CommandContext(t.Context(), bin, args...)
		c.Stdin = strings.NewReader(input)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s: %s (%v)", bin, out, err)
		}
	}
	const name = "xui-awg1"
	driver, tool := "wireguard", "wg"
	if os.Getenv("XUI_TEST_AWG_MODULE") == "1" {
		driver, tool = "amneziawg", "awg"
	}
	cmd("", "ip", "link", "add", name, "type", driver)
	t.Cleanup(func() { _ = exec.Command("ip", "link", "del", name).Run() })
	cmd("", "ip", "address", "add", "10.57.0.1/24", "dev", name)
	cmd("", "ip", "-6", "address", "add", "fd57::1/64", "dev", name, "nodad")
	cmd("", "ip", "link", "set", name, "mtu", "1380", "up")
	serverPriv, serverPub, err := wireguard.GenerateWireguardKeypair()
	if err != nil {
		t.Fatal(err)
	}
	inst := amneziawg.Instance{Id: 1, Tag: "awg", KernelMode: true, Address: []string{"10.57.0.1/24", "fd57::1/64"}, MTU: 1380}
	inst.KernelRelayPort = func() int { return amneziawgnet.SOCKSPortForInbound(1) }
	var clients []*netstack.Net
	cfg := "[Interface]\nPrivateKey = " + serverPriv + "\nListenPort = 51820\n"
	clientObfuscation := ""
	if driver == "amneziawg" {
		psk, err := wireguard.GenerateWireguardPSK()
		if err != nil {
			t.Fatal(err)
		}
		key, err := wireguard.KeyToHex(psk)
		if err != nil {
			t.Fatal(err)
		}
		cfg += "Jc = 4\nJmin = 40\nJmax = 70\nS1 = 20\nS2 = 30\nS3 = 20\nS4 = 20\nH1 = 1001\nH2 = 1002\nH3 = 1003\nH4 = 1004\nHeaderProtectionKey = " + psk + "\nContentPaddingAddition = 4-8\n"
		clientObfuscation = "jc=4\njmin=40\njmax=70\ns1=20\ns2=30\ns3=20\ns4=20\nh1=1001\nh2=1002\nh3=1003\nh4=1004\nheader_protection_key=" + key + "\ncontent_padding_addition=4-8\n"
		t.Log("AmneziaWG kernel test enabled junk packets, S1-S4 padding, nonstandard H1-H4, header protection and content padding")
	}
	for i, email := range []string{"alice", "bob"} {
		priv, pub, err := wireguard.GenerateWireguardKeypair()
		if err != nil {
			t.Fatal(err)
		}
		v4, v6 := fmt.Sprintf("10.57.0.%d", i+2), fmt.Sprintf("fd57::%d", i+2)
		inst.Peers = append(inst.Peers, amneziawg.Peer{Email: email, PublicKey: pub, AllowedIPs: []string{v4 + "/32", v6 + "/128"}, RouteThroughXray: i == 0})
		cfg += "\n[Peer]\nPublicKey = " + pub + "\nAllowedIPs = " + v4 + "/32, " + v6 + "/128\n"
		tun, client, err := netstack.CreateNetTUN([]netip.Addr{netip.MustParseAddr(v4), netip.MustParseAddr(v6)}, nil, 1380)
		if err != nil {
			t.Fatal(err)
		}
		d := device.NewDevice(tun, awgconn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
		t.Cleanup(d.Close)
		privHex, _ := wireguard.KeyToHex(priv)
		pubHex, _ := wireguard.KeyToHex(serverPub)
		if err := d.IpcSet(fmt.Sprintf("private_key=%s\n%spublic_key=%s\nendpoint=127.0.0.1:51820\nallowed_ip=0.0.0.0/0\nallowed_ip=::/0\n", privHex, clientObfuscation, pubHex)); err != nil {
			t.Fatal(err)
		}
		if err := d.Up(); err != nil {
			t.Fatal(err)
		}
		clients = append(clients, client)
	}
	path := filepath.Join(t.TempDir(), "wg.conf")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd("", tool, "setconf", name, path)
	apply := func() { cmd(relayTransaction(name, relayChain(inst, name)), "nft", "-f", "-") }
	apply()
	t.Cleanup(func() { _ = exec.Command("nft", "delete", "table", "inet", "xui_relay_xui_awg1").Run() })
	relay, err := amneziawgnet.StartKernelRelay(name, inst)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	// Unbound IPv4 traffic reaches the kernel's ordinary TCP and UDP
	// listeners at the original destination. Redirected flows reach markers
	// selected by Xray's authenticated user routing instead.
	direct := kernelMarker(t, "10.57.0.1", 'N')
	a, b := kernelMarker(t, "127.0.0.1", 'A'), kernelMarker(t, "127.0.0.1", 'B')
	settings, err := amneziawgnet.SocksInboundSettings([]string{"alice", "bob"}, amneziawgnet.KernelSocksPassword(inst.Id))
	if err != nil {
		t.Fatal(err)
	}
	xconf := map[string]any{"log": map[string]string{"loglevel": "warning"}, "inbounds": []any{map[string]any{"listen": "127.0.0.1", "port": amneziawgnet.SOCKSPortForInbound(1), "tag": "awg", "protocol": "socks", "settings": json.RawMessage(settings)}}, "outbounds": []any{map[string]any{"protocol": "freedom", "tag": "manual", "settings": map[string]string{"redirect": a.String()}}, map[string]any{"protocol": "freedom", "tag": "region-member", "settings": map[string]string{"redirect": b.String()}}}, "routing": map[string]any{"rules": []any{map[string]any{"inboundTag": []string{"awg"}, "user": []string{"alice"}, "outboundTag": "manual"}, map[string]any{"inboundTag": []string{"awg"}, "balancerTag": "region"}}, "balancers": []any{map[string]any{"tag": "region", "selector": []string{"region-member"}}}}}
	data, err := json.Marshal(xconf)
	if err != nil {
		t.Fatal(err)
	}
	xpath := filepath.Join(t.TempDir(), "xray.json")
	if err := os.WriteFile(xpath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	bin := os.Getenv("XRAY_E2E_BINARY")
	if bin == "" {
		t.Fatal("set XRAY_E2E_BINARY to the pinned Xray core")
	}
	x := exec.Command(bin, "run", "-c", xpath)
	x.Stdout, x.Stderr = os.Stdout, os.Stderr
	if err := x.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.Process.Kill(); _ = x.Wait() })
	until := time.Now().Add(5 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", amneziawgnet.SOCKSPortForInbound(1)), time.Second)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(until) {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	check := func(client *netstack.Net, network, host string, want byte) {
		t.Helper()
		target := net.JoinHostPort(host, strconv.Itoa(int(direct.Port())))
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		c, err := client.DialContext(ctx, network, target)
		if err != nil {
			t.Fatalf("%s %s want %c: %v", network, host, want, err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := c.Write([]byte("?")); err != nil {
			t.Fatal(err)
		}
		var got [1]byte
		if _, err := io.ReadFull(c, got[:]); err != nil || got[0] != want {
			t.Fatalf("%s %s want %c, got %q %v", network, host, want, got, err)
		}
	}
	for _, network := range []string{"tcp", "udp"} {
		check(clients[0], network, "10.57.0.1", 'A')
		check(clients[0], network, "fd57::1", 'A')
		check(clients[1], network, "10.57.0.1", 'N')
		check(clients[1], network, "fd57::1", 'B')
	}
	inst.RouteThroughXray = true
	apply()
	relay.Update(inst)
	for _, network := range []string{"tcp", "udp"} {
		check(clients[1], network, "10.57.0.1", 'B')
	}
	inst.RouteThroughXray = false
	apply()
	relay.Update(inst)
	for _, network := range []string{"tcp", "udp"} {
		check(clients[1], network, "10.57.0.1", 'N')
	}
}

func kernelMarker(t *testing.T, host string, marker byte) netip.AddrPort {
	t.Helper()
	l, err := net.Listen("tcp4", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	u, err := net.ListenPacket("udp4", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = u.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.SetDeadline(time.Now().Add(5 * time.Second))
				var b [1]byte
				if _, err := io.ReadFull(c, b[:]); err == nil {
					_, _ = c.Write([]byte{marker})
				}
			}()
		}
	}()
	go func() {
		var b [64]byte
		for {
			_, from, err := u.ReadFrom(b[:])
			if err != nil {
				return
			}
			_, _ = u.WriteTo([]byte{marker}, from)
		}
	}()
	return l.Addr().(*net.TCPAddr).AddrPort()
}
