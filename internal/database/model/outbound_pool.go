package model

import (
	"strconv"

	"gorm.io/gorm"
)

// Region is null for operator-managed pools. Country pools retain their ID when empty.
type OutboundPool struct {
	Id        int            `json:"id" gorm:"primaryKey;autoIncrement" example:"4"`
	Name      string         `json:"name" example:"Office"`
	Region    *string        `json:"region,omitempty" gorm:"uniqueIndex" example:"DE"`
	Members   []string       `json:"members" gorm:"serializer:json" example:"[\"edge-a\",\"edge-b\"]"`
	Tag       string         `json:"tag" gorm:"-" example:"xui-pool-4"`
	Weights   map[string]int `json:"weights,omitempty" gorm:"-"`
	DeletedAt gorm.DeletedAt `json:"-" gorm:"index"`
}

func OutboundPoolTag(id int) string {
	return "xui-pool-" + strconv.Itoa(id)
}

type OutboundPoolPolicy struct {
	Id              int   `json:"-" gorm:"primaryKey;autoIncrement:false"`
	ProbeInterval   int   `json:"probeInterval" example:"300"`
	AutoRegion      bool  `json:"autoRegion" example:"true"`
	SubscriptionIds []int `json:"subscriptionIds" gorm:"serializer:json" example:"[1,2]"`
}

type OutboundHealth struct {
	Tag          string  `json:"tag" gorm:"primaryKey" example:"edge-a"`
	Healthy      bool    `json:"healthy" example:"true"`
	DelayMs      int64   `json:"delayMs" example:"54"`
	Stability    float64 `json:"stability" example:"0.95"`
	JitterMs     float64 `json:"jitterMs" example:"8"`
	LoadBps      float64 `json:"loadBps" example:"17500"`
	IPv4         string  `json:"ipv4" example:"192.0.2.1"`
	IPv6         string  `json:"ipv6" example:"2001:db8::1"`
	Country      string  `json:"country" example:"DE"`
	CheckedAt    int64   `json:"checkedAt" example:"1710000000000"`
	GeoUpdatedAt int64   `json:"geoUpdatedAt" example:"1710000000000"`
	SampleCount  int64   `json:"sampleCount" example:"10"`
	TrafficBytes int64   `json:"-"`
}
