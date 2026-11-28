package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xtls/xray-core/common/geodata"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf"
	"golang.org/x/net/proxy"
	"google.golang.org/protobuf/proto"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawgnet"
	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/util/wireguard"
)

// Start real client and server cores. A request to a documentation address
// returns the marker only after the protocol supplied the bound user's identity
// and Xray made a second dispatch through the pool's synthetic listener.
func TestClientEgressAcrossNativeProtocols(t *testing.T) {
	for _, protocol := range []model.Protocol{model.WireGuard, model.Hysteria, model.MASQUE} {
		t.Run(string(protocol), func(t *testing.T) {
			setupBulkDB(t)
			marker := startTuicRouteMarker(t, "member")
			udp, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := udp.LocalAddr().(*net.UDPAddr).Port
			_ = udp.Close()
			account := model.Client{Email: "owner@example.test", Enable: true, OutboundTag: new("xui-pool-7")}
			serverSettings := map[string]any{}
			serverStream := map[string]any{}
			clientSettings := map[string]any{"address": "127.0.0.1", "port": port}
			clientStream := map[string]any{}
			if protocol == model.WireGuard {
				serverKey, serverPub, err := wireguard.GenerateWireguardKeypair()
				if err != nil {
					t.Fatal(err)
				}
				account.PrivateKey, account.PublicKey, err = wireguard.GenerateWireguardKeypair()
				if err != nil {
					t.Fatal(err)
				}
				account.AllowedIPs = []string{"10.36.0.2/32"}
				serverSettings["secretKey"] = serverKey
				serverSettings["address"] = []string{"10.36.0.1/24"}
				serverSettings["noKernelTun"] = true
				clientSettings = map[string]any{
					"noKernelTun": true, "secretKey": account.PrivateKey, "address": []string{"10.36.0.2/32"},
					"peers": []any{map[string]any{"publicKey": serverPub, "endpoint": fmt.Sprintf("127.0.0.1:%d", port), "allowedIPs": []string{"0.0.0.0/0"}}},
				}
			} else {
				cert, key := writeTestCertificate(t)
				raw, err := os.ReadFile(cert)
				if err != nil {
					t.Fatal(err)
				}
				block, _ := pem.Decode(raw)
				// The client pins this exact certificate for the lifetime of the test server.
				serverStream = map[string]any{"network": protocol, "security": "tls", "tlsSettings": map[string]any{
					"alpn": []string{"h3"}, "certificates": []any{map[string]any{"certificateFile": cert, "keyFile": key, "oneTimeLoading": true}},
				}}
				clientStream = map[string]any{"network": protocol, "security": "tls", "tlsSettings": map[string]any{
					"alpn": []string{"h3"}, "serverName": "golden-fixture.test", "pinnedPeerCertSha256": fmt.Sprintf("%x", sha256.Sum256(block.Bytes)),
				}}
				if protocol == model.Hysteria {
					account.Auth = "hysteria-test-pass"
					serverSettings["version"], clientSettings["version"] = 2, 2
					serverStream["hysteriaSettings"] = map[string]any{"version": 2}
					clientStream["hysteriaSettings"] = map[string]any{"version": 2, "auth": account.Auth}
				} else {
					account.Password = "masque-test-pass"
					const path = "/.well-known/masque/ip/*/*/"
					serverSettings["address"] = []string{"10.36.0.1/24"}
					serverStream["masqueSettings"] = map[string]any{"path": path}
					clientStream["masqueSettings"] = map[string]any{"path": path, "user": account.Email, "pass": account.Password}
				}
			}
			serverSettings["clients"] = []model.Client{account}
			ib := mkInbound(t, port, protocol, string(mustJSON(t, serverSettings)))
			if err := database.GetDB().Model(ib).Updates(map[string]any{"listen": "127.0.0.1", "stream_settings": string(mustJSON(t, serverStream))}).Error; err != nil {
				t.Fatal(err)
			}
			if err := (&ClientService{}).SyncInbound(nil, ib.Id, []model.Client{account}); err != nil {
				t.Fatal(err)
			}
			startClientEgressTestPool(t, marker)
			clientOutbound := map[string]any{"protocol": protocol, "tag": "client", "settings": clientSettings, "streamSettings": clientStream}
			var clientConfig conf.Config
			if err := json.Unmarshal(mustJSON(t, map[string]any{"outbounds": []any{clientOutbound}}), &clientConfig); err != nil {
				t.Fatal(err)
			}
			clientBuilt, err := clientConfig.Build()
			if err != nil {
				t.Fatal(err)
			}
			client, err := core.New(clientBuilt)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			if err := client.Start(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			dest := xnet.TCPDestination(xnet.ParseAddress("192.0.2.8"), 19999)
			conn, err := core.Dial(ctx, client, dest)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			checkEgressMarker(t, conn)
		})
	}
}

func checkEgressMarker(t *testing.T, conn net.Conn) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	if _, err := io.WriteString(conn, tuicRoutingProbe); err != nil {
		t.Fatal(err)
	}
	want := "member:" + tuicRoutingProbe
	buf := make([]byte, len(want))
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != want {
		t.Fatalf("egress response %q: %v", buf, err)
	}
}

