package service

import (
	"bytes"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/mtproto"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// A config preview must never publish the live MTProto bridge password, even
// though both the preview and running Xray include ordinary SOCKS credentials.
func TestMTProtoConfigPreviewHidesOnlyGeneratedPasswords(t *testing.T) {
	setupBulkDB(t)
	const ordinary = "ordinary-SOCKS-password"
	template := isolationConfig(t, xray.InboundConfig{
		Protocol: "socks", Tag: "operator-socks", Listen: []byte(`"127.0.0.1"`), Port: freeLoopbackPort(t),
		Settings: []byte(`{"auth":"password","accounts":[{"user":".xui-mtg-control","pass":"` + ordinary + `"}]}`),
	})
	template.Policy = []byte(`{}`)
	template.Stats = []byte(`{}`)
	settings := &SettingService{}
	if err := settings.saveSetting("xrayTemplateConfig", string(mustJSON(t, template))); err != nil {
		t.Fatal(err)
	}
	if err := settings.saveSetting("defaultOutboundTag", "blocked"); err != nil {
		t.Fatal(err)
	}
	seedInboundConflict(t, "telegram", "127.0.0.1", freeLoopbackPort(t), model.MTProto, "",
		`{"clients":[{"email":"telegram-account","enable":true,"secret":"`+mtprotoTestSecretA+`"}]}`)
	ib := loadInboundByTag(t, "telegram")
	secret := []byte(mtproto.RelayPassword(ib.Id))
	preview, err := (&ServerService{}).GetConfigJson()
	if err != nil {
		t.Fatal(err)
	}
	view := mustJSON(t, preview)
	if bytes.Contains(view, secret) || !bytes.Contains(view, []byte(ordinary)) || !bytes.Contains(view, []byte("telegram-account")) {
		t.Fatal("preview must preserve usernames and operator credentials and hide the generated password")
	}
	runtimeConfig, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatal(err)
	}
	if count := bytes.Count(mustJSON(t, runtimeConfig), secret); count != 2 {
		t.Fatalf("runtime config used the generated password for %d accounts, want control and Telegram user", count)
	}
}
