package mihomo

import (
	"errors"
	"net"
	"runtime"
	"syscall"
)

// Mihomo v1.19.34's Hysteria v1 implementation gives the obfs-protocol
// spelling precedence over protocol, including for the raw TCP transport.
func usesFakeTCP(proxy map[string]any) bool {
	if proxy["type"] != "hysteria" {
		return false
	}
	transport, _ := proxy["obfs-protocol"].(string)
	if transport == "" {
		transport, _ = proxy["protocol"].(string)
	}
	return transport == "faketcp"
}

func fakeTCPUnavailable(proxy map[string]any, canOpenRawSocket func() bool) string {
	if runtime.GOOS != "linux" {
		return "Hysteria v1 faketcp requires Linux"
	}
	// The pinned core opens raw IP sockets directly, ignoring the supplied
	// proxy dialer. Honor an explicitly selected parent by failing closed.
	if parent, _ := proxy["dialer-proxy"].(string); parent != "" && parent != "DIRECT" {
		return "Hysteria v1 faketcp cannot use an upstream proxy"
	}
	if !canOpenRawSocket() {
		return "Hysteria v1 faketcp requires CAP_NET_RAW"
	}
	return ""
}

func canOpenRawIP() bool {
	// Match the upstream's ip:tcp socket without sending packets, listening
	// publicly, or touching remote endpoints. Only a denied capability makes
	// the node unavailable; address family and route errors remain per dial.
	conn, err := net.DialIP("ip4:tcp", nil, &net.IPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err == nil {
		_ = conn.Close()
	}
	return !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.EACCES)
}
