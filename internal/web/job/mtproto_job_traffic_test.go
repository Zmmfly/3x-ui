package job

import (
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/mtproto"
)

func TestMtprotoMixedTrafficMetering(t *testing.T) {
	desired := []mtproto.Instance{
		{Tag: "mixed", RouteThroughXray: true, DirectSecrets: []string{"native"}},
		{Tag: "legacy-routed", RouteThroughXray: true},
		{Tag: "legacy-direct"},
	}
	deltas := []mtproto.Traffic{
		{Tag: "mixed", Email: "native", Up: 10, Down: 20},
		{Tag: "mixed", Email: "assigned", Up: 30, Down: 40},
		{Tag: "legacy-routed", Email: "native", Up: 50, Down: 60},
		{Tag: "legacy-direct", Email: "assigned", Up: 70, Down: 80},
	}
	traffics, clients := mtprotoTraffic(desired, deltas)
	if len(traffics) != 2 || len(clients) != len(deltas) {
		t.Fatalf("received %d local totals and %d client deltas", len(traffics), len(clients))
	}
	for _, total := range traffics {
		switch total.Tag {
		case "mixed":
			if total.Up != 10 || total.Down != 20 {
				t.Fatalf("mixed inbound was metered twice: %+v", total)
			}
		case "legacy-direct":
			if total.Up != 70 || total.Down != 80 {
				t.Fatalf("native inbound total was lost: %+v", total)
			}
		default:
			t.Fatalf("Xray-routed inbound counted twice: %s", total.Tag)
		}
	}
	for i, client := range clients {
		if client.Email != deltas[i].Email || client.Up != deltas[i].Up || client.Down != deltas[i].Down {
			t.Fatalf("incorrect mtg client delta for %q", deltas[i].Email)
		}
	}
}
