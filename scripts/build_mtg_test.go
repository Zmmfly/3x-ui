package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A retagged upstream release must fail before any source from it is built.
func TestBuildMTGRejectsChangedReleaseTag(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell and Git")
	}
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "changed release"},
		{"tag", "v1.16.1"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create test release: %v: %s", err, out)
		}
	}

	output := filepath.Join(t.TempDir(), "mtg-linux-amd64")
	cmd := exec.Command("sh", "build-mtg.sh", "linux", "amd64", output)
	cmd.Env = append(os.Environ(),
		"GIT_ALLOW_PROTOCOL=file",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=url.file://"+repo+".insteadOf",
		"GIT_CONFIG_VALUE_0=https://github.com/mhsanaei/mtg-multi",
	)
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "unexpected mtg-multi commit") {
		t.Fatalf("expected a rejected release tag: %v: %s", err, out)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("unexpected build output: %v", err)
	}
}
