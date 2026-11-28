//go:build linux

package mtproto

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Re-exec a separate supervisor for each panel root. The fake mtg TestMain
// keeps its own PID alive with exactly the argv the panel gives a real sidecar.
func TestMtgSweepOwnerProcess(t *testing.T) {
	root := os.Getenv("MTG_SWEEP_TEST_ROOT")
	if root == "" {
		t.Skip("subprocess fixture")
	}
	binary := os.Getenv("MTG_SWEEP_TEST_BINARY")
	cfg := os.Getenv("MTG_SWEEP_TEST_CONFIG")
	cmd := exec.Command(binary, "run", cfg)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "MTG_FAKE_CHILD=1", "MTG_FAKE_PIDFILE="+filepath.Join(root, "worker.pid"))
	if os.Getenv("MTG_SWEEP_LEGACY") == "" {
		setMtgOwner(cmd)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("MTG_SWEEP_LEAVE_ORPHAN") != "" {
		return
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestMtgSweepSeparatesLivePanelRoots(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("isolated-mtg-sweep-%d", os.Getpid())
	roots := []string{t.TempDir(), t.TempDir()}
	for _, root := range roots {
		if err = os.Mkdir(filepath.Join(root, "mtproto"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err = os.Symlink(exe, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	var pids []int
	for _, root := range roots {
		pid := startSweepOwner(t, root, filepath.Join(root, name), filepath.Join(root, "mtproto", "mtg-1.toml"), false)
		pids = append(pids, pid)
	}
	if got := killStrayMtgProcesses(filepath.Join(roots[0], name)); got != 0 {
		t.Fatalf("startup of a third panel killed %d healthy workers belonging to live panels", got)
	}
	for _, pid := range pids {
		if err = syscall.Kill(pid, 0); err != nil {
			t.Fatalf("healthy panel worker terminated: %v", err)
		}
	}
}

func startSweepOwner(t *testing.T, root, bin, config string, orphan bool) int {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "worker.pid")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	parent := exec.Command(exe, "-test.run=^TestMtgSweepOwnerProcess$")
	parent.Env = append(os.Environ(), "MTG_SWEEP_TEST_ROOT="+root, "MTG_SWEEP_TEST_BINARY="+bin, "MTG_SWEEP_TEST_CONFIG="+config)
	if orphan {
		parent.Env = append(parent.Env, "MTG_SWEEP_LEAVE_ORPHAN=1")
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	if orphan {
		if err := parent.Wait(); err != nil {
			t.Fatal(err)
		}
		waited = true
	}
	t.Cleanup(func() {
		if !waited {
			_ = parent.Process.Kill()
			_ = parent.Wait()
		}
	})
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		b, err := os.ReadFile(filepath.Join(root, "worker.pid"))
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			continue
		}
		proc, err := os.FindProcess(pid)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = proc.Kill(); _ = proc.Release() })
		return pid
	}
	t.Fatal("test panel did not start its MTProto sidecar")
	return 0
}

func TestMtgSweepReapsOnlyOrphansFromItsConfigRoot(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("isolated-mtg-orphan-%d", os.Getpid())
	shared := filepath.Join(t.TempDir(), "mtg-old")
	if err := os.Link(exe, shared); err != nil {
		// An external GOCACHE may put the Go test executable on another mount.
		data, err := os.ReadFile(exe)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(shared, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	first, second := t.TempDir(), t.TempDir()
	for _, root := range []string{first, second} {
		if err := os.Mkdir(filepath.Join(root, "mtproto"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(shared, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(t.TempDir(), "first-panel")
	if err := os.Symlink(first, alias); err != nil {
		t.Fatal(err)
	}
	own := startSweepOwner(t, first, "./"+name, filepath.Join("mtproto", "mtg-7.toml"), true)
	foreign := startSweepOwner(t, second, filepath.Join(second, name), filepath.Join(second, "mtproto", "mtg-7.toml"), true)
	custom := startSweepOwner(t, first, filepath.Join(first, name), filepath.Join(first, "mtproto", "manual.toml"), true)
	if err := os.Remove(shared); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shared, []byte("updated executable"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := killStrayMtgProcesses(filepath.Join(alias, name)); got != 1 {
		t.Fatalf("after update reaped %d processes, expected only the panel's previous worker", got)
	}
	for _, pid := range []int{foreign, custom} {
		if !sweepWorkerAlive(pid) {
			t.Fatalf("unrelated worker %d no longer runs", pid)
		}
	}
	for deadline := time.Now().Add(time.Second); sweepWorkerAlive(own); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("owned orphan is still running")
		}
	}
}

func TestMtgSweepReapsLegacyWorkerAdoptedByInit(t *testing.T) {
	t.Setenv("MTG_SWEEP_LEGACY", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	name := fmt.Sprintf("isolated-legacy-mtg-%d", os.Getpid())
	if err := os.Symlink(exe, filepath.Join(root, name)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "mtproto"), 0o700); err != nil {
		t.Fatal(err)
	}
	pid := startSweepOwner(t, root, filepath.Join(root, name), filepath.Join(root, "mtproto", "mtg-1.toml"), true)
	ppid, _, ok := procParentAndStart(filepath.Join("/proc", strconv.Itoa(pid)))
	comm, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(ppid), "comm"))
	if !ok {
		t.Fatal("cannot identify the fixture's adopting process")
	}
	if ppid != 1 && strings.TrimSpace(string(comm)) != "systemd" {
		t.Skipf("test process reparented to a custom subreaper %d", ppid)
	}
	switch strings.TrimSpace(string(comm)) {
	case "systemd", "init", "tini", "docker-init", "dumb-init":
	default:
		t.Skipf("PID 1 is a custom process %q", comm)
	}
	if got := killStrayMtgProcesses(filepath.Join(root, name)); got != 1 {
		t.Fatalf("same-root legacy orphan adopted by init: killed %d", got)
	}
}

func sweepWorkerAlive(pid int) bool {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	i := strings.LastIndex(string(data), ") ")
	return i >= 0 && i+2 < len(data) && data[i+2] != 'Z'
}
