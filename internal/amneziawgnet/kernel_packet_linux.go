//go:build linux

package amneziawgnet

import (
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/amnezia-vpn/amneziawg-go/v3/tun"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawg"
)

// KernelRelay receives decrypted IP packets from an owned kernel WireGuard
// device. The nft prerouting rule drops their originals before host routing.
// Replies go back through that same interface and its cryptokey routing.
type KernelRelay struct {
	file     *os.File
	raw      syscall.RawConn
	ifindex  int
	stack    tun.Device
	udp      *UDPRelay
	wg       sync.WaitGroup
	peers    atomic.Pointer[PeerIndex]
	port     atomic.Pointer[func() int]
	netstack *stack.Stack
}

func networkShort(value uint16) uint16 {
	var data [2]byte
	binary.BigEndian.PutUint16(data[:], value)
	return binary.NativeEndian.Uint16(data[:])
}

func StartKernelRelay(name string, inst amneziawg.Instance) (*KernelRelay, error) {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, int(networkShort(unix.ETH_P_ALL)))
	if err != nil {
		return nil, fmt.Errorf("open kernel peer relay on %s: %w", name, err)
	}
	f := os.NewFile(uintptr(fd), name)
	if err = unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: networkShort(unix.ETH_P_ALL), Ifindex: iface.Index}); err != nil {
		f.Close()
		return nil, err
	}
	// Never feed our own internet-to-peer replies back to Xray.
	_ = unix.SetsockoptInt(fd, unix.SOL_PACKET, unix.PACKET_IGNORE_OUTGOING, 1)
	raw, err := f.SyscallConn()
	if err != nil {
		f.Close()
		return nil, err
	}
	addresses, err := hostAddresses(inst.Address)
	if err != nil {
		f.Close()
		return nil, err
	}
	dev, stack, err := createNetTUNWithStack(addresses, amneziawg.EffectiveMTU(inst.MTU, inst.Obfuscation.S4))
	if err != nil {
		f.Close()
		return nil, err
	}
	r := &KernelRelay{file: f, raw: raw, ifindex: iface.Index, stack: dev, netstack: stack}
	r.port.Store(&inst.KernelRelayPort)
	socks := SocksRelay{Password: KernelSocksPassword(inst.Id), liveAddr: func() string {
		if lookup := r.port.Load(); lookup != nil && *lookup != nil {
			if port := (*lookup)(); port > 0 {
				return fmt.Sprintf("127.0.0.1:%d", port)
			}
		}
		return ""
	}}
	r.udp = NewUDPRelay(socks, stack)
	r.peers.Store(kernelPeerIndex(inst))
	owner := func(src netip.Addr) (string, bool) {
		p, ok := r.peers.Load().Lookup(src)
		return p.Email, ok && p.Email != "" && (p.RouteThroughXray || src.Is6())
	}
	AttachTCPForwarder(stack, owner, func(conn *gonet.TCPConn, src, dst netip.AddrPort) {
		if email, ok := owner(src.Addr().Unmap()); ok {
			socks.RelayTCP(conn, email, dst)
		} else {
			conn.Close()
		}
	})
	AttachUDPHandler(stack, func(src, dst netip.AddrPort, data []byte) {
		if email, ok := owner(src.Addr().Unmap()); ok {
			r.udp.Handle(src, dst, email, data)
		}
	})
	r.wg.Add(2)
	go r.receive()
	go r.transmit()
	return r, nil
}

func packetSource(data []byte) (netip.Addr, uint16) {
	if len(data) >= 20 && data[0]>>4 == 4 {
		return netip.AddrFrom4([4]byte(data[12:16])), unix.ETH_P_IP
	}
	if len(data) >= 40 && data[0]>>4 == 6 {
		return netip.AddrFrom16([16]byte(data[8:24])), unix.ETH_P_IPV6
	}
	return netip.Addr{}, 0
}

func kernelPeerIndex(inst amneziawg.Instance) *PeerIndex {
	peers := slices.Clone(inst.Peers)
	if inst.RouteThroughXray {
		for i := range peers {
			peers[i].RouteThroughXray = true
		}
	}
	return NewPeerIndex(peers)
}

func (r *KernelRelay) Update(inst amneziawg.Instance) {
	r.port.Store(&inst.KernelRelayPort)
	next := kernelPeerIndex(inst)
	before := r.peers.Swap(next)
	retired := func(addr netip.Addr) bool {
		was, ok := before.Lookup(addr)
		now, found := next.Lookup(addr)
		return ok && (!found || was.PublicKey != now.PublicKey || was.Email != now.Email || (!addr.Is6() && !now.RouteThroughXray))
	}
	for _, ep := range r.netstack.RegisteredEndpoints() {
		if addr, ok := endpointRemoteAddr(ep); ok && retired(addr) {
			ep.Abort()
		}
	}
	r.udp.CloseSessions(retired)
}

func (r *KernelRelay) receive() {
	defer r.wg.Done()
	// Copy into the stack's own packet buffer before the next recvmsg.
	data := make([]byte, 65535)
	for {
		var n int
		var from unix.Sockaddr
		var err error
		pollErr := r.raw.Read(func(fd uintptr) bool {
			n, from, err = unix.Recvfrom(int(fd), data, 0)
			return err != unix.EAGAIN && err != unix.EWOULDBLOCK && err != unix.EINTR
		})
		if pollErr != nil || err != nil {
			return
		}
		ll, ok := from.(*unix.SockaddrLinklayer)
		if !ok || ll.Pkttype == unix.PACKET_OUTGOING {
			continue
		}
		src, proto := packetSource(data[:n])
		if proto == 0 || ll.Protocol != networkShort(proto) {
			continue
		}
		p, ok := r.peers.Load().Lookup(src)
		if !ok || (!p.RouteThroughXray && !src.Is6()) {
			continue
		}
		// stackTun.Write copies the data into a gVisor-owned buffer.
		_, _ = r.stack.Write([][]byte{data[:n]}, 0)
	}
}

func (r *KernelRelay) transmit() {
	defer r.wg.Done()
	data := [][]byte{make([]byte, 65535)}
	sizes := make([]int, 1)
	for {
		if _, err := r.stack.Read(data, sizes, 0); err != nil {
			return
		}
		buf := data[0][:sizes[0]]
		_, proto := packetSource(buf)
		if proto == 0 {
			continue
		}
		dst := &unix.SockaddrLinklayer{Ifindex: r.ifindex, Protocol: networkShort(proto)}
		if err := r.raw.Write(func(fd uintptr) bool {
			err := unix.Sendto(int(fd), buf, unix.MSG_DONTWAIT, dst)
			return err != unix.EAGAIN && err != unix.EWOULDBLOCK && err != unix.EINTR
		}); err != nil {
			return
		}
	}
}

func (r *KernelRelay) Close() {
	r.file.Close()
	r.stack.Close()
	r.wg.Wait()
	r.udp.Close()
}
