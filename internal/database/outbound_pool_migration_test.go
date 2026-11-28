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
	for _, row := range []any{&active, &retired, &policy, &health} {
		if err := src.Create(row).Error; err != nil {
			t.Fatal(err)
		}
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
}
