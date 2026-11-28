package amneziawgnet

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"sync"

	"github.com/mhsanaei/3x-ui/v3/internal/util/relayport"
)

// SOCKSBasePort is the first loopback port used for an AmneziaWG inbound's
// own Xray SOCKS5 relay inbound (see relay.go/SocksInboundSettings).
const SOCKSBasePort = 65100

// relayPortSlots is how many ids fit above SOCKSBasePort before wrapping.
const relayPortSlots = 65535 - SOCKSBasePort

// PreferredSOCKSPort is the legacy slot, including for disabled rows.
func PreferredSOCKSPort(inboundID int) int {
	return SOCKSBasePort + 1 + (inboundID-1)%relayPortSlots
}

var socksRelayPorts relayport.Registry

func SOCKSPortForInbound(id int) int {
	return socksRelayPorts.Lookup(id, PreferredSOCKSPort(id))
}

func SelectSOCKSPort(id int, used map[int]bool, preview bool) (int, error) {
	return socksRelayPorts.Select(id, PreferredSOCKSPort(id), SOCKSBasePort+1, 65535, used, preview)
}

// ReserveExactSOCKSPort claims the port in a projected configuration before
// starting the core. Never substitute another port for an explicit bind pair.
func ReserveExactSOCKSPort(id, port int) error {
	actual, err := socksRelayPorts.Reserve(id, port, port, port, nil)
	if err != nil {
		return err
	}
	if actual != port {
		return fmt.Errorf("embedded AmneziaWG inbound %d owns port %d, its configuration requires %d", id, actual, port)
	}
	return nil
}

func RetainSOCKSPorts(active map[int]bool) { socksRelayPorts.Retain(active) }

// ReservedSOCKSPorts protects both the preferred slot and an active alternate
// from public listeners and peer port forwards.
func ReservedSOCKSPorts(id int) []int {
	preferred, current := PreferredSOCKSPort(id), SOCKSPortForInbound(id)
	if preferred == current {
		return []int{preferred}
	}
	return []int{preferred, current}
}

var (
	socksPasswordOnce sync.Once
	socksPassword     string
)

// SocksPassword returns the process-wide password used to authenticate into
// every AmneziaWG SOCKS5 relay inbound, generating and caching it once
// (lazily, on first use) rather than persisting it anywhere: this traffic
// never leaves loopback, both the config generator (SocksInboundSettings'
// caller) and the relay dialer (SocksRelay/UDPRelay) live in this same
// process, and Xray's own generated config is already rebuilt from scratch
// on every reconcile -- there is nothing for a stored value to survive
// across that a fresh one wouldn't equally satisfy. Not a real secret (see
// SocksRelay's own doc comment); this only needs to be unpredictable enough
// that nothing outside this process could plausibly guess it and dial in
// over loopback.
func SocksPassword() string {
	socksPasswordOnce.Do(func() {
		var b [24]byte
		if _, err := rand.Read(b[:]); err != nil {
			// crypto/rand failing is effectively unrecoverable for a
			// process that generates real WireGuard keys elsewhere too;
			// a fixed fallback keeps this from panicking outright.
			socksPassword = fmt.Sprintf("amneziawgnet-fallback-%x", b)
			return
		}
		socksPassword = base64.RawURLEncoding.EncodeToString(b[:])
	})
	return socksPassword
}

// KernelSocksPassword authenticates one kernel interface to its own listener.
func KernelSocksPassword(id int) string {
	mac := hmac.New(sha256.New, []byte(SocksPassword()))
	fmt.Fprintf(mac, "3x-ui/kernel-awg/%d", id)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
