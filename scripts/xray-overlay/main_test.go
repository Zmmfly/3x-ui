package main

import (
	"archive/zip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/sumdb/dirhash"
)

func TestPrepareVerifiesSourceArchiveAndLinuxPatch(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "core.zip")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	const module = "example.com/core"
	const version = "v1.0.0"
	w, err := z.Create(module + "@" + version + "/proxy/proxy.go")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("package proxy\n")); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	sum, err := dirhash.HashZip(archive, dirhash.Hash1)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := json.Marshal(map[string]string{"Path": module, "Version": version, "Zip": archive})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, sum, patch, wantError string }{
		{"changed source", "h1:changed", "../xray-chain-readv.patch", "source archive checksum"},
		{"changed patch", sum, archive, "Linux patch checksum"},
		{"verified overlay", sum, "../xray-chain-readv.patch", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			if err := os.WriteFile(filepath.Join(work, "download.json"), metadata, 0o600); err != nil {
				t.Fatal(err)
			}
			err := prepare(work, tc.sum, "linux", tc.patch)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("expected %q, got %v", tc.wantError, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(work, "overlay.json"))
			if err != nil {
				t.Fatal(err)
			}
			var overlay struct{ Replace map[string]string }
			if err := json.Unmarshal(data, &overlay); err != nil {
				t.Fatal(err)
			}
			original := filepath.Join(work, "core", "proxy", "proxy.go")
			patched := filepath.Join(work, "patched", "proxy", "proxy.go")
			if len(overlay.Replace) != 1 || overlay.Replace[original] != patched {
				t.Errorf("unexpected source overlay: %v", overlay.Replace)
			}
		})
	}
}
