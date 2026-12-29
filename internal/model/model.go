package model

import (
	"encoding/json"
	"time"
)

// Monitor keeps the common Uptime Kuma fields while retaining unknown fields
// so importing and exporting a backup does not silently discard configuration.
type Monitor struct {
	ID                 int                        `json:"id"`
	Name               string                     `json:"name"`
	Description        *string                    `json:"description"`
	PathName           string                     `json:"pathName"`
	Parent             *int                       `json:"parent"`
	ChildrenIDs        []int                      `json:"childrenIDs"`
	URL                string                     `json:"url"`
	Method             string                     `json:"method"`
	Hostname           *string                    `json:"hostname"`
	Port               *int                       `json:"port"`
	MaxRetries         int                        `json:"maxretries"`
	Weight             int                        `json:"weight"`
	Active             bool                       `json:"active"`
	ForceInactive      bool                       `json:"forceInactive"`
	Type               string                     `json:"type"`
	Timeout            int                        `json:"timeout"`
	Interval           int                        `json:"interval"`
	RetryInterval      int                        `json:"retryInterval"`
	ResendInterval     int                        `json:"resendInterval"`
	Keyword            *string                    `json:"keyword"`
	InvertKeyword      bool                       `json:"invertKeyword"`
	ExpiryNotification bool                       `json:"expiryNotification"`
	IgnoreTLS          bool                       `json:"ignoreTls"`
	UpsideDown         bool                       `json:"upsideDown"`
	PacketSize         int                        `json:"packetSize"`
	MaxRedirects       int                        `json:"maxredirects"`
	AcceptedStatus     []string                   `json:"accepted_statuscodes"`
	NotificationIDs    map[string]bool            `json:"notificationIDList"`
	Tags               json.RawMessage            `json:"tags"`
	Headers            json.RawMessage            `json:"headers"`
	Body               json.RawMessage            `json:"body"`
	BasicAuthUser      *string                    `json:"basic_auth_user"`
	BasicAuthPass      *string                    `json:"basic_auth_pass"`
	Group              string                     `json:"group,omitempty"`
	Private            bool                       `json:"private,omitempty"`
	CertDaysRemaining  *int                       `json:"certExpiryDaysRemaining,omitempty"`
	Extra              map[string]json.RawMessage `json:"-"`
}

func (m *Monitor) UnmarshalJSON(data []byte) error {
	type plain Monitor
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*m = Monitor(p)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	known := map[string]bool{}
	b, _ := json.Marshal(plain{})
	var zero map[string]json.RawMessage
	_ = json.Unmarshal(b, &zero)
	for k := range zero {
		known[k] = true
	}
	known["group"] = true
	known["private"] = true
	known["certExpiryDaysRemaining"] = true
	m.Extra = make(map[string]json.RawMessage)
	for k, v := range fields {
		if !known[k] {
			m.Extra[k] = v
		}
	}
	return nil
}

func (m Monitor) MarshalJSON() ([]byte, error) {
	type plain Monitor
	p := plain(m)
	p.Extra = nil
	base, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(base, &fields); err != nil {
		return nil, err
	}
	for k, v := range m.Extra {
		if _, exists := fields[k]; !exists {
			fields[k] = v
		}
	}
	return json.Marshal(fields)
}

func (m *Monitor) Normalize() {
	if m.Type == "" {
		m.Type = "http"
	}
	if m.Method == "" {
		m.Method = "GET"
	}
	if m.Interval < 5 {
		m.Interval = 60
	}
	if m.Timeout < 1 {
		m.Timeout = 10
	}
	if m.RetryInterval < 1 {
		m.RetryInterval = m.Interval
	}
	if m.MaxRetries < 0 {
		m.MaxRetries = 0
	}
	if len(m.AcceptedStatus) == 0 {
		m.AcceptedStatus = []string{"200-299"}
	}
	if m.NotificationIDs == nil {
		m.NotificationIDs = map[string]bool{}
	}
	if m.PathName == "" {
		m.PathName = m.Name
	}
	if m.Tags == nil {
		m.Tags = json.RawMessage("[]")
	}
	if m.Headers == nil {
		m.Headers = json.RawMessage("null")
	}
	if m.Body == nil {
		m.Body = json.RawMessage("null")
	}
}

type Notification struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	Active    bool   `json:"active"`
	UserID    int    `json:"userId,omitempty"`
	IsDefault bool   `json:"isDefault,omitempty"`
	Config    string `json:"config"`
}

type Heartbeat struct {
	Time   string `json:"time"`
	Ping   *int64 `json:"ping"`
	Status int    `json:"status"`
	Msg    string `json:"msg,omitempty"`
}

type Runtime struct {
	MonitorID     int       `json:"monitorId"`
	Status        int       `json:"status"`
	Message       string    `json:"message,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt"`
	Failures      int       `json:"failures"`
	ConfirmedDown bool      `json:"confirmedDown"`
}

type Settings struct {
	SiteName   string `json:"siteName"`
	PublicSlug string `json:"publicSlug"`
	PublicNote string `json:"publicNote"`
}

type State struct {
	BackupVersion string                 `json:"backupVersion"`
	Settings      Settings               `json:"settings"`
	Monitors      []Monitor              `json:"monitorList"`
	Notifications []Notification         `json:"notificationList"`
	Heartbeats    map[string][]Heartbeat `json:"heartbeats"`
	Runtime       map[int]Runtime        `json:"runtime"`
	NextMonitorID int                    `json:"nextMonitorId"`
	NextNotifyID  int                    `json:"nextNotificationId"`
}

func NewState() State {
	return State{
		BackupVersion: "1.23.16",
		Settings:      Settings{SiteName: "永生的服务监控", PublicSlug: "yyszone", PublicNote: "服务运行状态与历史心跳"},
		Monitors:      []Monitor{}, Notifications: []Notification{},
		Heartbeats: map[string][]Heartbeat{}, Runtime: map[int]Runtime{},
		NextMonitorID: 1, NextNotifyID: 1,
	}
}
