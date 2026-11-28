package mtproto

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const (
	relayPrefix      = ".xui-mtg-"
	relayControlUser = relayPrefix + "control"
)

var relayKey = sync.OnceValue(rand.Text)

// RelayPassword scopes the process-local bridge credentials to one MTProto inbound.
func RelayPassword(inboundID int) string {
	mac := hmac.New(sha256.New, []byte(relayKey()))
	_, _ = mac.Write([]byte(strconv.Itoa(inboundID)))
	return hex.EncodeToString(mac.Sum(nil))
}

// RelayUsername is also used by the bundled mtg's dialer and the client egress
// rule generator. Long secret names and the control namespace need bounded aliases.
func RelayUsername(email string) string {
	if len(email) <= 255 && !strings.HasPrefix(email, relayPrefix) {
		return email
	}
	sum := sha256.Sum256([]byte(email))
	return relayPrefix + "id-" + hex.EncodeToString(sum[:])
}

// RelaySettings authenticates the sidecar's own network requests and each
// verified Telegram stream. mtg remains responsible for client usage and quotas.
func (inst Instance) RelaySettings(userLevel uint32, preview bool) ([]byte, error) {
	type account struct {
		User string `json:"user"`
		Pass string `json:"pass"`
	}
	names := make([]string, 0, len(inst.Secrets)+1)
	names = append(names, relayControlUser)
	for _, secret := range inst.Secrets {
		names = append(names, RelayUsername(secret.Name))
	}
	slices.Sort(names)
	settings := struct {
		Auth      string    `json:"auth"`
		UDP       bool      `json:"udp"`
		UserLevel uint32    `json:"userLevel"`
		Accounts  []account `json:"accounts"`
	}{Auth: "password", UserLevel: userLevel}
	password := "<redacted>"
	if !preview {
		password = RelayPassword(inst.Id)
	}
	for _, name := range slices.Compact(names) {
		settings.Accounts = append(settings.Accounts, account{User: name, Pass: password})
	}
	return json.Marshal(settings)
}

// FallbackUsers limits the original inbound-wide route to accounts that still
// use it. The sidecar's directory downloads also retain their old route.
func (inst Instance) FallbackUsers() []string {
	users := []string{relayControlUser}
	for _, email := range inst.InheritedSecrets {
		user := RelayUsername(email)
		if strings.HasPrefix(user, "regexp:") {
			user = "regexp:^" + regexp.QuoteMeta(user) + "$"
		}
		users = append(users, user)
	}
	slices.Sort(users)
	return users
}