func startClientEgressTestPool(t *testing.T, marker string) {
	t.Helper()
	template := balancerTestConfig{}.build(t, freeLoopbackPort(t))
	template.Policy, template.Stats = []byte("{}"), []byte("{}")
	template.OutboundConfigs = mustJSON(t, []any{
		map[string]any{"tag": "unbound", "protocol": "blackhole"},
		map[string]any{"tag": "member", "protocol": "freedom", "settings": map[string]any{"redirect": marker, "finalRules": []any{map[string]string{"action": "allow"}}}},
	})
	template.RouterConfig = mustJSON(t, map[string]any{"rules": []any{
		map[string]any{"inboundTag": []string{"api"}, "outboundTag": "api"},
	}})
	if err := (&SettingService{}).saveSetting("xrayTemplateConfig", string(mustJSON(t, template))); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	if err := db.Create(&model.OutboundPool{Id: 7, Name: "native-protocols", Members: []string{"member"}}).Error; err != nil {
		t.Fatal(err)
	}
	health := model.OutboundHealth{Tag: "member", Healthy: true, DelayMs: 10, Stability: 1, CheckedAt: time.Now().UnixMilli(), SampleCount: 3}
	if err := db.Create(&health).Error; err != nil {
		t.Fatal(err)
	}
	candidate, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatal(err)
	}
	startIsolationCore(t, candidate)
	if err := publishTuicRelayReadiness(candidate); err != nil {
		t.Fatal(err)
	}
}

func TestClientEgressTUICPool(t *testing.T) {
	setupBulkDB(t)
	cert, key := writeTestCertificate(t)
	udp, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := udp.LocalAddr().(*net.UDPAddr).Port
	_ = udp.Close()
	account := model.Client{ID: "45852a9d-dd38-4619-90a8-cea7c64ef2fe", Email: "tuic-account", Password: "tuic-password", Enable: true, OutboundTag: new("xui-pool-7")}
	clients := []model.Client{account}
	ib := mkInbound(t, port, model.TUIC, string(mustJSON(t, map[string]any{"certificate": cert, "private_key": key, "clients": clients, "alpn": []string{"h3"}})))
	if err := database.GetDB().Model(ib).Update("listen", "127.0.0.1").Error; err != nil {
		t.Fatal(err)
	}
	if err := (&ClientService{}).SyncInbound(nil, ib.Id, clients); err != nil {
		t.Fatal(err)
	}
	startClientEgressTestPool(t, startTuicRouteMarker(t, "member"))
	instances, err := (&InboundService{}).DesiredTuicInstances()
	if err != nil || len(instances) != 1 {
		t.Fatalf("expected one TUIC instance: %v, %v", instances, err)
	}
	startTuicRouteServer(t, instances[0])
	peer := connectTuicRoutingClient(t, instances[0], account)
	for _, mode := range []string{"tcp", "native", "quic"} {
		probeTuicRoute(t, peer, mode, "member:"+tuicRoutingProbe)
	}
}

func TestClientEgressUserspaceAmneziaWGRelay(t *testing.T) {
	setupBulkDB(t)
	// The automatic per-peer IPv6 freedom outbound includes geoip:private.
	assets := t.TempDir()
	geoIP, err := proto.Marshal(&geodata.GeoIPList{Entry: []*geodata.GeoIP{{Code: "PRIVATE", Cidr: []*geodata.CIDR{{Ip: []byte{10, 0, 0, 0}, Prefix: 8}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "geoip.dat"), geoIP, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XRAY_LOCATION_ASSET", assets)
	account := model.Client{Email: "awg-owner", Enable: true, PublicKey: "peer-key", AllowedIPs: []string{"10.8.1.2/32", "fd86:ea04:1115::2/128"}, OutboundTag: new("xui-pool-7")}
	ib := amneziawgV6Inbound(7, "userspace-awg", "test-egress", []model.Client{account})
	if err := database.GetDB().Create(ib).Error; err != nil {
		t.Fatal(err)
	}
	if err := (&ClientService{}).SyncInbound(nil, ib.Id, []model.Client{account}); err != nil {
		t.Fatal(err)
	}
	startClientEgressTestPool(t, startTuicRouteMarker(t, "member"))
	addr := fmt.Sprintf("127.0.0.1:%d", amneziawgnet.SOCKSPortForInbound(ib.Id))
	dialer, err := proxy.SOCKS5("tcp", addr, &proxy.Auth{User: account.Email, Password: amneziawgnet.SocksPassword()}, &net.Dialer{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{"192.0.2.123:6697", "[2001:db8::ab]:6697"} {
		conn, err := dialer.Dial("tcp", dest)
		if err != nil {
			t.Fatal(err)
		}
		checkEgressMarker(t, conn)
		_ = conn.Close()
	}
}
