package service

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestEgressPoolWritesCheckChainsBeforeCommit(t *testing.T) {
	setupSettingTestDB(t)
	t.Cleanup(func() { isNeedXrayReconcile.Store(false) })
	settings := XraySettingService{}
	nodes := []map[string]any{}
	for _, tag := range []string{"good", "bad"} {
		nodes = append(nodes, map[string]any{"tag": tag, "protocol": "socks", "settings": map[string]any{
			"servers": []any{map[string]any{"address": "192.0.2.1", "port": 1080}},
		}})
	}
	saveTemplate := func(parent string) {
		t.Helper()
		if parent != "" {
			nodes[1]["streamSettings"] = map[string]any{"sockopt": map[string]string{"dialerProxy": parent}}
		}
		content, err := json.Marshal(map[string]any{"outbounds": nodes})
		if err != nil {
			t.Fatal(err)
		}
		if err := settings.SaveXraySetting(string(content)); err != nil {
			t.Fatal(err)
		}
	}
	saveTemplate("")
	svc := EgressPoolService{}
	manual, err := svc.Save(0, "Original name", []string{"good"})
	if err != nil {
		t.Fatal(err)
	}
	saveTemplate(manual.Tag)
	if _, err := svc.Save(manual.Id, "Cyclic edit", []string{"bad"}); err == nil || !strings.Contains(err.Error(), "outbound chain cycle") {
		t.Errorf("manual update that closes a loop returned %v", err)
	}
	pools, err := svc.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(pools) != 1 || pools[0].Name != manual.Name || !slices.Equal(pools[0].Members, []string{"good"}) {
		t.Fatalf("failed manual update did not roll back: %+v", pools)
	}
	if _, err := svc.SetPolicy(model.OutboundPoolPolicy{AutoRegion: true, ProbeInterval: 30}); err != nil {
		t.Fatal(err)
	}
	sample := func(tag string, at int64) model.OutboundHealth {
		return model.OutboundHealth{Tag: tag, Healthy: true, Stability: 1, DelayMs: 20, Country: "DE", IPv4: "192.0.2.2", CheckedAt: at, GeoUpdatedAt: at}
	}
	if err := svc.ApplyHealth([]model.OutboundHealth{sample("good", 1)}); err != nil {
		t.Fatal(err)
	}
	pools, err = svc.List()
	if err != nil || len(pools) != 2 || pools[1].Region == nil {
		t.Fatalf("creating region from a healthy member: %+v, %v", pools, err)
	}
	region := pools[1]
	saveTemplate(region.Tag)
	isNeedXrayReconcile.Store(false)
	for at := int64(1); at <= 2; at++ {
		if err := svc.ApplyHealth([]model.OutboundHealth{sample("bad", at)}); err != nil {
			t.Fatal(err)
		}
		status, err := svc.State()
		if err != nil {
			t.Fatal(err)
		}
		pool := status.Pools[1]
		if pool.Tag != region.Tag || !slices.Equal(pool.Members, []string{"good"}) || status.Health["bad"].CheckedAt != at {
			t.Fatalf("country pool %s has members %v; bad node observation %+v", pool.Tag, pool.Members, status.Health["bad"])
		}
		if isNeedXrayReconcile.Load() {
			t.Fatal("rejecting a cyclic region candidate changed the runtime configuration")
		}
	}
}
