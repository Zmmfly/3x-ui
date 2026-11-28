package sub

import (
	"encoding/json"
	"net/url"
	"slices"
	"testing"

	"github.com/goccy/go-yaml"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestManagedSOCKS5SubscriptionsPreserveEndpointAndCredentials(t *testing.T) {
	initSubDB(t)
	const email, password, subID = "alice@example", "p@/% :#", "socks-sub"
	ib := seedTunnelSubInbound(t, model.SOCKS5, "SOCKS", subID, email, `{"udp":true}`, 1080)
	if err := database.GetDB().Model(&model.ClientRecord{}).Where("email = ?", email).Update("password", password).Error; err != nil {
		t.Fatal(err)
	}
	seedHost(t, &model.Host{InboundId: ib.Id, Address: "2001:db8::1", Port: 8800, Remark: "v6"})
	service := NewSubService("")
	links, _, _, _, err := service.GetSubs(subID, "panel.example")
	if err != nil || len(links) != 1 {
		t.Fatalf("SOCKS links = %v, %v", links, err)
	}
	u, err := url.Parse(links[0])
	if err != nil {
		t.Fatal(err)
	}
	pwd, _ := u.User.Password()
	if u.Scheme != "socks5" || u.Host != "[2001:db8::1]:8800" || u.User.Username() != email || pwd != password || u.Fragment != "SOCKS-v6-"+email {
		t.Fatalf("unexpected SOCKS URL %q", links[0])
	}

	clash, _, err := NewSubClashService(false, "", false, service).GetClash(subID, "panel.example")
	if err != nil {
		t.Fatal(err)
	}
	var profile struct{ Proxies []map[string]any }
	if err := yaml.Unmarshal([]byte(clash), &profile); err != nil {
		t.Fatal(err)
	}
	if len(profile.Proxies) != 1 {
		t.Fatalf("Clash proxies = %v", profile.Proxies)
	}
	proxy := profile.Proxies[0]
	if proxy["type"] != "socks5" || proxy["username"] != email || proxy["password"] != password || proxy["server"] != "2001:db8::1" || proxy["udp"] != true {
		t.Fatalf("Clash SOCKS proxy = %+v", proxy)
	}
	raw, _, err := NewSubJsonService("", "", "", "", service).GetJson(subID, "panel.example", false)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Outbounds []struct {
			Protocol string
			Settings struct {
				Servers []struct {
					Address string
					Port    int
					Users   []struct{ User, Pass string }
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Outbounds) == 0 || config.Outbounds[0].Protocol != "socks" || len(config.Outbounds[0].Settings.Servers) != 1 {
		t.Fatalf("missing Xray SOCKS outbound: %s", raw)
	}
	server := config.Outbounds[0].Settings.Servers[0]
	if server.Address != "2001:db8::1" || server.Port != 8800 || len(server.Users) != 1 || server.Users[0].User != email || server.Users[0].Pass != password {
		t.Fatalf("Xray SOCKS settings = %+v", server)
	}

	seedHost(t, &model.Host{InboundId: ib.Id, SortOrder: 2, Address: "proxy.example", Remark: "second"})
	provider := NewLinkProvider()
	panelLinks, err := provider.SubLinksForSubId("panel.example", subID)
	if err != nil || len(panelLinks) != 2 {
		t.Fatalf("panel subLinks = %v, %v", panelLinks, err)
	}
	for i, wantHost := range []string{"[2001:db8::1]:8800", "proxy.example:1080"} {
		endpoint, err := url.Parse(panelLinks[i])
		if err != nil || endpoint.Host != wantHost || endpoint.Scheme != "socks5" {
			t.Fatalf("panel link %d = %q, want socks5 on %s", i, panelLinks[i], wantHost)
		}
	}
	if clientLinks := provider.LinksForClient("panel.example", ib, email); !slices.Equal(clientLinks, panelLinks) {
		t.Fatalf("client links = %v, subscription links = %v", clientLinks, panelLinks)
	}
}
