// Prepare a verified copy of the release sources. Go disallows overlays inside
// GOMODCACHE, so both sides of the Linux overlay live in the build's temp dir.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"
	"golang.org/x/mod/zip"
)

func prepare(work, wantSum, targetOS, patchPath string) error {
	var download struct{ Path, Version, Zip string }
	metadata, err := os.ReadFile(filepath.Join(work, "download.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(metadata, &download); err != nil {
		return err
	}
	sum, err := dirhash.HashZip(download.Zip, dirhash.Hash1)
	if err != nil {
		return err
	}
	if sum != wantSum {
		return fmt.Errorf("Xray source archive checksum %s differs from %s", sum, wantSum)
	}
	core := filepath.Join(work, "core")
	if err := zip.Unzip(core, module.Version{Path: download.Path, Version: download.Version}, download.Zip); err != nil {
		return err
	}
	if targetOS != "linux" {
		return nil
	}
	patch, err := os.ReadFile(patchPath)
	if err != nil {
		return err
	}
	const wantPatch = "62a748b47ea7df23095daec649ef891ddaf754808c1ef3debe4288e1e93b81bf"
	if got := fmt.Sprintf("%x", sha256.Sum256(patch)); got != wantPatch {
		return fmt.Errorf("Xray Linux patch checksum %s differs from %s", got, wantPatch)
	}
	if err := os.WriteFile(filepath.Join(work, "chain.patch"), patch, 0o600); err != nil {
		return err
	}
	overlay := struct{ Replace map[string]string }{map[string]string{
		filepath.Join(core, "proxy", "proxy.go"): filepath.Join(work, "patched", "proxy", "proxy.go"),
	}}
	data, err := json.Marshal(overlay)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(work, "overlay.json"), data, 0o600)
}

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: xray-overlay <temp-dir> <module-checksum> <os> <patch>")
		os.Exit(2)
	}
	if err := prepare(os.Args[1], os.Args[2], os.Args[3], os.Args[4]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
