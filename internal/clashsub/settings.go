// Package clashsub extracts server-side outbounds from a Clash subscription.
package clashsub

const (
	Protocol         = "mihomo"
	MaxDocumentBytes = 8 << 20
)

// Settings holds one native proxy and the named groups its dialer depends on.
// Proxy and group names are internal, scoped to the source subscription.
type Settings struct {
	Proxy         map[string]any   `json:"proxy"`
	Groups        []map[string]any `json:"groups,omitempty"`
	DisplayName   string           `json:"displayName,omitempty"`
	Parameters    string           `json:"parametersFingerprint,omitempty"`
	Fingerprint   string           `json:"fingerprint,omitempty"`
	Provider      string           `json:"provider,omitempty"`
	UpstreamProxy map[string]any   `json:"upstreamProxy,omitempty"` // added at runtime by the panel
}
