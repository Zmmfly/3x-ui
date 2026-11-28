package job

import (
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/mtproto"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// MtprotoJob reconciles the running mtg sidecar processes against the enabled
// mtproto inbounds in the database, restarts any that crashed, and folds the
// per-client traffic scraped from each mtg /stats endpoint into the usual client
// and inbound traffic accounting.
type MtprotoJob struct {
	inboundService service.InboundService
}

// NewMtprotoJob creates a new mtproto reconcile/traffic job instance.
func NewMtprotoJob() *MtprotoJob {
	return new(MtprotoJob)
}

// Run reconciles desired mtproto inbounds with running mtg processes and records
// per-client traffic deltas and online status.
func (j *MtprotoJob) Run() {
	desired, err := j.inboundService.ReconcileMtprotoInstances()
	if err != nil {
		logger.Warning("mtproto job: get desired instances failed:", err)
		if len(desired) == 0 {
			return
		}
	}

	deltas, onlineEmails := mtproto.GetManager().CollectTraffic()
	traffics, clientTraffics := mtprotoTraffic(desired, deltas)
	if len(traffics) > 0 || len(clientTraffics) > 0 {
		if _, _, err := j.inboundService.AddTraffic(traffics, clientTraffics); err != nil {
			logger.Warning("mtproto job: add traffic failed:", err)
		}
	}
	activeTags := make([]string, 0, len(desired))
	for _, inst := range desired {
		activeTags = append(activeTags, inst.Tag)
	}
	j.inboundService.RefreshLocalOnlineClients(onlineEmails, activeTags)
}

func mtprotoTraffic(desired []mtproto.Instance, deltas []mtproto.Traffic) ([]*xray.Traffic, []*xray.ClientTraffic) {
	// Xray meters only traffic that actually crosses its relay. Native
	// accounts on the same listener use mtg's counters for the inbound total.
	// The per-secret quota always uses mtg's authenticated user counters.
	routed := make(map[string]map[string]bool)
	for _, inst := range desired {
		if inst.RouteThroughXray {
			direct := make(map[string]bool, len(inst.DirectSecrets))
			for _, email := range inst.DirectSecrets {
				direct[email] = true
			}
			routed[inst.Tag] = direct
		}
	}
	clientTraffics := make([]*xray.ClientTraffic, 0, len(deltas))
	inboundUp := make(map[string]int64)
	inboundDown := make(map[string]int64)
	for _, d := range deltas {
		clientTraffics = append(clientTraffics, &xray.ClientTraffic{
			Email: d.Email,
			Up:    d.Up,
			Down:  d.Down,
		})
		if direct, usesBridge := routed[d.Tag]; !usesBridge || direct[d.Email] {
			inboundUp[d.Tag] += d.Up
			inboundDown[d.Tag] += d.Down
		}
	}

	traffics := make([]*xray.Traffic, 0, len(inboundUp))
	for tag, up := range inboundUp {
		traffics = append(traffics, &xray.Traffic{
			IsInbound: true,
			Tag:       tag,
			Up:        up,
			Down:      inboundDown[tag],
		})
	}
	return traffics, clientTraffics
}
