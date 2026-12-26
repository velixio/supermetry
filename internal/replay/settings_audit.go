package replay

import (
	"context"
	"reflect"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/config"
	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authz"
	"supermetry/internal/sites"
)

// SettingChange is one changed setting in the metadata of an audit entry.
type SettingChange struct {
	Setting string `json:"setting"`
	Old     any    `json:"old"`
	New     any    `json:"new"`
}

// AuditSettings records in tx which settings of a project change from stored to next. It
// compares the values that the project has chosen, or the defaults, without the limits of the
// instance and the organization. Without a change it writes nothing.
func AuditSettings(ctx context.Context, tx pgx.Tx, principal authz.Principal, siteID int32, stored []byte, next sites.ReplaySiteInput) error {
	before, err := sites.ParseReplaySiteInput(stored)
	changes := settingChanges(before, next, err == nil)
	if len(changes) == 0 {
		return nil
	}
	return audit.Write(ctx, tx, principal, "site.replay_settings_changed", "site", int64(siteID), map[string]any{"changes": changes})
}

// settingChanges lists the settings that differ. Without readable old settings it lists all,
// with null as the old value.
func settingChanges(before, after sites.ReplaySiteInput, readable bool) []SettingChange {
	was, is := chosenSettings(before), chosenSettings(after)
	changes := []SettingChange{}
	for i, change := range is {
		if readable {
			change.Old = was[i].New
			if reflect.DeepEqual(change.Old, change.New) {
				continue
			}
		}
		changes = append(changes, change)
	}
	return changes
}

func chosenSettings(in sites.ReplaySiteInput) []SettingChange {
	in.OrgRetentionCapDays = nil
	s := ResolveSite(config.ReplayEnv{}, in)
	return []SettingChange{
		{Setting: "enabled", New: s.ConfiguredEnabled},
		{Setting: "consent", New: s.Consent},
		{Setting: "mask", New: s.Mask.V},
		{Setting: "sample_rate", New: s.SampleRate.V},
		{Setting: "retention_days", New: s.RetentionDays.V},
		{Setting: "quota_bytes", New: s.QuotaBytes.V},
		{Setting: "triggers.error", New: s.Triggers.Error},
		{Setting: "triggers.rage_click", New: s.Triggers.RageClick},
		{Setting: "triggers.url", New: s.Triggers.URL},
		{Setting: "triggers.manual", New: s.Triggers.Manual},
		{Setting: "triggers.url_patterns", New: s.Triggers.URLPatterns},
	}
}
