package job

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service/outbound"
)

func TestPoolHealthTracksStabilityJitterAndMeasuredLoad(t *testing.T) {
	result := &outbound.TestOutboundResult{Tag: "node", Success: true, Delay: 20, HTTPStatus: 204}
	first := updatePoolHealth(model.OutboundHealth{}, result, 10_000, 600)
	if !first.Healthy || first.Stability != 1 || first.SampleCount != 1 || first.LoadBps != 0 || first.DelayMs != 20 {
		t.Fatalf("first: %+v", first)
	}
	first.Country, first.IPv4, first.GeoUpdatedAt = "NL", "198.51.100.10", 10_000
	result.HTTPStatus = 503
	down := updatePoolHealth(first, result, 15_000, 1100)
	if down.Healthy || down.Stability != 0.5 || down.LoadBps != 100 || down.Country != "NL" || down.GeoUpdatedAt != 10_000 {
		t.Fatalf("down: %+v", down)
	}
	result.HTTPStatus, result.Delay = 204, 50
	up := updatePoolHealth(down, result, 20_000, 22)
	if !up.Healthy || math.Abs(up.Stability-2.0/3.0) > 1e-10 || up.JitterMs != 10 || up.LoadBps != 0 || up.TrafficBytes != 22 {
		t.Fatalf("recovery after counter reset: %+v", up)
	}
}

func TestDuePoolNodesFairAcrossBatches(t *testing.T) {
	health := map[string]model.OutboundHealth{"slow": {CheckedAt: 2_000}, "first": {CheckedAt: 1_000}, "fresh": {CheckedAt: 9_000}, "on-cadence": {CheckedAt: 5_030}}
	tags := []string{"slow", "fresh", "new-b", "on-cadence", "first", "new-a"}
	if got := duePoolNodes(tags, health, time.UnixMilli(10_000), 5*time.Second); !slices.Equal(got, []string{"new-a", "new-b", "first", "slow", "on-cadence"}) {
		t.Fatalf("due: %v", got)
	}
}
