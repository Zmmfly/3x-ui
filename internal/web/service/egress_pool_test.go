package service

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestEgressPoolRegionsRespectSubscriptionScopeAndKeepIDAcrossIPChanges(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	template := model.Setting{Key: "xrayTemplateConfig"}
	if err := database.GetDB().Where(&template).Assign(model.Setting{Value: `{"outbounds":[{"tag":"a","protocol":"socks","settings":{"servers":[{"address":"192.0.2.1","port":1080}]}},{"tag":"xui-pool-1","protocol":"freedom"}]}`}).FirstOrCreate(&template).Error; err != nil {
		t.Fatal(err)
	}
	sub := model.OutboundSubscription{Url: "https://example.test/sub", Enabled: true, AllowPrivate: true, LastFetchedOutbounds: `[{"tag":"b","protocol":"socks","settings":{"servers":[{"address":"192.0.2.2","port":1080}]}}]`}
	if err := database.GetDB().Create(&sub).Error; err != nil {
		t.Fatal(err)
	}
	svc := EgressPoolService{}
	manual, err := svc.Save(0, "Manual", []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if manual.Id == 1 {
		t.Fatal("pool took an existing outbound's tag xui-pool-1")
	}
	_, err = svc.SetPolicy(model.OutboundPoolPolicy{ProbeInterval: 30, AutoRegion: true, SubscriptionIds: []int{sub.Id}})
	if err != nil {
		t.Fatal(err)
	}
	tags, err := svc.ProbeTags()
	if err != nil || !slices.Equal(tags, []string{"a", "b"}) {
		t.Fatalf("probe tags %v err %v", tags, err)
	}
	probe := func(tag, ip, region string, checked int64) model.OutboundHealth {
		return model.OutboundHealth{Tag: tag, IPv4: ip, Country: region, CheckedAt: checked, GeoUpdatedAt: checked, Healthy: true, Stability: 1, DelayMs: 20, SampleCount: 1}
	}
	if err := svc.ApplyHealth([]model.OutboundHealth{probe("a", "192.0.2.3", "CA", 20), probe("b", "192.0.2.4", "DE", 20)}); err != nil {
		t.Fatal(err)
	}
	region := func(country string) model.OutboundPool {
		t.Helper()
		rows, err := svc.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range rows {
			if p.Region != nil && *p.Region == country {
				return p
			}
		}
		t.Fatalf("missing country %s in %v", country, rows)
		return model.OutboundPool{}
	}
	first := region("DE")
	if !slices.Equal(first.Members, []string{"b"}) {
		t.Fatal(first)
	}
	if err := svc.ApplyHealth([]model.OutboundHealth{probe("b", "192.0.2.5", "CA", 25), probe("b", "192.0.2.4", "DE", 15)}); err != nil {
		t.Fatal(err)
	}
	if de := region("DE"); de.Id != first.Id || len(de.Members) != 0 {
		t.Fatal(de)
	}
	if ca := region("CA"); !slices.Equal(ca.Members, []string{"b"}) {
		t.Fatal(ca)
	}
	if err := svc.ApplyHealth([]model.OutboundHealth{probe("b", "192.0.2.6", "DE", 30)}); err != nil {
		t.Fatal(err)
	}
	if de := region("DE"); de.Id != first.Id || !slices.Equal(de.Members, []string{"b"}) {
		t.Fatal(de)
	}
	// Changing only the timestamp of a healthy single-member probe must not
	// regenerate the panel's potentially large runtime configuration.
	isNeedXrayReconcile.Store(false)
	t.Cleanup(func() { isNeedXrayReconcile.Store(false) })
	if err := svc.ApplyHealth([]model.OutboundHealth{probe("b", "192.0.2.6", "DE", 31)}); err != nil {
		t.Fatal(err)
	}
	if isNeedXrayReconcile.Load() {
		t.Fatal("identical pool weights requested a new core configuration")
	}
	if _, err := svc.SetPolicy(model.OutboundPoolPolicy{ProbeInterval: 60}); err != nil {
		t.Fatal(err)
	}
	if de := region("DE"); len(de.Members) != 0 || de.Id != first.Id {
		t.Fatal(de)
	}
	if err := svc.Delete(manual.Id); err != nil {
		t.Fatal(err)
	}
	runtime, err := svc.RuntimePools()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range runtime {
		if p.Id == manual.Id && len(p.Members) == 0 {
			return
		}
	}
	t.Fatalf("removal failed to leave a closed handler for %s: %v", manual.Tag, runtime)
}

func TestPoolTagCannotBeReclaimedByTemplateOrSubscriptionAfterRetirement(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	tpl := model.Setting{Key: "xrayTemplateConfig"}
	if err := database.GetDB().Where(&tpl).Assign(model.Setting{Value: `{"outbounds":[{"tag":"edge","protocol":"socks","settings":{"servers":[{"address":"192.0.2.2","port":1080}]}}]}`}).FirstOrCreate(&tpl).Error; err != nil {
		t.Fatal(err)
	}
	svc := EgressPoolService{}
	pool, err := svc.Save(0, "Retired", []string{"edge"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(pool.Id); err != nil {
		t.Fatal(err)
	}
	template := fmt.Sprintf(`{"outbounds":[{"tag":%q,"protocol":"freedom"}]}`, pool.Tag)
	if err := (&XraySettingService{}).SaveXraySetting(template); err == nil || !strings.Contains(err.Error(), pool.Tag) {
		t.Fatalf("reusing retired pool tag %q in template: %v", pool.Tag, err)
	}
	if used := (&OutboundSubscriptionService{}).reservedExternalTags(0); !used[pool.Tag] {
		t.Fatalf("subscription can claim retired pool %q", pool.Tag)
	}
}
