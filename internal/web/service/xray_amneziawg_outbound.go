package service

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawg"
	"github.com/mhsanaei/3x-ui/v3/internal/amneziawgnet"
	json_util "github.com/mhsanaei/3x-ui/v3/internal/util/json_util"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// transformAmneziaWGOutbounds swaps each template "amneziawg" outbound for
// its socks bridge; unbridgeable entries fail generation rather than skip.
func transformAmneziaWGOutbounds(cfg *xray.Config) error {
	if len(cfg.OutboundConfigs) == 0 {
		return nil
	}
	var outbounds []json.RawMessage
	if err := json.Unmarshal(cfg.OutboundConfigs, &outbounds); err != nil {
		return err
	}
	changed := false
	var routes *awgPeerRoutes
	var devices []amneziawg.OutboundInstance
	for i, raw := range outbounds {
		if !amneziawg.IsAmneziaWGOutbound(raw) {
			continue
		}
		var probe struct {
			Tag            string
			StreamSettings struct {
				Sockopt struct{ DialerProxy string }
			}
		}
		tagErr := json.Unmarshal(raw, &probe)
		inst, usable := amneziawg.InstanceFromOutbound(probe.Tag, raw)
		var username string
		if parent := probe.StreamSettings.Sockopt.DialerProxy; parent != "" {
			if !usable {
				return fmt.Errorf("AmneziaWG outbound %q has no usable peer for parent %q", probe.Tag, parent)
			}
			if routes == nil {
				var err error
				routes, err = newAWGPeerRoutes(cfg, outbounds)
				if err != nil {
					return err
				}
			}
			if err := routes.project(&inst, parent); err != nil {
				return err
			}
			username = inst.Tag
			var err error
			raw, err = stripAWGPeerParent(raw)
			if err != nil {
				return err
			}
		} else if strings.HasPrefix(probe.Tag, awgPeerRoutePrefix+"device-") {
			return fmt.Errorf("AmneziaWG outbound %q uses the reserved peer device namespace", probe.Tag)
		}
		replacement, ok := amneziawgnet.BuildSocksBridgeForUser(raw, username)
		if !ok {
			if tagErr != nil {
				return fmt.Errorf("amneziawg outbound %d: unreadable tag: %w", i, tagErr)
			}
			return fmt.Errorf("amneziawg outbound %d (%q): cannot bridge: tag must be a non-empty string", i, probe.Tag)
		}
		outbounds[i] = replacement
		if usable {
			devices = append(devices, inst)
		}
		changed = true
	}
	if !changed {
		return nil
	}
	bs, err := json.Marshal(outbounds)
	if err != nil {
		return err
	}
	cfg.OutboundConfigs = json_util.RawMessage(bs)
	if routes != nil {
		if err := routes.install(); err != nil {
			return err
		}
	}
	if len(devices) > 0 {
		cfg.AmneziaWGOutbounds, err = json.Marshal(devices)
	}
	return err
}
