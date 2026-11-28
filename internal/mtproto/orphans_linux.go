//go:build linux

package mtproto

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const mtgParentStart = "XUI_MTG_PARENT"

// Record the panel PID and its kernel start time in the child. If the panel
// dies, Linux may reparent its worker to a subreaper instead of PID 1.
func setMtgOwner(cmd *exec.Cmd) {
	_, birth, ok := procParentAndStart("/proc/self")
	if ok {
		cmd.Env = append(cmd.Environ(), mtgParentStart+"="+strconv.Itoa(os.Getpid())+":"+birth)
	}
}

// Limit startup cleanup to this panel's exact mtg run invocation, its
// generated config directory and a worker whose original parent has exited.
func killStrayMtgProcesses(binaryPath string) int {
	binDir, err := os.Stat(filepath.Dir(binaryPath))
	if err != nil {
		return 0
	}
	configRoot, err := os.Stat(filepath.Join(filepath.Dir(binaryPath), "mtproto"))
	if err != nil {
		return 0
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	killed := 0
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid < 2 || pid == os.Getpid() {
			continue
		}
		procDir := filepath.Join("/proc", entry.Name())
		// FindProcess holds a pidfd on supported Linux kernels. Open it before
		// checking /proc so PID reuse cannot redirect the signal to a new process.
		process, err := os.FindProcess(pid)
		if err != nil {
			continue
		}
		if isManagedMtg(procDir, binDir, filepath.Base(binaryPath), configRoot) &&
			mtgParentExited(procDir) && process.Kill() == nil {
			killed++
		}
		_ = process.Release()
	}
	return killed
}

func isManagedMtg(procDir string, binDir os.FileInfo, name string, configRoot os.FileInfo) bool {
	data, err := os.ReadFile(filepath.Join(procDir, "cmdline"))
	if err != nil {
		return false
	}
	argv := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	if len(argv) != 3 || argv[1] != "run" {
		return false
	}
	cfg := procPath(procDir, argv[2])
	filename := filepath.Base(cfg)
	id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filename, "mtg-"), ".toml"))
	if err != nil || id <= 0 || filename != "mtg-"+strconv.Itoa(id)+".toml" {
		return false
	}
	dir, err := os.Stat(filepath.Dir(cfg))
	if err != nil || !os.SameFile(dir, configRoot) {
		return false
	}
	// Check the explicit configured path used by the panel. Different roots
	// can symlink to the same executable; an upgraded binary may be deleted.
	arg0 := procPath(procDir, argv[0])
	dir, err = os.Stat(filepath.Dir(arg0))
	return err == nil && filepath.Base(arg0) == name && os.SameFile(dir, binDir)
}

// Resolve argv in the worker's mount namespace and original working directory.
func procPath(procDir, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Join(procDir, "root", path)
	}
	return filepath.Join(procDir, "cwd", path)
}

func procParentAndStart(procDir string) (int, string, bool) {
	data, err := os.ReadFile(filepath.Join(procDir, "stat"))
	if err != nil {
		return 0, "", false
	}
	// comm is parenthesized and can itself contain spaces or parentheses.
	end := bytes.LastIndex(data, []byte(") "))
	if end < 0 {
		return 0, "", false
	}
	fields := strings.Fields(string(data[end+2:]))
	if len(fields) < 20 {
		return 0, "", false
	}
	parent, err := strconv.Atoi(fields[1]) // stat field 4, ppid
	return parent, fields[19], err == nil  // stat field 22, starttime
}

func mtgParentExited(procDir string) bool {
	parent, _, ok := procParentAndStart(procDir)
	if !ok || parent <= 0 || parent == os.Getpid() {
		return false
	}
	parentDir := filepath.Join("/proc", strconv.Itoa(parent))
	_, actualStart, ok := procParentAndStart(parentDir)
	if !ok {
		return false
	}
	env, err := os.ReadFile(filepath.Join(procDir, "environ"))
	if err != nil {
		return false
	}
	var namespacePIDs []string
	if status, err := os.ReadFile(filepath.Join(parentDir, "status")); err == nil {
		for _, line := range strings.Split(string(status), "\n") {
			if value, found := strings.CutPrefix(line, "NSpid:"); found {
				namespacePIDs = strings.Fields(value)
				break
			}
		}
	}
	for _, entry := range bytes.Split(env, []byte{0}) {
		owner, found := strings.CutPrefix(string(entry), mtgParentStart+"=")
		if !found {
			continue
		}
		id, start, valid := strings.Cut(owner, ":")
		if _, err := strconv.ParseUint(start, 10, 64); !valid || err != nil {
			return false
		}
		if _, err := strconv.ParseUint(id, 10, 64); err != nil {
			return false
		}
		if start != actualStart {
			return true
		}
		if id == strconv.Itoa(parent) || len(namespacePIDs) == 0 {
			return false
		}
		return !slices.Contains(namespacePIDs, id)
	}
	// Legacy workers lack the marker. Namespace init and systemd --user
	// adopt orphans. For the user manager require the old worker to still
	// be in this panel's service cgroup, not a separately managed unit.
	comm, err := os.ReadFile(filepath.Join(parentDir, "comm"))
	if err != nil {
		return false
	}
	if parent == 1 || (len(namespacePIDs) > 0 && namespacePIDs[len(namespacePIDs)-1] == "1") {
		switch strings.TrimSpace(string(comm)) {
		case "systemd", "init", "tini", "docker-init", "dumb-init":
			return true
		}
		return false
	}
	if strings.TrimSpace(string(comm)) != "systemd" {
		return false
	}
	command, err := os.ReadFile(filepath.Join(parentDir, "cmdline"))
	if err != nil || !slices.Contains(strings.Split(string(command), "\x00"), "--user") {
		return false
	}
	mine, err := os.ReadFile("/proc/self/cgroup")
	if err != nil || len(mine) == 0 {
		return false
	}
	worker, err := os.ReadFile(filepath.Join(procDir, "cgroup"))
	return err == nil && bytes.Equal(mine, worker)
}
