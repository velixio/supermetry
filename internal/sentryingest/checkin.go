package sentryingest

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"supermetry/internal/appmonitors"
	"supermetry/internal/apprelease"
	"supermetry/internal/textcut"
)

// MaxCheckInBytes bounds one check_in item payload.
const MaxCheckInBytes = 16 << 10

// maxCrontab is the longest schedule that app_monitors stores.
const maxCrontab = 200

// CheckInQueue takes parsed check-ins for the monitor writer. Enqueue must not
// block and must not read the database; it counts its own drops. A nil queue
// discards check-ins.
type CheckInQueue interface {
	Enqueue(appmonitors.CheckIn) bool
}

type checkInPayload struct {
	CheckInID     string          `json:"check_in_id"`
	MonitorSlug   string          `json:"monitor_slug"`
	Status        string          `json:"status"`
	Duration      *float64        `json:"duration"`
	Release       string          `json:"release"`
	Environment   string          `json:"environment"`
	MonitorConfig json.RawMessage `json:"monitor_config"`
}

// monitorPayload keeps its fields as they came: one of the wrong type must not lose
// the others, nor the check-in.
type monitorPayload struct {
	Schedule              json.RawMessage `json:"schedule"`
	CheckInMargin         json.RawMessage `json:"checkin_margin"`
	MaxRuntime            json.RawMessage `json:"max_runtime"`
	Timezone              json.RawMessage `json:"timezone"`
	FailureIssueThreshold json.RawMessage `json:"failure_issue_threshold"`
	RecoveryThreshold     json.RawMessage `json:"recovery_threshold"`
}

type schedulePayload struct {
	Type  json.RawMessage `json:"type"`
	Value json.RawMessage `json:"value"`
	Unit  json.RawMessage `json:"unit"`
}

// readField reads a field into v, which keeps its value when the field is missing or
// null. It is false when the field has another type.
func readField(raw json.RawMessage, v any) bool {
	return len(raw) == 0 || json.Unmarshal(raw, v) == nil
}

// ParseCheckIn reads a Sentry check_in item (the format the SDKs' monitor
// helpers send: check_in_id, monitor_slug, status, duration in seconds,
// release, environment and an optional monitor_config). The result is stamped
// with the site and receive time by the caller. Slugs are lowercased; an
// invalid slug, status or id is an error. A monitor_config that cannot be used
// is not: the job ran.
func ParseCheckIn(payload []byte) (appmonitors.CheckIn, error) {
	if len(payload) > MaxCheckInBytes {
		return appmonitors.CheckIn{}, errors.New("check-in too large")
	}
	var p checkInPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return appmonitors.CheckIn{}, fmt.Errorf("check-in json: %w", err)
	}
	id, ok := appmonitors.NormalizeUUID(p.CheckInID)
	if !ok {
		return appmonitors.CheckIn{}, errors.New("check-in has no valid check_in_id")
	}
	slug := strings.ToLower(textcut.TrimSpace(p.MonitorSlug))
	if !slugPattern(slug) {
		return appmonitors.CheckIn{}, errors.New("check-in has an invalid monitor_slug")
	}
	switch p.Status {
	case appmonitors.StatusOK, appmonitors.StatusError, appmonitors.StatusInProgress:
	default:
		return appmonitors.CheckIn{}, fmt.Errorf("check-in has an unsupported status %q", p.Status)
	}
	env := textcut.TrimSpace(p.Environment)
	if env == "" {
		env = appmonitors.DefaultEnvironment
	}
	if len(env) > 64 {
		return appmonitors.CheckIn{}, errors.New("check-in environment is too long")
	}
	ci := appmonitors.CheckIn{Slug: slug, Environment: env, ID: id, Status: p.Status, Release: truncate(p.Release, apprelease.MaxLength)}
	if p.Duration != nil && *p.Duration >= 0 && *p.Duration < 1e9 && !math.IsNaN(*p.Duration) {
		ms := int64(*p.Duration * 1000)
		ci.DurationMS = &ms
	}
	if len(p.MonitorConfig) > 0 && string(p.MonitorConfig) != "null" {
		ci.Config = parseMonitorConfig(p.MonitorConfig)
	}
	return ci, nil
}

func slugPattern(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.Clone(strings.ToValidUTF8(s[:n], ""))
}

func parseMonitorConfig(raw json.RawMessage) *appmonitors.Config {
	cfg := &appmonitors.Config{}
	var p monitorPayload
	if json.Unmarshal(raw, &p) != nil {
		cfg.Refused = "monitor_config must be an object"
		return cfg
	}
	if !readField(p.Timezone, &cfg.TZ) {
		cfg.RefusedZone = "timezone must be a string"
	}
	cfg.TZ = truncate(cfg.TZ, 65) // no zone has more than 64 bytes
	cfg.ScheduleType, cfg.Schedule, cfg.Refused = parseSchedule(p.Schedule)

	var margin, runtime float64
	for _, f := range []struct {
		name string
		raw  json.RawMessage
		v    any
	}{
		{"checkin_margin", p.CheckInMargin, &margin},
		{"max_runtime", p.MaxRuntime, &runtime},
		{"failure_issue_threshold", p.FailureIssueThreshold, &cfg.FailureThreshold},
		{"recovery_threshold", p.RecoveryThreshold, &cfg.RecoveryThreshold},
	} {
		if !readField(f.raw, f.v) {
			cfg.Ignored = append(cfg.Ignored, f.name)
		}
	}
	cfg.MarginMinutes, cfg.MaxRuntimeMinutes = wholeMinutes(margin), wholeMinutes(runtime)
	return cfg
}

// parseSchedule returns the type and value of a schedule, neither when there is none,
// or why it cannot be read.
func parseSchedule(raw json.RawMessage) (typ, value, refused string) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", "", ""
	}
	var p schedulePayload
	if json.Unmarshal(raw, &p) != nil {
		return "", "", "schedule must be an object"
	}
	if !readField(p.Type, &typ) {
		return "", "", "the type of a schedule must be a string"
	}
	switch typ {
	case appmonitors.ScheduleCrontab:
		readable := readField(p.Value, &value)
		if value = textcut.TrimSpace(value); !readable || value == "" {
			return "", "", "the value of a crontab must be a cron expression in a string"
		}
		if len(value) > maxCrontab {
			return "", "", fmt.Sprintf("the cron expression is longer than %d characters", maxCrontab)
		}
		return typ, value, ""
	case appmonitors.ScheduleInterval:
		var n float64
		var unit string
		if !readField(p.Value, &n) || n < 1 || n != math.Trunc(n) || n > 10_000 {
			return "", "", "the value of an interval must be a whole number from 1 to 10000"
		}
		if !readField(p.Unit, &unit) {
			return "", "", "the unit of an interval must be a string"
		}
		return typ, appmonitors.IntervalValue(int(n), unit), ""
	default:
		return "", "", fmt.Sprintf("unknown schedule type %q", truncate(typ, 64))
	}
}

// wholeMinutes rounds a positive minutes value up to a whole minute.
func wholeMinutes(v float64) int {
	if math.IsNaN(v) || v <= 0 {
		return 0
	}
	return int(math.Min(math.Ceil(v), 1440))
}

// checkInAt is the time a check-in is stamped with: the receive time.
func checkInAt(now time.Time) time.Time { return now.UTC() }
