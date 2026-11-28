package database

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestMigrateData_RetainsPoolIdentitiesPolicyAndHealthAcrossRoundtrip(t *testing.T) {
	dsn := os.Getenv("XUI_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("set XUI_TEST_PG_DSN to a disposable PostgreSQL database")
	}
	srcFile := filepath.Join(t.TempDir(), "before.db")
	src, err := gorm.Open(sqlite.Open(srcFile), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrationModels() {
		if err := src.AutoMigrate(m); err != nil {
			t.Fatal(err)
		}
	}
	region := "US"
	active := model.OutboundPool{Name: "Virginia", Region: &region, Members: []string{"node-alpha", "node-beta"}}
	retired := model.OutboundPool{Name: "retired", Members: []string{"old"}}
	policy := model.OutboundPoolPolicy{Id: 1, ProbeInterval: 59, AutoRegion: true, SubscriptionIds: []int{12, 3}}
	health := model.OutboundHealth{Tag: "node-alpha", CheckedAt: 2222, GeoUpdatedAt: 1111, Country: "US", IPv4: "192.0.2.51", Stability: 0.5}
	managed := model.NodeClientEgress{Channel: "4dda9ec4-f137-4e78-a744-7be5123fdc23", Routes: `[{"inbound":"telegram","user":"client","id":"2418d043-39bf-456a-8824-5c4eff45498d"}]`}
	client := model.ClientRecord{Email: "client", OutboundTag: "xui-pool-1"}
	inbound := model.Inbound{Tag: "telegram", Port: 8443, Protocol: model.MTProto}
	for _, row := range []any{&active, &retired, &policy, &health, &managed, &client, &inbound} {
		if err := src.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	const relayPort = 54093
	if err := src.Exec("UPDATE inbounds SET mtproto_client_egress_port = ? WHERE id = ?", relayPort, inbound.Id).Error; err != nil {
		t.Fatal(err)
	}
	if err := src.Delete(&retired).Error; err != nil {
		t.Fatal(err)
	}
	srcSQL, err := src.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := srcSQL.Close(); err != nil {
		t.Fatal(err)
	}
	if err := MigrateData(srcFile, dsn); err != nil {
		t.Fatal(err)
	}
	exported := filepath.Join(t.TempDir(), "after.db")
	if err := ExportPostgresToSQLite(dsn, exported); err != nil {
		t.Fatal(err)
	}
	dst, err := gorm.Open(sqlite.Open(exported), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	dstSQL, err := dst.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dstSQL.Close() })
	var copyRetired, copyActive model.OutboundPool
	if err := dst.Unscoped().First(&copyRetired, retired.Id).Error; err != nil || !copyRetired.DeletedAt.Valid {
		t.Fatalf("missing reserved, retired pool id %d after export: %+v (%v)", retired.Id, copyRetired, err)
	}
	if err := dst.First(&copyActive, active.Id).Error; err != nil || copyActive.Region == nil || *copyActive.Region != "US" || !slices.Equal(copyActive.Members, active.Members) {
		t.Fatalf("active pool after export: %+v (%v)", copyActive, err)
	}
	var copyPolicy model.OutboundPoolPolicy
	if err := dst.First(&copyPolicy, 1).Error; err != nil || copyPolicy.ProbeInterval != 59 || !copyPolicy.AutoRegion || !slices.Equal(copyPolicy.SubscriptionIds, policy.SubscriptionIds) {
		t.Fatalf("policy after export: %+v (%v)", copyPolicy, err)
	}
	var copyHealth model.OutboundHealth
	if err := dst.Where("tag = ?", health.Tag).First(&copyHealth).Error; err != nil || copyHealth != health {
		t.Fatalf("health after export: %+v (%v)", copyHealth, err)
	}
	var copyClient model.ClientRecord
	if err := dst.First(&copyClient, client.Id).Error; err != nil || copyClient.OutboundTag != client.OutboundTag {
		t.Fatalf("client exit after export: %q (%v)", copyClient.OutboundTag, err)
	}
	var copyManaged model.NodeClientEgress
	if err := dst.Where("channel = ?", managed.Channel).First(&copyManaged).Error; err != nil || copyManaged != managed {
		t.Fatalf("managed node policy changed after export (%v)", err)
	}
	var copyInbound model.Inbound
	if err := dst.First(&copyInbound, inbound.Id).Error; err != nil || copyInbound.MtprotoClientEgressPort == nil || *copyInbound.MtprotoClientEgressPort != relayPort {
		t.Fatalf("MTProto relay reservation changed after export (%v)", err)
	}
}
