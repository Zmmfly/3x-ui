package service

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/xray"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// Start the actual generated Xray and its managed Mihomo generation. The same imported SOCKS node has a closed remote port. Only the correct preceding hop can reach either of the two independently marked exits.
func TestCompiledPoolAndClashNodeUseIndependentUpstreams(t *testing.T) {
	binary := os.Getenv("XRAY_E2E_BINARY")
	if binary == "" || os.Getenv("XUI_MIHOMO_BIN") == "" {
		t.Skip("set XRAY_E2E_BINARY and XUI_MIHOMO_BIN for the full imported-node/pool chain test")
	}
	setupSettingTestDB(t)
	template, directPort, poolPort := chainPathTemplate(t, true)
	outbounds := template["outbounds"].([]any)
	native := outbounds[1].(map[string]any)["settings"].(map[string]any)["proxy"].(map[string]any)
	doc := fmt.Sprintf("proxies:\n- %s\n", mustJSON(t, native))
	source := serveOutboundSubscription(t, "source", func(int) string { return doc })
	subs := &OutboundSubscriptionService{}
	if _, err := subs.Refresh(source); err != nil {
		t.Fatal(err)
	}
	_, refs, err := subs.ActiveOutboundCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 {
		t.Fatalf("wanted one imported native node, got %d", len(refs))
	}
	var member, memberRef string
	for tag, ref := range refs {
		member, memberRef = tag, ref
	}
	template["outbounds"] = slices.DeleteFunc(outbounds, func(v any) bool { tag := v.(map[string]any)["tag"]; return tag == "leaf" || tag == "xui-pool-1" })
	delete(template, "xuiOutboundChains")
	rules := template["routing"].(map[string]any)["rules"].([]any)
	fromPool := rules[0].(map[string]any)
	delete(fromPool, "ruleTag")
	fromPool["outboundTag"] = member
	rules[1].(map[string]any)["outboundTag"] = member
	settings := &XraySettingService{}
	save := func() error { return settings.SaveXraySetting(string(mustJSON(t, template))) }
	if err := save(); err != nil {
		t.Fatal(err)
	}
	pools := &EgressPoolService{}
	pool, err := pools.Save(0, "fixture", []string{member})
	if err != nil {
		t.Fatal(err)
	}
	if err := pools.ApplyHealth([]model.OutboundHealth{{Tag: member, Healthy: true, CheckedAt: 1, Stability: 1, SampleCount: 1, DelayMs: 10}}); err != nil {
		t.Fatal(err)
	}
	fromPool["outboundTag"] = pool.Tag
	template["xuiOutboundChains"] = map[string]string{memberRef: "out:" + pool.Tag}
	if err := save(); err == nil || !strings.Contains(err.Error(), "outbound chain cycle") {
		t.Fatalf("template accepted a managed→pool→imported-member loop: %v", err)
	}
	template["xuiOutboundChains"] = map[string]string{memberRef: "out:member-hop", "out:" + pool.Tag: "out:pool-hop"}
	if err := save(); err != nil {
		t.Fatal(err)
	}
	cfg, plan, err := (&XrayService{}).compiledXrayConfig(false)
	if err != nil {
		t.Fatal(err)
	}
	if plan == nil {
		t.Fatal("managed core omitted the imported proxy")
	}
	finish, err := nativeOutbounds.Stage(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nativeOutbounds.Stop)
	binDir := t.TempDir()
	if err := os.Symlink(binary, filepath.Join(binDir, xray.GetBinaryName())); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XUI_BIN_FOLDER", binDir)
	core := xray.NewTestProcess(cfg, filepath.Join(binDir, "config.json"))
	if err := core.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Stop() })
	assertChainPath(t, directPort, "direct-member")
	assertChainPath(t, poolPort, "scoped-member")
}
