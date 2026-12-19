package control

import (
	"context"
	"errors"
	"homelab/ufi-router/internal/platform"
)

var ErrBusy = errors.New("control_busy")
var ErrRecoveryRequired = errors.New("settings_recovery_required")

type MetricPoint struct {
	UptimeSeconds        float64  `json:"uptime_seconds"`
	CPUBusyPercent       *float64 `json:"cpu_busy_percent"`
	MemoryAvailableBytes uint64   `json:"memory_available_bytes"`
	WiFiRXBytes          uint64   `json:"wifi_rx_bytes"`
	WiFiTXBytes          uint64   `json:"wifi_tx_bytes"`
}

type Operation struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	State     string `json:"state"`
	Result    string `json:"result,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
}

type RouterStatus struct {
	Snapshot        platform.Snapshot `json:"snapshot"`
	History         []MetricPoint     `json:"history"`
	Operations      []Operation       `json:"operations"`
	SettingsChange  Outcome           `json:"settings_change"`
	Allowance       *AllowanceStatus  `json:"allowance,omitempty"`
	Busy            bool              `json:"busy"`
	ConnectionCheck *ConnectionReport `json:"connection_check,omitempty"`
	ConnectionTask  string            `json:"connection_task"`
	AllowanceAlert  *AlertStatus      `json:"allowance_alert,omitempty"`
	TelnyxAvailable bool              `json:"telnyx_available"`
}

type Action struct {
	Kind          string       `json:"kind"`
	Alert         *AlertConfig `json:"alert,omitempty"`
	CheckID       string       `json:"check_id,omitempty"`
	Config        *Config      `json:"config,omitempty"`
	TransactionID string       `json:"transaction_id,omitempty"`
}

type LogReport struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

type Controller interface {
	Status(context.Context) (RouterStatus, error)
	Settings(context.Context) (Config, error)
	Submit(context.Context, Action) (Operation, error)
	Logs(context.Context) (LogReport, error)
}
