package service

import (
	"github.com/mhsanaei/3x-ui/v3/internal/mihomo"
	"github.com/mhsanaei/3x-ui/v3/internal/util/json_util"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

var nativeOutbounds = mihomo.Local()

// GetXrayConfig renders a real core config without starting or replacing a
// bridge, including when the caller is a preview or binary-update preflight.
func (s *XrayService) GetXrayConfig() (*xray.Config, error) {
	config, _, err := s.compiledXrayConfig()
	return config, err
}

func (s *XrayService) compiledXrayConfig() (*xray.Config, *mihomo.Plan, error) {
	cfg, err := s.buildXrayConfig()
	if err != nil {
		return nil, nil, err
	}
	outbounds, plan, err := nativeOutbounds.Compile(cfg.OutboundConfigs)
	if err != nil {
		return nil, nil, err
	}
	cfg.OutboundConfigs = json_util.RawMessage(outbounds)
	return cfg, plan, nil
}
