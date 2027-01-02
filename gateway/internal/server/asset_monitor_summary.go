package server

const monitorAlertPageSize = 25

// Each row describes one source-qualified metric, including the physical GPU.
type monitorIncident struct {
	monitorAsset
	Cluster    string `json:"cluster"`
	Instance   string `json:"instance"`
	Connection string `json:"connection"`
	Metric     string `json:"metric"`
	DeviceID   string `json:"device_id,omitempty"`
	State      string `json:"state"`
	Reason     string `json:"reason"`
	At         int64  `json:"last_sample_ms"`
	Opened     *int64 `json:"opened_ms,omitempty"`
}
type monitorSummary struct {
	Open        int               `json:"open"`
	Missing     int               `json:"missing"`
	Sources     int               `json:"sources"`
	Unmonitored int               `json:"unmonitored_sources"`
	To          int64             `json:"to_ms"`
	PageSize    int               `json:"page_size"`
	Items       []monitorIncident `json:"items"`
}

// Resolve grants before considering either counts or identities. The latest point
// and open incident are indexed lookups; historical samples are never enumerated.
