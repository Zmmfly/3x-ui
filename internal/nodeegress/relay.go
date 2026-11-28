// Package nodeegress carries a managed node's authenticated VLESS streams to
// one loopback listener on its master. Only the master opens network connections
// between panels, using the same credentials and topology as node management.
package nodeegress

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	Upgrade     = "xui-client-egress-v1"
	pollTimeout = 12 * time.Second
	maxStreams  = 256
)

// Broker accepts only local core connections. It never dials destinations
// supplied by a peer. A separate broker is allocated for each master.
type Broker struct {
	listener net.Listener
	ctx      context.Context
	cancel   context.CancelFunc
	pending  chan net.Conn
	slots    chan struct{}
}

func NewBroker() (*Broker, error) {
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &Broker{listener: l, ctx: ctx, cancel: cancel, pending: make(chan net.Conn), slots: make(chan struct{}, maxStreams)}
	go b.accept()
	return b, nil
}

func (b *Broker) Port() int { return b.listener.Addr().(*net.TCPAddr).Port }
func (b *Broker) Close()    { b.cancel(); _ = b.listener.Close() }

func (b *Broker) accept() {
	for {
		conn, err := b.listener.Accept()
		if err != nil {
			return
		}
		select {
		case b.slots <- struct{}{}:
		default:
			_ = conn.Close()
			continue
		}
		go func() {
			timer := time.NewTimer(4 * time.Second)
			defer timer.Stop()
			select {
			case b.pending <- conn:
				// Ownership of the socket and the slot passed to ServeHTTP.
				return
			case <-timer.C:
			case <-b.ctx.Done():
			}
			_ = conn.Close()
			<-b.slots
		}()
	}
}

// ServeHTTP is reached only after the panel's node API authentication and
// channel lookup. Long-poll before upgrading so idle leases do not tie up a
// hijacked connection, and reverse proxies see an ordinary HTTP/1.1 upgrade.
func (b *Broker) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !strings.EqualFold(req.Header.Get("Upgrade"), Upgrade) || !hasUpgrade(req.Header.Get("Connection")) {
		http.Error(w, "HTTP upgrade required", http.StatusUpgradeRequired)
		return
	}
	timer := time.NewTimer(pollTimeout)
	defer timer.Stop()
	var local net.Conn
	select {
	case local = <-b.pending:
	case <-timer.C:
		w.WriteHeader(http.StatusNoContent)
		return
	case <-req.Context().Done():
		return
	case <-b.ctx.Done():
		w.WriteHeader(http.StatusGone)
		return
	}
	defer func() { <-b.slots }()
	defer local.Close()
	peer, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "HTTP/1.1 upgrade unavailable", http.StatusHTTPVersionNotSupported)
		return
	}
	defer peer.Close()
	// A deadline used by the panel HTTP server must not expire in the middle
	// of an established connection. Closing the broker cancels active streams.
	_ = peer.SetDeadline(time.Time{})
	if _, err := fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: %s\r\n\r\n", Upgrade); err != nil {
		return
	}
	if rw.Flush() != nil {
		return
	}
	join(b.ctx, &bufferedConn{Conn: peer, reader: rw.Reader}, local)
}

func hasUpgrade(value string) bool {
	for token := range strings.SplitSeq(value, ",") {
		if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
			return true
		}
	}
	return false
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// Run keeps one outstanding authenticated poll. Each successful upgrade is
// handed to the fixed core listener and another poll accepts the next stream.
func Run(ctx context.Context, open func(context.Context) (io.ReadWriteCloser, error), port int) {
	slots := make(chan struct{}, maxStreams)
	target := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	var workers sync.WaitGroup
	defer workers.Wait()
	delay := 200 * time.Millisecond
	for ctx.Err() == nil {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		stream, err := open(ctx)
		if err != nil || stream == nil {
			<-slots
			if err != nil {
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return
				}
				delay = min(5*time.Second, delay*2)
			} else {
				delay = 200 * time.Millisecond
			}
			continue
		}
		delay = 200 * time.Millisecond
		workers.Go(func() {
			defer func() { <-slots }()
			defer stream.Close()
			c, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp4", target.String())
			if err != nil {
				return
			}
			defer c.Close()
			join(ctx, stream, c)
		})
	}
}

// Reading the core's EOF must also release a panel being stopped while the
// other direction is idle. The connection carries one complete VLESS session.
func join(ctx context.Context, a, b io.ReadWriteCloser) {
	closeBoth := func() { _ = a.Close(); _ = b.Close() }
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	done := make(chan struct{})
	go func() { _, _ = io.Copy(a, b); closeBoth(); close(done) }()
	_, _ = io.Copy(b, a)
	closeBoth()
	<-done
}

var ErrUnsupported = errors.New("node does not support master client egress; upgrade the node panel")
