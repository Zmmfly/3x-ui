package controller

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

func (a *XraySettingController) listOutboundPools(c *gin.Context) {
	state, err := a.EgressPoolService.State()
	jsonObj(c, state, err)
}

func (a *XraySettingController) setOutboundPoolPolicy(c *gin.Context) {
	var policy model.OutboundPoolPolicy
	if err := c.ShouldBindJSON(&policy); err != nil {
		jsonObj(c, nil, err)
		return
	}
	saved, err := a.EgressPoolService.SetPolicy(policy)
	jsonObj(c, saved, err)
}

func (a *XraySettingController) saveOutboundPool(c *gin.Context) {
	var body struct {
		Name    string   `json:"name"`
		Members []string `json:"members"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		jsonObj(c, nil, err)
		return
	}
	var id int
	if raw := c.Param("id"); raw != "" {
		var err error
		if id, err = outboundPoolID(raw); err != nil {
			jsonObj(c, nil, err)
			return
		}
	}
	saved, err := a.EgressPoolService.Save(id, body.Name, body.Members)
	jsonObj(c, saved, err)
}

func (a *XraySettingController) deleteOutboundPool(c *gin.Context) {
	id, err := outboundPoolID(c.Param("id"))
	if err == nil {
		err = a.EgressPoolService.Delete(id)
	}
	jsonObj(c, nil, err)
}

func outboundPoolID(raw string) (int, error) {
	id, err := strconv.Atoi(raw)
	if err != nil || id < 1 {
		return 0, errors.New("invalid outbound pool id")
	}
	return id, nil
}

type outboundPoolOption struct {
	Tag    string  `json:"tag"`
	Name   string  `json:"name"`
	Region *string `json:"region,omitempty"`
}

func outboundPoolOptions(s *service.EgressPoolService) ([]outboundPoolOption, error) {
	pools, err := s.List()
	if err != nil {
		return nil, err
	}
	options := make([]outboundPoolOption, 0, len(pools))
	for _, pool := range pools {
		options = append(options, outboundPoolOption{Tag: pool.Tag, Name: pool.Name, Region: pool.Region})
	}
	return options, nil
}
