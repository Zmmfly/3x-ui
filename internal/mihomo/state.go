package mihomo

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/config"
)

// Keep generated directories owner-only and refuse symlinks before using an
// existing store for an overlay network identity.
func privateDirectory(path string) error {
	if err := os.Mkdir(path, 0o700); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("Mihomo state path is not a directory: %s", path)
	}
	return os.Chmod(path, 0o700)
}

// Each generation still has its own config and cache. Only adapter identity
// directories survive a restart, under the panel's mounted database folder.
// Candidate validation uses the relative paths in p.document in a temp home.
func (p *Plan) runtimeState() ([]byte, string, error) {
	if len(p.stateNodes) == 0 {
		return p.document, "", nil
	}
	root, err := filepath.Abs(filepath.Join(config.GetDBFolderPath(), "mihomo"))
	if err != nil {
		return nil, "", err
	}
	if strings.ContainsRune(root, os.PathListSeparator) {
		return nil, "", errors.New("Mihomo state root contains a path-list separator")
	}
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		return nil, "", err
	}
	if err := privateDirectory(root); err != nil {
		return nil, "", err
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(p.document, &document); err != nil {
		return nil, "", err
	}
	var proxies []map[string]json.RawMessage
	if err := json.Unmarshal(document["proxies"], &proxies); err != nil {
		return nil, "", err
	}
	for _, proxy := range proxies {
		var name string
		if err := json.Unmarshal(proxy["name"], &name); err != nil {
			return nil, "", err
		}
		id, ok := p.stateNodes[name]
		if !ok {
			continue
		}
		path := filepath.Join(root, id)
		if err := privateDirectory(path); err != nil {
			return nil, "", err
		}
		proxy["state-dir"], _ = json.Marshal(path)
	}
	document["proxies"], err = json.Marshal(proxies)
	if err != nil {
		return nil, "", err
	}
	data, err := json.Marshal(document)
	return data, root, err
}

func (p *Plan) sharesState(other *Plan) bool {
	if other != nil {
		for name, path := range p.stateNodes {
			if other.stateNodes[name] == path {
				return true
			}
		}
	}
	return false
}
