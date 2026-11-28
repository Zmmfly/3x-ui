package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"sync"

	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

const chainReturnTag = "_xui-chain-return"

var chainReturnPort struct {
	sync.Mutex
	port int
}

var chainReturnSecret = sync.OnceValue(func() [32]byte {
	var key [32]byte
	_, _ = rand.Read(key[:])
	return key
})

func chainPSK(label string) string {
	key := chainReturnSecret()
	h := hmac.New(sha256.New, key[:])
	h.Write([]byte(label))
	return base64.StdEncoding.EncodeToString(h.Sum(nil)[:16])
}

func reserveChainReturnPort(cfg *xray.Config) (int, error) {
	chainReturnPort.Lock()
	defer chainReturnPort.Unlock()
	used := make(map[int]bool, len(cfg.InboundConfigs))
	for _, ib := range cfg.InboundConfigs {
		if ib.Tag == chainReturnTag {
			return 0, fmt.Errorf("reserved chain callback inbound tag %q is in use", chainReturnTag)
		}
		used[ib.Port] = true
	}
	if port := chainReturnPort.port; port != 0 && !used[port] {
		return port, nil
	}
	var lc net.ListenConfig
	ctx := context.Background()
	for range 32 {
		tcp, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
		port := tcp.Addr().(*net.TCPAddr).Port
		udp, err := lc.ListenPacket(ctx, "udp4", tcp.Addr().String())
		_ = tcp.Close()
		if err != nil {
			continue
		}
		_ = udp.Close()
		if !used[port] {
			chainReturnPort.port = port
			return port, nil
		}
	}
	return 0, errors.New("no loopback TCP/UDP port available for outbound chain callbacks")
}

func chainRouter(raw []byte) (map[string]any, error) {
	router := make(map[string]any)
	if len(raw) != 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&router); err != nil {
			return nil, err
		}
	}
	return router, nil
}

// The upstream belongs on the native proxy's transport; a dialerProxy on its local bridge would dial the relay's own loopback.
func installChainCallbacks(cfg *xray.Config, parents map[string]bool) (map[string]map[string]any, error) {
	adapters := make(map[string]map[string]any, len(parents))
	if len(parents) == 0 {
		return adapters, nil
	}
	port, err := reserveChainReturnPort(cfg)
	if err != nil {
		return nil, err
	}
	router, err := chainRouter(cfg.RouterConfig)
	if err != nil {
		return nil, err
	}
	if script, _ := router["script"].(string); script != "" && !routingScriptRefused(router) {
		return nil, errors.New("cross-core outbound chains require rule-based routing")
	}
	const method = "2022-blake3-aes-128-gcm"
	serverKey := chainPSK("server")
	var users, rules []any
	for _, parent := range slices.Sorted(maps.Keys(parents)) {
		name := fmt.Sprintf("xui-parent-%x", sha256.Sum256([]byte(parent)))
		userKey := chainPSK("user:" + parent)
		users = append(users, map[string]any{"email": name, "password": userKey})
		rules = append(rules, map[string]any{"type": "field", "inboundTag": []string{chainReturnTag}, "user": []string{name}, "outboundTag": parent})
		adapters[parent] = map[string]any{"name": name, "type": "ss", "server": "127.0.0.1", "port": port, "cipher": method, "password": serverKey + ":" + userKey, "udp": true}
	}
	settings, err := json.Marshal(map[string]any{"method": method, "password": serverKey, "clients": users, "network": "tcp,udp"})
	if err != nil {
		return nil, err
	}
	cfg.InboundConfigs = append(cfg.InboundConfigs, xray.InboundConfig{Tag: chainReturnTag, Listen: []byte(`"127.0.0.1"`), Port: port, Protocol: "shadowsocks", Settings: settings})
	existing, _ := router["rules"].([]any)
	router["rules"] = append(rules, existing...)
	cfg.RouterConfig, err = json.Marshal(router)
	return adapters, err
}
