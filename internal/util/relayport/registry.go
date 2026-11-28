// Package relayport reserves loopback ports for Xray's private TCP SOCKS
// listeners, which enable SO_REUSEPORT and cannot establish exclusive ownership.
package relayport

import (
	"fmt"
	"net"
	"sync"
)

type lease struct {
	port   int
	socket *net.UDPConn
}

type Registry struct {
	mu   sync.Mutex
	byID map[int]lease
}

// Lookup preserves the deterministic port before a relay is configured.
func (r *Registry) Lookup(id, preferred int) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if l, found := r.byID[id]; found {
		return l.port
	}
	return preferred
}

// Select projects a port for read-only previews or reserves it for a live core.
// A cold preview has no ownership of other processes' endpoints.
func (r *Registry) Select(id, preferred, first, last int, avoid map[int]bool, preview bool) (int, error) {
	if !preview {
		return r.Reserve(id, preferred, first, last, avoid)
	}
	n := last - first + 1
	start := r.Lookup(id, preferred)
	for offset := range n {
		port := first + (start-first+offset)%n
		if !avoid[port] {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no available loopback relay port in %d..%d for inbound %d", first, last, id)
}

// Reserve keeps the UDP number exclusively bound until the relay is retired.
// A temporary TCP bind excludes listeners from older panels without a lease.
func (r *Registry) Reserve(id, preferred, first, last int, avoid map[int]bool) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if l, found := r.byID[id]; found {
		if avoid[l.port] {
			return 0, fmt.Errorf("inbound %d's active relay port %d conflicts with the requested configuration", id, l.port)
		}
		return l.port, nil
	}
	ip := net.IPv4(127, 0, 0, 1)
	n := last - first + 1
	for offset := range n {
		port := first + (preferred-first+offset)%n
		if avoid[port] {
			continue
		}
		udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip, Port: port})
		if err != nil {
			continue
		}
		tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: ip, Port: port})
		if err != nil {
			_ = udp.Close()
			continue
		}
		_ = tcp.Close()
		if r.byID == nil {
			r.byID = make(map[int]lease)
		}
		r.byID[id] = lease{port, udp}
		return port, nil
	}
	return 0, fmt.Errorf("no available loopback relay port in %d..%d for inbound %d", first, last, id)
}

// Retain releases unused leases after reconciliation has settled on the
// effective configuration, including any handlers restored by a rollback.
func (r *Registry) Retain(active map[int]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, l := range r.byID {
		if !active[id] {
			_ = l.socket.Close()
			delete(r.byID, id)
		}
	}
}
