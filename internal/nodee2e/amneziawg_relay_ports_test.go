package nodee2e

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/amnezia-vpn/amneziawg-go/v3/tun/netstack"

	"github.com/mhsanaei/3x-ui/v3/internal/util/wireguard"
)

// Both databases give their first local AWG interface the same inbound ID.
// Its loopback SOCKS relay still belongs exclusively to that panel/core.
func TestManagedEmbeddedAmneziaWGRelayIsolation(t *testing.T) {
	exerciseManagedNodeClientEgress(t, panelBinary(t), false, embeddedPeer)
}

func exerciseAmneziaRelayIsolation(t *testing.T, master, node *panel, nodeID int, pool string, echo int) {
	t.Helper()
	add := func(email, subnet, ip, exit string, remote bool) (*netstack.Net, int) {
		serverPriv, serverPub, err := wireguard.GenerateWireguardKeypair()
		if err != nil {
			t.Fatal(err)
		}
		clientPriv, clientPub, err := wireguard.GenerateWireguardKeypair()
		if err != nil {
			t.Fatal(err)
		}
		port := freePort(t)
		srv := map[string]any{"privateKey": serverPriv, "publicKey": serverPub, "subnetIp": subnet, "subnetCidr": 24, "mtu": 1380, "jc": 4, "jmin": 40, "jmax": 70, "s1": 20, "s2": 30, "s3": 20, "s4": 20, "h1": "1001", "h2": "1002", "h3": "1003", "h4": "1004"}
		clients := []any{map[string]any{"email": email, "privateKey": clientPriv, "publicKey": clientPub, "allowedIPs": []string{ip + "/32"}, "enable": true, "outboundTag": exit}}
		raw, _ := json.Marshal(map[string]any{"clients": clients, "server": srv})
		body := map[string]any{"remark": email, "protocol": "amneziawg", "enable": true, "port": port, "listen": "127.0.0.1", "settings": string(raw), "streamSettings": "{}", "sniffing": "{}"}
		physical := master
		if remote {
			body["nodeId"] = nodeID
			physical = node
		}
		master.call(http.MethodPost, "/panel/api/inbounds/add", body)
		var id int
		eventually(t, 40*time.Second, "AWG peer on its panel", func() (bool, string) {
			ib, ok := physical.inboundOnPort(port)
			id = ib.Id
			return ok && id > 0, "waiting for inbound"
		})
		return newAmneziaPeer(t, clientPriv, serverPub, port, ip), id
	}
	target := net.JoinHostPort("192.0.2.51", strconv.Itoa(echo))
	local, masterID := add("local-awg", "10.101.4.0", "10.101.4.2", "master-default", false)
	wait := func(peer *netstack.Net, source string) {
		t.Helper()
		for _, nw := range []string{"tcp", "udp"} {
			eventually(t, 50*time.Second, nw+" AWG reaches "+source, func() (bool, string) {
				got, err := amneziaPeerExchange(t, peer, target, nw)
				return got == source && err == nil, fmt.Sprintf("%s %v", got, err)
			})
		}
	}
	wait(local, "127.0.0.3")
	t.Log("single panel: encrypted TCP and UDP used its own egress")
	remote, nodeLocalID := add("remote-awg", "10.101.5.0", "10.101.5.2", pool, true)
	if masterID != nodeLocalID {
		t.Fatalf("fixture must use the same local AWG id: %d vs %d", masterID, nodeLocalID)
	}
	wait(remote, "127.0.0.2")
	t.Log("both panels active: encrypted satellite TCP and UDP reached the master pool")
	// SO_REUSEPORT chooses a listener per flow. A single successful connection
	// would miss intermittent cross-panel authentication failures.
	type endpoint struct {
		name   string
		peer   *netstack.Net
		source string
	}
	for _, ep := range []endpoint{{"master", local, "127.0.0.3"}, {"satellite", remote, "127.0.0.2"}} {
		for _, nw := range []string{"tcp", "udp"} {
			for attempt := range 12 {
				got, err := amneziaPeerExchange(t, ep.peer, target, nw)
				if got != ep.source || err != nil {
					t.Fatalf("%s encrypted %s attempt %d: source=%q, want %s, error=%v", ep.name, nw, attempt, got, ep.source, err)
				}
			}
		}
	}
}
