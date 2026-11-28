package job

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestAWGPeerChainDoesNotDialDirectlyBeforeCoreStarts(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	settings := map[string]any{
		"address": []string{"10.204.0.2/32"},
		"peers":   []any{map[string]any{"publicKey": "peer", "allowedIPs": []string{"0.0.0.0/0"}, "endpoint": "127.0.0.1:51989"}},
	}
	config, err := json.Marshal(map[string]any{
		"xuiOutboundChains": map[string]string{"out:chained": "out:parent"},
		"outbounds": []any{
			map[string]any{"tag": "unchanged", "protocol": "amneziawg", "settings": settings},
			map[string]any{"tag": "chained", "protocol": "amneziawg", "settings": settings},
			map[string]any{
				"tag": "native-parent", "protocol": "amneziawg", "settings": settings,
				"streamSettings": map[string]any{"sockopt": map[string]any{"dialerProxy": "parent"}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Create(&model.Setting{Key: "xrayTemplateConfig", Value: string(config)}).Error; err != nil {
		t.Fatal(err)
	}
	devices, err := NewAmneziaWGJob().desiredOutboundInstances()
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].Instance.Tag != "unchanged" {
		t.Fatal("a chained device entered the direct startup path or an unrelated device was removed")
	}
}
