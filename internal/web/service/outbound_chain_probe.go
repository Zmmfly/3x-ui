package service

import (
	"encoding/json"
	"errors"
	"fmt"
)

func (*XrayService) LiveOutboundProbeContext(requested string, batch bool) (items, all string, err error) {
	proc := currentXrayProcess()
	if proc == nil || !proc.IsRunning() {
		return "", "", errors.New("outbound chain probe requires the running Xray configuration")
	}
	cfg := proc.GetConfig()
	if cfg == nil {
		return "", "", errors.New("running Xray configuration is unavailable")
	}
	outbounds := cfg.OutboundConfigs
	var live []json.RawMessage
	if err := json.Unmarshal(outbounds, &live); err != nil {
		return "", "", err
	}
	byTag := make(map[string]json.RawMessage, len(live))
	for _, raw := range live {
		var ob struct {
			Tag string `json:"tag"`
		}
		if err := json.Unmarshal(raw, &ob); err != nil {
			return "", "", err
		}
		byTag[ob.Tag] = raw
	}
	type probe struct {
		Tag string `json:"tag"`
	}
	var req []probe
	if batch {
		if err := json.Unmarshal([]byte(requested), &req); err != nil {
			return "", "", err
		}
	} else {
		var one probe
		if err := json.Unmarshal([]byte(requested), &one); err != nil {
			return "", "", err
		}
		req = []probe{one}
	}
	selected := make([]json.RawMessage, 0, len(req))
	for _, entry := range req {
		ob := byTag[entry.Tag]
		if entry.Tag == "" || ob == nil {
			return "", "", fmt.Errorf("outbound %q is unavailable in the running configuration", entry.Tag)
		}
		selected = append(selected, ob)
	}
	if !batch {
		return string(selected[0]), string(outbounds), nil
	}
	out, err := json.Marshal(selected)
	return string(out), string(outbounds), err
}
