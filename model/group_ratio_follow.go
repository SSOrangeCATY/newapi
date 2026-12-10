package model

// GroupRatioFollow stores only non-secret connection aliases. A revision protects
// configuration edits; Attempt invalidates older concurrent upstream reads.
type GroupRatioFollow struct {
	GroupName       string `json:"group" gorm:"primaryKey;size:191"`
	Mode            string `json:"mode"`
	Value           string `json:"value"`
	Connection      string `json:"connection"`
	UpstreamGroup   string `json:"upstream_group"`
	IntervalSeconds int    `json:"interval_seconds"`
	Paused          bool   `json:"paused"`
	Effective       string `json:"effective"`
	LastUpstream    string `json:"last_upstream"`
	LastComputed    string `json:"last_computed"`
	LastSuccess     int64  `json:"last_success"`
	LastAttempt     int64  `json:"last_attempt"`
	LastError       string `json:"last_error"`
	Revision        int64  `json:"revision" gorm:"not null"`
	Attempt         int64  `json:"-" gorm:"not null"`
}
