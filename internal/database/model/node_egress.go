package model

// NodeClientEgress is a master's policy received by a managed panel. Keep it
// outside settings and inbound snapshots, which are exported and re-adopted.
type NodeClientEgress struct {
	Channel string `gorm:"primaryKey;size:36" json:"-"`
	Routes  string `gorm:"not null" json:"-"`
}
