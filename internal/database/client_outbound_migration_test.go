package database

import (
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestLegacyClientsInheritDefaultOutboundAfterMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x-ui.db")
	legacy, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"CREATE TABLE clients (id INTEGER PRIMARY KEY, email TEXT NOT NULL, sub_id TEXT)",
		"INSERT INTO clients (id, email, sub_id) VALUES (8, 'legacy', 'stable-sub')",
	} {
		if err := legacy.Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
	handle, err := legacy.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	if err := InitDB(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = CloseDB() })
	read := func() model.ClientRecord {
		t.Helper()
		var record model.ClientRecord
		if err := GetDB().First(&record, 8).Error; err != nil {
			t.Fatal(err)
		}
		return record
	}
	if row := read(); row.Email != "legacy" || row.SubID != "stable-sub" || row.OutboundTag != "" {
		t.Fatalf("migrated row %q %q %q", row.Email, row.SubID, row.OutboundTag)
	}
	if err := GetDB().Model(&model.ClientRecord{}).Where("id = ?", 8).UpdateColumn("outbound_tag", "xui-pool-17").Error; err != nil {
		t.Fatal(err)
	}
	if err := CloseDB(); err != nil {
		t.Fatal(err)
	}
	if err := InitDB(path); err != nil {
		t.Fatal(err)
	}
	if row := read(); row.OutboundTag != "xui-pool-17" {
		t.Fatalf("lost stored binding after reboot: %q", row.OutboundTag)
	}
}
