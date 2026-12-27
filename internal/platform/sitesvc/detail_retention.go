package sitesvc

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/store"
)

var (
	// ErrDetailRetentionRole means that only owners and admins may do this, and no API key.
	ErrDetailRetentionRole = errors.New("only owners and admins can change what is kept after the retention period, not API keys")
	// ErrConfirmDetailRemoval means that the change lets visit details be deleted for good, and
	// that the request does not say that the person knows it, or names another state of the project
	// than it has now: somebody has changed it since the person looked.
	ErrConfirmDetailRemoval = errors.New("this change deletes visit details for good, or the project was changed meanwhile; confirm it with confirm_detail_removal and the state that you saw")
	// ErrDetailsWhileImpersonating means that an administrator who is signed in as somebody else
	// asks for it. The person has to do it.
	ErrDetailsWhileImpersonating = errors.New("details cannot be given up while signed in as another user")
	// ErrRecentSignIn means that the change needs a recent sign-in, see SitePatch.RecentSignIn.
	ErrRecentSignIn = errors.New("this change needs a recent sign-in")
)

// Confirmation is what a request says of what the person who sends it knows.
type Confirmation struct {
	Removal bool // that details are deleted for good
	// SeenDays is the retention period that the person saw, before the change. It has to come with
	// every Removal, and to be the one that the project has when the change is stored.
	SeenDays *int
	// SeenRetention is the detail_retention that the person saw, or empty if the caller does not ask.
	SeenRetention string
}

func validDetailRetention(value string) error {
	if value != store.KeepDetails && value != store.KeepTotals {
		return fmt.Errorf("%w: detail_retention must be totals or keep", ErrInvalid)
	}
	return nil
}

// detailChange is a change of what a project keeps of its older days.
type detailChange struct {
	from, to         string
	fromDays, toDays int
}

func (c detailChange) shortens() bool {
	return c.toDays != 0 && (c.fromDays == 0 || c.toDays < c.fromDays)
}

// matters reports whether the change starts, stops or extends the removal of details.
func (c detailChange) matters() bool {
	return c.from != c.to || c.to == store.KeepTotals && c.shortens()
}

// check reports what is missing for the change: recent says that the person has signed in
// recently. Going back to all details needs no confirmation. The project has to be locked.
func (c detailChange) check(confirmed Confirmation, recent bool) error {
	switch {
	case confirmed.Removal && (confirmed.SeenDays == nil || *confirmed.SeenDays != c.fromDays || confirmed.SeenRetention != "" && confirmed.SeenRetention != c.from):
		return ErrConfirmDetailRemoval
	case !c.matters():
		return nil
	case c.to == store.KeepTotals && !confirmed.Removal:
		return ErrConfirmDetailRemoval
	case !recent:
		return ErrRecentSignIn
	}
	return nil
}

// update follows check in the same transaction. The trigger treats an unconfirmed
// shortening as a request from an older server.
func (c *detailChange) update(ctx context.Context, tx pgx.Tx, site store.Site) (store.Site, error) {
	if c.matters() && c.to == store.KeepTotals {
		if _, err := tx.Exec(ctx, `select set_config('supermetry.detail_removal_confirmed','yes',true)`); err != nil {
			return store.Site{}, fmt.Errorf("confirm detail removal: %w", err)
		}
	}
	updated, err := store.UpdateSite(ctx, tx, site)
	if err == nil {
		c.to, c.toDays = updated.DetailRetention, int(updated.RetentionClass)
	}
	return updated, err
}

// metadata is the audit entry of the change. since is what the database has stored with it.
func (c detailChange) metadata(since *time.Time) map[string]any {
	entry := map[string]any{"from": c.from, "to": c.to, "retention_days_from": c.fromDays, "retention_days": c.toDays}
	if starts := RemovalStarts(c.to, c.toDays, since); starts != nil {
		entry["starts_at"] = starts.UTC().Format(time.RFC3339)
	}
	return entry
}

// RemovalStarts is when the first details can be removed after somebody has chosen that, or nil
// if none are removed or if the project has had the setting from the start.
func RemovalStarts(detailRetention string, retentionDays int, since *time.Time) *time.Time {
	if detailRetention != store.KeepTotals || retentionDays == 0 || since == nil {
		return nil
	}
	starts := since.Add(closer.UnmarkTime).UTC()
	return &starts
}

// checkImpersonation lets an administrator who is signed in as somebody else only go back to
// all details.
func (c detailChange) checkImpersonation(principal authz.Principal) error {
	if principal.ImpersonatedBy != 0 && c.matters() && c.to != store.KeepDetails {
		return ErrDetailsWhileImpersonating
	}
	return nil
}

// checkDetailRole asks the database, because the role can have changed since the request began.
func checkDetailRole(ctx context.Context, tx pgx.Tx, principal authz.Principal) error {
	if principal.Role != authz.RoleOwner && principal.Role != authz.RoleAdmin {
		return ErrDetailRetentionRole
	}
	var allowed bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from memberships where org_id=$1 and user_id=$2 and role in ('owner','admin'))`,
		principal.OrgID, principal.UserID).Scan(&allowed); err != nil {
		return fmt.Errorf("check the role: %w", err)
	}
	if !allowed {
		return ErrDetailRetentionRole
	}
	return nil
}
