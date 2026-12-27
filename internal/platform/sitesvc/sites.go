// Package sitesvc manages tracked sites and the analytics-core site registry.
package sitesvc

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/db"
	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/store"
	"supermetry/internal/privacy"
	coresites "supermetry/internal/sites"
	siteicon "supermetry/internal/sites/icon"
)

const maxCreateAttempts = 8

var (
	ErrForbidden = errors.New("forbidden")
	ErrInvalid   = errors.New("invalid site")
	ErrNotFound  = errors.New("site not found")
	// ErrSlugTaken means another live site in the organization already uses the slug.
	ErrSlugTaken = errors.New("site slug is already used")
	// ErrSiteLimit means the organization already has the most live sites a
	// non-admin may create or restore. ErrLimit is the same error.
	ErrSiteLimit = errors.New("site limit reached")
	ErrLimit     = ErrSiteLimit

	publicIDEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)
	hostLabelPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

type SitePatch struct {
	Name                  *string
	Hosts                 *[]string
	TZ                    *string
	RetentionDays         *int
	ExcludeIPs            *[]string
	ExcludePaths          *[]string
	ExcludeCountries      *[]string
	Tracker               *coresites.TrackerSettingsInput
	ProfilesEnabled       *bool
	HeatmapsEnabled       *bool
	RespectPrivacySignals *bool
	StrictOrigin          *bool
	BlockedReferrers      *[]string
	RevenueCurrency       *string
	Slug                  *string
	// DetailRetention is store.KeepTotals or store.KeepDetails. Choosing totals, or a shorter
	// retention period with it, needs Confirmed, and every change of it RecentSignIn,
	// which says that the caller has checked the sign-in. Without it the answer is ErrRecentSignIn.
	DetailRetention *string
	Confirmed       Confirmation
	RecentSignIn    bool
}

type Sites struct {
	trackingMode   privacy.Mode
	store          *store.Store
	registry       *Registry
	now            func() time.Time
	discoverIcon   func(context.Context, string) string
	invalidateSite func(int32)
	maxSites       int
	// requireDomain rejects new single-label hosts (managed instances only).
	requireDomain      bool
	restoreInvalidator interface{ Invalidate() error }
	// defaultRetention is the retention a new site gets when the request names none.
	defaultRetention int
	// noForever rejects retention 0 ("keep forever") for new values; zero value allows it.
	noForever bool
}

var malformedTrackerLogged sync.Map

func New(data *store.Store, registry *Registry, modes ...privacy.Mode) *Sites {
	mode := privacy.Anonymous
	if len(modes) > 0 {
		mode = modes[0]
	}
	return &Sites{store: data, registry: registry, restoreInvalidator: registry, now: time.Now, discoverIcon: siteicon.Discover, trackingMode: mode, defaultRetention: 30}
}

// SetRetentionPolicy sets the retention new sites get by default and whether
// "keep forever" (0) may be chosen. Configure it before serving requests.
func (s *Sites) SetRetentionPolicy(defaultDays int, allowForever bool) {
	s.defaultRetention, s.noForever = defaultDays, !allowForever
}

// RetentionPolicy reports the default retention for new sites and whether
// "keep forever" may be chosen.
func (s *Sites) RetentionPolicy() (defaultDays int, allowForever bool) {
	return s.defaultRetention, !s.noForever
}

// checkForever rejects a new "keep forever" retention when the instance does not offer it.
func (s *Sites) checkForever(days int) error {
	if days == 0 && s.noForever {
		return fmt.Errorf("%w: keeping events forever is not offered on this instance; choose 7, 30, 90 or 365 days", ErrInvalid)
	}
	return nil
}

// SetSiteLimit caps live non-demo sites created or restored for an organization
// by anyone who is not an instance admin. Zero means no limit.
func (s *Sites) SetSiteLimit(max int) { s.maxSites = max }

// SetRequireDomain makes new hosts have to look like a domain (contain a dot),
// except localhost and IP literals. Hosts a site already stores stay valid.
func (s *Sites) SetRequireDomain(v bool) { s.requireDomain = v }

// SetInvalidator replaces the post-restore registry invalidator.
func (s *Sites) SetInvalidator(invalidator interface{ Invalidate() error }) {
	s.restoreInvalidator = invalidator
}

// SetClock replaces the lifecycle clock. Configure it before serving requests.
func (s *Sites) SetClock(now func() time.Time) {
	s.now = now
}

// hostless reports kinds that have no allowed hosts (pixel and app projects).
func hostless(kind string) bool {
	return kind == coresites.KindPixel || kind == coresites.KindApp
}

// CreateInput is a new project. Pixel and app projects need no hosts or currency.
type CreateInput struct {
	Name            string
	Kind            string
	Hosts           []string
	Timezone        string
	RetentionDays   int
	RevenueCurrency string
	// DetailRetention is store.KeepTotals if it is empty. A new project has nothing to lose, so
	// it needs neither a confirmation nor a waiting time.
	DetailRetention string
}

func (s *Sites) Create(ctx context.Context, principal authz.Principal, input any, legacy ...any) (coresites.Site, error) {
	var in CreateInput
	switch value := input.(type) {
	case CreateInput:
		in = value
	case string:
		if len(legacy) != 4 {
			return coresites.Site{}, fmt.Errorf("%w: invalid create input", ErrInvalid)
		}
		hosts, hostsOK := legacy[0].([]string)
		timezone, timezoneOK := legacy[1].(string)
		retentionDays, retentionOK := legacy[2].(int)
		currency, currencyOK := legacy[3].(string)
		if !hostsOK || !timezoneOK || !retentionOK || !currencyOK {
			return coresites.Site{}, fmt.Errorf("%w: invalid create input", ErrInvalid)
		}
		in = CreateInput{Name: value, Hosts: hosts, Timezone: timezone, RetentionDays: retentionDays, RevenueCurrency: currency}
	default:
		return coresites.Site{}, fmt.Errorf("%w: invalid create input", ErrInvalid)
	}
	if !authz.Can(principal, authz.ActionSiteCreate, 0) {
		return coresites.Site{}, ErrForbidden
	}
	if in.Kind == "" {
		in.Kind = coresites.KindWeb
	}
	var (
		name      string
		hosts     []string
		location  *time.Location
		retention db.RetentionClass
		err       error
		state     = string(coresites.RevenueCurrencyConfigured)
	)
	switch in.Kind {
	case coresites.KindWeb:
		name, hosts, location, retention, err = validateSite(in.Name, in.Hosts, in.Timezone, in.RetentionDays, s.requireDomain, nil)
		// Without a currency the project stays unconfigured; an owner picks it once later.
		if in.RevenueCurrency == "" {
			state = string(coresites.RevenueCurrencyUnconfigured)
		} else if err == nil && !coresites.ValidCurrency(in.RevenueCurrency) {
			err = fmt.Errorf("%w: revenue currency must be three uppercase letters", ErrInvalid)
		}
	case coresites.KindPixel, coresites.KindApp:
		name, _, location, retention, err = validateSite(in.Name, []string{in.Kind + ".invalid"}, in.Timezone, in.RetentionDays, false, nil)
		hosts, in.RevenueCurrency, state = []string{}, "", string(coresites.RevenueCurrencyUnconfigured)
	default:
		err = fmt.Errorf("%w: kind must be web, pixel or app", ErrInvalid)
	}
	if err == nil {
		err = s.checkForever(in.RetentionDays)
	}
	if in.DetailRetention == "" {
		in.DetailRetention = store.KeepTotals
	}
	if err == nil {
		err = validDetailRetention(in.DetailRetention)
	}
	if err != nil {
		return coresites.Site{}, err
	}

	var created store.Site
	err = s.store.Tx(ctx, func(tx pgx.Tx) error {
		current, err := currentSitePrincipal(ctx, tx, principal)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrForbidden
		}
		if err != nil {
			return err
		}
		if !authz.Can(current, authz.ActionSiteCreate, 0) {
			return ErrForbidden
		}
		if err := s.checkSiteLimit(ctx, tx, principal, 1); err != nil {
			return err
		}
		for attempt := 0; attempt < maxCreateAttempts; attempt++ {
			publicID, err := newPublicID()
			if err != nil {
				return err
			}
			created, err = store.CreateSite(ctx, tx, store.Site{
				OrgID: principal.OrgID, PublicID: publicID, Name: name, Kind: in.Kind,
				AllowedHosts: hosts, Timezone: location.String(), RetentionClass: int16(retention),
				RespectPrivacySignals: true, RevenueCurrency: in.RevenueCurrency, RevenueCurrencyState: state,
				DetailRetention: in.DetailRetention,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if in.Kind == coresites.KindApp {
				if err := coresites.InsertAppHashSecret(ctx, tx, created.ID); err != nil {
					return err
				}
			}
			return audit.Write(ctx, tx, principal, "site.created", "site", int64(created.ID), map[string]any{
				"name": name, "timezone": location.String(), "retention_days": int(created.RetentionClass), "revenue_currency": in.RevenueCurrency,
				"detail_retention": created.DetailRetention,
			})
		}
		return errors.New("generate unique site public ID")
	})
	if err != nil {
		return coresites.Site{}, err
	}
	if err := s.registry.Invalidate(); err != nil {
		return coresites.Site{}, fmt.Errorf("refresh site registry: %w", err)
	}
	return coreSite(created)
}

func (s *Sites) Update(ctx context.Context, principal authz.Principal, id int32, patch SitePatch) (coresites.Site, error) {
	if !authz.Can(principal, authz.ActionSiteEdit, id) {
		return coresites.Site{}, ErrForbidden
	}
	if (patch.ProfilesEnabled != nil || patch.HeatmapsEnabled != nil || patch.Tracker != nil || patch.ExcludeCountries != nil || patch.StrictOrigin != nil || patch.BlockedReferrers != nil || patch.RevenueCurrency != nil) &&
		principal.Role != authz.RoleOwner && principal.Role != authz.RoleAdmin {
		return coresites.Site{}, ErrForbidden
	}
	if patch.ProfilesEnabled != nil && *patch.ProfilesEnabled && s.trackingMode != privacy.Identified {
		return coresites.Site{}, fmt.Errorf("%w: profiles require SUPERMETRY_TRACKING_MODE=identified", ErrInvalid)
	}
	if patch.DetailRetention != nil {
		if err := validDetailRetention(*patch.DetailRetention); err != nil {
			return coresites.Site{}, err
		}
	}
	var updated store.Site
	err := s.store.Tx(ctx, func(tx pgx.Tx) error {
		current, err := store.SiteForUpdate(ctx, tx, principal.OrgID, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		details := detailChange{from: current.DetailRetention, to: current.DetailRetention, fromDays: int(current.RetentionClass), toDays: int(current.RetentionClass)}
		if patch.Name != nil {
			current.Name = *patch.Name
		}
		storedHosts := append([]string(nil), current.AllowedHosts...)
		if patch.Hosts != nil {
			current.AllowedHosts = append([]string(nil), (*patch.Hosts)...)
		}
		if patch.TZ != nil {
			current.Timezone = *patch.TZ
		}
		if patch.RetentionDays != nil {
			// Re-saving a site's existing forever retention stays allowed.
			if int(current.RetentionClass) != *patch.RetentionDays {
				if err := s.checkForever(*patch.RetentionDays); err != nil {
					return err
				}
			}
			current.RetentionClass = int16(*patch.RetentionDays)
		}
		if patch.ExcludeIPs != nil {
			current.ExcludeIPs = append([]string(nil), (*patch.ExcludeIPs)...)
		}
		if patch.ExcludePaths != nil {
			current.ExcludePaths = append([]string(nil), (*patch.ExcludePaths)...)
		}
		if patch.ExcludeCountries != nil {
			current.ExcludeCountries = append([]string(nil), (*patch.ExcludeCountries)...)
		}
		if patch.Tracker != nil {
			merged := mergeTrackerSettings(ParseStoredTracker(current.ID, current.Tracker), *patch.Tracker)
			current.Tracker, err = json.Marshal(merged)
			if err != nil {
				return fmt.Errorf("encode tracker settings: %w", err)
			}
		}
		if patch.Slug != nil {
			if !coresites.ValidSlug(*patch.Slug) {
				return fmt.Errorf("%w: slug must be 1 to 63 lowercase letters, digits or single hyphens, not a reserved word or a 12-character id", ErrInvalid)
			}
			current.Slug = *patch.Slug
		}
		if patch.ProfilesEnabled != nil {
			current.ProfilesEnabled = *patch.ProfilesEnabled
		}
		if patch.HeatmapsEnabled != nil {
			current.HeatmapsEnabled = *patch.HeatmapsEnabled
		}
		if patch.RespectPrivacySignals != nil {
			current.RespectPrivacySignals = *patch.RespectPrivacySignals
		}
		if patch.StrictOrigin != nil {
			current.StrictOrigin = *patch.StrictOrigin
		}
		if patch.BlockedReferrers != nil {
			blocked, err := coresites.NormalizeBlockedReferrers(*patch.BlockedReferrers, coresites.MaxBlockedReferrers)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrInvalid, err)
			}
			current.BlockedReferrers = blocked
		}
		if patch.RevenueCurrency != nil {
			currency := strings.TrimSpace(*patch.RevenueCurrency)
			if !coresites.ValidCurrency(currency) {
				return fmt.Errorf("%w: revenue currency must be three uppercase letters", ErrInvalid)
			}
			switch coresites.RevenueCurrencyState(current.RevenueCurrencyState) {
			case coresites.RevenueCurrencyUnconfigured, coresites.RevenueCurrencyConflict:
				if _, err := tx.Exec(ctx, `update sites set revenue_currency=$3,revenue_currency_state='configured' where id=$1 and org_id=$2 and revenue_currency_state in ('unconfigured','conflict')`, id, principal.OrgID, currency); err != nil {
					return fmt.Errorf("set immutable revenue currency: %w", err)
				}
				current.RevenueCurrency, current.RevenueCurrencyState = currency, string(coresites.RevenueCurrencyConfigured)
			case coresites.RevenueCurrencyConfigured:
				if current.RevenueCurrency != currency {
					return fmt.Errorf("%w: revenue currency is permanent once selected", ErrInvalid)
				}
			default:
				return fmt.Errorf("%w: invalid revenue currency state", ErrInvalid)
			}
		}
		if patch.DetailRetention != nil {
			if current.IsDemo && *patch.DetailRetention != store.KeepDetails {
				return fmt.Errorf("%w: a demo project keeps all details", ErrInvalid)
			}
			current.DetailRetention = *patch.DetailRetention
		}
		validationHosts := current.AllowedHosts
		if hostless(current.Kind) {
			validationHosts = []string{current.Kind + ".invalid"}
		}
		name, hosts, location, retention, err := validateSite(
			current.Name, validationHosts, current.Timezone, int(current.RetentionClass), s.requireDomain, storedHosts,
		)
		if err != nil {
			return err
		}
		if hostless(current.Kind) {
			hosts = []string{}
		}
		current.Name, current.AllowedHosts = name, hosts
		current.Timezone, current.RetentionClass = location.String(), int16(retention)
		details.to, details.toDays = current.DetailRetention, int(retention)
		if details.matters() {
			if err := checkDetailRole(ctx, tx, principal); err != nil {
				return err
			}
			if err := details.checkImpersonation(principal); err != nil {
				return err
			}
		}
		if err := details.check(patch.Confirmed, patch.RecentSignIn); err != nil {
			return err
		}
		exclusions, err := coresites.CompileExclusions(current.ExcludeIPs, current.ExcludePaths, current.ExcludeCountries)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		current.ExcludeIPs = append([]string(nil), exclusions.IPRules...)
		current.ExcludePaths = append([]string(nil), exclusions.PathRules...)
		current.ExcludeCountries = append([]string(nil), exclusions.CountryRules...)
		updated, err = details.update(ctx, tx, current)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "sites_org_slug_key" {
			return ErrSlugTaken
		}
		if err != nil {
			return err
		}
		metadata := map[string]any{
			"name": name, "timezone": location.String(), "retention_days": details.toDays,
			"heatmaps_enabled":        current.HeatmapsEnabled,
			"respect_privacy_signals": current.RespectPrivacySignals,
			"strict_origin":           current.StrictOrigin,
		}
		if patch.Slug != nil {
			metadata["slug"] = current.Slug
		}
		if patch.ProfilesEnabled != nil {
			metadata["profiles_enabled"] = current.ProfilesEnabled
		}
		if patch.Tracker != nil {
			metadata["tracker"] = patch.Tracker
		}
		if patch.ExcludeCountries != nil {
			metadata["exclude_countries"] = current.ExcludeCountries
		}
		if patch.BlockedReferrers != nil {
			metadata["blocked_referrers"] = current.BlockedReferrers
		}
		if patch.RevenueCurrency != nil {
			metadata["revenue_currency"] = current.RevenueCurrency
		}
		if details.matters() {
			if err := audit.Write(ctx, tx, principal, "site.detail_retention_changed", "site", int64(id), details.metadata(updated.DetailRemovalSince)); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, principal, "site.updated", "site", int64(id), metadata)
	})
	if errors.Is(err, ErrConfirmDetailRemoval) {
		// Another server can have stored the change that the person has not seen. The answer asks to
		// read the project again, so that must not come from an old snapshot.
		if refreshErr := s.registry.Invalidate(); refreshErr != nil {
			slog.WarnContext(ctx, "refresh of the project list failed", "error", refreshErr)
		}
	}
	if err != nil {
		return coresites.Site{}, err
	}
	if err := s.registry.Invalidate(); err != nil {
		return coresites.Site{}, fmt.Errorf("refresh site registry: %w", err)
	}
	if patch.RevenueCurrency != nil && s.invalidateSite != nil {
		s.invalidateSite(id)
	}
	return coreSite(updated)
}

// AdminSetRetention changes a site's retention class on behalf of an instance
// admin, without an organization principal. It validates and stores the class
// exactly as an owner edit does and audits the change on the instance log. It
// returns store.ErrNotFound for a missing or deleted site. With a project that keeps only totals,
// a shorter period needs what SitePatch says about it, and has the same waiting time. A list of many
// projects can be old, so the confirmation has to name both parts of the state that was seen.
func (s *Sites) AdminSetRetention(ctx context.Context, actorUserID int64, siteID int32, days int, confirmed Confirmation, recentSignIn bool) (store.Site, error) {
	if _, ok := retentionClass(days); !ok {
		return store.Site{}, fmt.Errorf("%w: unsupported retention", ErrInvalid)
	}
	if err := s.checkForever(days); err != nil {
		return store.Site{}, err
	}
	var updated store.Site
	err := s.store.Tx(ctx, func(tx pgx.Tx) error {
		if allowed, err := store.InstanceAdminActive(ctx, tx, actorUserID); err != nil {
			return err
		} else if !allowed {
			return ErrForbidden
		}
		var orgID int64
		err := tx.QueryRow(ctx, `select org_id from sites where id=$1 and deleted_at is null`, siteID).Scan(&orgID)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		current, err := store.SiteForUpdate(ctx, tx, orgID, siteID)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		from := int(current.RetentionClass)
		validationHosts := current.AllowedHosts
		if hostless(current.Kind) {
			validationHosts = []string{current.Kind + ".invalid"}
		}
		_, _, _, retention, err := validateSite(current.Name, validationHosts, current.Timezone, days, false, nil)
		if err != nil {
			return err
		}
		current.RetentionClass = int16(retention)
		details := detailChange{from: current.DetailRetention, to: current.DetailRetention, fromDays: from, toDays: int(retention)}
		if confirmed.Removal && confirmed.SeenRetention == "" {
			return ErrConfirmDetailRemoval
		}
		if err := details.check(confirmed, recentSignIn); err != nil {
			return err
		}
		updated, err = details.update(ctx, tx, current)
		if err != nil {
			return err
		}
		metadata := map[string]any{"from": from, "to": details.toDays, "detail_retention": updated.DetailRetention}
		if details.matters() {
			metadata["details_removed_from"] = RemovalStarts(updated.DetailRetention, details.toDays, updated.DetailRemovalSince)
			// The members of the organization see this one.
			if err := store.WriteAudit(ctx, tx, store.AuditEntry{
				OrgID: orgID, ActorUserID: actorUserID, Action: "site.detail_retention_changed", TargetType: "site", TargetID: int64(siteID),
				Metadata: details.metadata(updated.DetailRemovalSince),
			}); err != nil {
				return err
			}
		}
		return store.WriteInstanceAudit(ctx, tx, store.InstanceAuditEntry{
			ActorUserID: actorUserID, Action: "instance.site.retention_changed", TargetType: "site", TargetID: int64(siteID),
			Metadata: metadata,
		})
	})
	if err != nil {
		return store.Site{}, err
	}
	if err := s.registry.Invalidate(); err != nil {
		return store.Site{}, fmt.Errorf("refresh site registry: %w", err)
	}
	return updated, nil
}

func (s *Sites) SetQueryInvalidator(invalidate func(int32)) { s.invalidateSite = invalidate }

// Invalidate reloads the active-site registry after a transaction that changes
// several sites at once, such as organization deletion.
func (s *Sites) Invalidate() error { return s.registry.Invalidate() }

func (s *Sites) Delete(ctx context.Context, principal authz.Principal, id int32) error {
	if !authz.Can(principal, authz.ActionSiteDelete, id) {
		return ErrForbidden
	}
	err := s.store.Tx(ctx, func(tx pgx.Tx) error {
		current, err := currentSitePrincipal(ctx, tx, principal)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrForbidden
		}
		if err != nil {
			return err
		}
		if !authz.Can(current, authz.ActionSiteDelete, id) {
			return ErrForbidden
		}
		if err := store.SoftDeleteSiteAt(ctx, tx, principal.OrgID, id, s.now()); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		return audit.Write(ctx, tx, principal, "site.deleted", "site", int64(id), nil)
	})
	if err != nil {
		return err
	}
	if err := s.registry.Invalidate(); err != nil {
		return fmt.Errorf("refresh site registry: %w", err)
	}
	return nil
}

func (s *Sites) Restore(ctx context.Context, principal authz.Principal, id int32) error {
	if principal.Role != authz.RoleOwner && principal.Role != authz.RoleAdmin {
		return ErrForbidden
	}
	err := s.store.Tx(ctx, func(tx pgx.Tx) error {
		current, err := currentSiteRestorePrincipal(ctx, tx, principal)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrForbidden
		}
		if err != nil {
			return err
		}
		if current.Role != authz.RoleOwner && current.Role != authz.RoleAdmin {
			return ErrForbidden
		}
		if err := store.RestoreSite(ctx, tx, principal.OrgID, id, s.now()); err != nil {
			return err
		}
		if err := s.checkSiteLimit(ctx, tx, current, 0); err != nil {
			return err
		}
		return audit.Write(ctx, tx, principal, "site.restored", "site", int64(id), nil)
	})
	if err != nil {
		return err
	}
	if s.restoreInvalidator != nil {
		if err := s.restoreInvalidator.Invalidate(); err != nil {
			slog.WarnContext(ctx, "refresh site registry after restore", "err", err)
		}
	}
	return nil
}

func (s *Sites) checkSiteLimit(ctx context.Context, tx pgx.Tx, principal authz.Principal, adding int) error {
	if s.maxSites <= 0 {
		return nil
	}
	if principal.UserID != 0 {
		var admin bool
		if err := tx.QueryRow(ctx, `select is_admin from users where id=$1`, principal.UserID).Scan(&admin); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		} else if admin {
			return nil
		}
	}
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from sites where org_id=$1 and deleted_at is null and not is_demo`, principal.OrgID).Scan(&count); err != nil {
		return fmt.Errorf("count live sites: %w", err)
	}
	if count+adding > s.maxSites {
		return fmt.Errorf("%w: this organization already has %d sites; ask an instance admin to add more", ErrSiteLimit, s.maxSites)
	}
	return nil
}

func (s *Sites) ListDeleted(ctx context.Context, principal authz.Principal) ([]store.DeletedSite, error) {
	if principal.Role != authz.RoleOwner && principal.Role != authz.RoleAdmin {
		return nil, ErrForbidden
	}
	return store.DeletedSites(ctx, s.store.Pool, principal.OrgID, s.now())
}

func currentSiteRestorePrincipal(ctx context.Context, tx pgx.Tx, principal authz.Principal) (authz.Principal, error) {
	if principal.Role == authz.RoleKey {
		return authz.Principal{}, pgx.ErrNoRows
	}
	current := authz.Principal{OrgID: principal.OrgID, UserID: principal.UserID}
	err := tx.QueryRow(ctx, `
		select role,site_ids,capabilities,billing_admin
		from memberships where org_id=$1 and user_id=$2 for share`,
		principal.OrgID, principal.UserID,
	).Scan(&current.Role, &current.SiteIDs, &current.Capabilities, &current.BillingAdmin)
	return current, err
}

func currentSitePrincipal(ctx context.Context, tx pgx.Tx, principal authz.Principal) (authz.Principal, error) {
	if principal.Role != authz.RoleKey {
		return store.CurrentMemberForUpdate(ctx, tx, principal.OrgID, principal.UserID)
	}
	var orgID int64
	if err := tx.QueryRow(ctx, `select id from orgs where id=$1 and deleted_at is null for share`, principal.OrgID).Scan(&orgID); err != nil {
		return authz.Principal{}, err
	}
	key, err := store.APIKeyForDelegation(ctx, tx, principal.OrgID, principal.KeyID)
	if err != nil {
		return authz.Principal{}, err
	}
	if !authz.ValidScopes(key.Scopes) {
		return authz.Principal{}, pgx.ErrNoRows
	}
	return authz.Principal{
		OrgID: principal.OrgID, KeyID: key.ID, Role: authz.RoleKey,
		SiteIDs: key.SiteIDs, Scopes: key.Scopes,
	}, nil
}

// RefreshIcon discovers and stores the favicon for the site's first allowed
// host. Discovery deliberately happens outside a database transaction.
func (s *Sites) RefreshIcon(ctx context.Context, principal authz.Principal, id int32) (coresites.Site, error) {
	if !authz.Can(principal, authz.ActionSiteEdit, id) {
		return coresites.Site{}, ErrForbidden
	}
	site, ok := s.registry.Site(id)
	if !ok || site.OrgID != principal.OrgID {
		return coresites.Site{}, ErrNotFound
	}
	if len(site.AllowedHosts) == 0 {
		return site, nil
	}
	iconURL := s.discoverIcon(ctx, site.AllowedHosts[0])
	updated, err := store.SetSiteIcon(ctx, s.store, principal.OrgID, id, iconURL, time.Now().UTC())
	if errors.Is(err, pgx.ErrNoRows) {
		return coresites.Site{}, ErrNotFound
	}
	if err != nil {
		return coresites.Site{}, err
	}
	if err := s.registry.Invalidate(); err != nil {
		return coresites.Site{}, fmt.Errorf("refresh site registry: %w", err)
	}
	return coreSite(updated)
}

func (s *Sites) List(ctx context.Context, principal authz.Principal, cursor string, limit int) ([]coresites.Site, string, error) {
	if principal.OrgID == 0 || principal.Role == authz.RoleShare {
		return nil, "", ErrForbidden
	}
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	if limit <= 0 || limit > 100 {
		return nil, "", fmt.Errorf("%w: limit must be between 1 and 100", ErrInvalid)
	}
	rows, err := store.ListSites(ctx, s.store, principal.OrgID, principal.SiteIDs, after, limit+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > limit {
		next = encodeCursor(rows[limit-1].ID)
		rows = rows[:limit]
	}
	result := make([]coresites.Site, 0, len(rows))
	for _, row := range rows {
		site, err := coreSite(row)
		if err != nil {
			return nil, "", err
		}
		result = append(result, site)
	}
	return result, next, nil
}

func validateSite(name string, hosts []string, timezone string, retentionDays int, requireDomain bool, existing []string) (string, []string, *time.Location, db.RetentionClass, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil, nil, 0, fmt.Errorf("%w: name is required", ErrInvalid)
	}
	location, err := time.LoadLocation(timezone)
	if err != nil {
		return "", nil, nil, 0, fmt.Errorf("%w: unknown timezone", ErrInvalid)
	}
	retention, ok := retentionClass(retentionDays)
	if !ok {
		return "", nil, nil, 0, fmt.Errorf("%w: unsupported retention", ErrInvalid)
	}
	hosts, err = normalizeHosts(hosts, requireDomain, existing)
	if err != nil {
		return "", nil, nil, 0, err
	}
	return name, hosts, location, retention, nil
}

// normalizeHosts lowercases, validates and de-duplicates hosts. With requireDomain a
// host must contain a dot unless it is localhost or an IP literal, or already
// appears in existing (stored sites keep working).
func normalizeHosts(hosts []string, requireDomain bool, existing []string) ([]string, error) {
	if len(hosts) == 0 {
		return nil, fmt.Errorf("%w: at least one host is required", ErrInvalid)
	}
	normalized := make([]string, 0, len(hosts))
	seen := make(map[string]struct{}, len(hosts))
	for _, raw := range hosts {
		host := strings.ToLower(strings.TrimSpace(raw))
		name := host
		if strings.HasPrefix(name, "*.") {
			name = strings.TrimPrefix(name, "*.")
		}
		if !validHostname(name) || strings.ContainsAny(host, ":/?#@") {
			return nil, fmt.Errorf("%w: invalid host %q", ErrInvalid, raw)
		}
		if requireDomain && !looksLikeDomain(name) && !containsHost(existing, host) {
			return nil, fmt.Errorf("%w: host %q is not a domain: use something like example.com", ErrInvalid, strings.TrimSpace(raw))
		}
		if _, ok := seen[host]; ok {
			continue
		}
		seen[host] = struct{}{}
		normalized = append(normalized, host)
	}
	return normalized, nil
}

func containsHost(list []string, host string) bool {
	for _, h := range list {
		if strings.ToLower(strings.TrimSpace(h)) == host {
			return true
		}
	}
	return false
}

// looksLikeDomain reports whether a validated hostname has a dot, is localhost or an IP literal.
func looksLikeDomain(name string) bool {
	return strings.Contains(name, ".") || name == "localhost"
}

func validHostname(host string) bool {
	if host == "" || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !hostLabelPattern.MatchString(label) {
			return false
		}
	}
	return true
}

func retentionClass(days int) (db.RetentionClass, bool) {
	switch days {
	case 0:
		return db.RetForever, true
	case 7:
		return db.Ret7, true
	case 30:
		return db.Ret30, true
	case 90:
		return db.Ret90, true
	case 365:
		return db.Ret365, true
	default:
		return 0, false
	}
}

func coreSite(row store.Site) (coresites.Site, error) {
	return coreSiteWithZones(row, nil)
}

func coreSiteWithZones(row store.Site, zones map[string]*time.Location) (coresites.Site, error) {
	location := zones[row.Timezone]
	if location == nil {
		var err error
		location, err = time.LoadLocation(row.Timezone)
		if err != nil {
			return coresites.Site{}, fmt.Errorf("load timezone for site %d: %w", row.ID, err)
		}
		if zones != nil {
			zones[row.Timezone] = location
		}
	}
	retention, ok := retentionClass(int(row.RetentionClass))
	if !ok {
		return coresites.Site{}, fmt.Errorf("site %d has invalid retention class %d", row.ID, row.RetentionClass)
	}
	exclusions, err := coresites.CompileExclusions(row.ExcludeIPs, row.ExcludePaths, row.ExcludeCountries)
	if err != nil {
		// err has the entry, which can be an IP address, and this ends in the log.
		return coresites.Site{}, fmt.Errorf("site %d has an excluded IP address, path or country that cannot be read", row.ID)
	}
	tracker := ParseStoredTracker(row.ID, row.Tracker)
	return coresites.Site{
		ID: row.ID, OrgID: row.OrgID, PublicID: row.PublicID, Kind: row.Kind, Slug: row.Slug, TZ: location, Retention: retention,
		AllowedHosts: append([]string(nil), row.AllowedHosts...), Exclusions: exclusions,
		Tracker:               tracker,
		ProfilesEnabled:       row.ProfilesEnabled,
		HeatmapsEnabled:       row.HeatmapsEnabled,
		RespectPrivacySignals: row.RespectPrivacySignals,
		StrictOrigin:          row.StrictOrigin,
		BlockedReferrers:      append([]string(nil), row.BlockedReferrers...),
		IconURL:               row.IconURL,
		RevenueCurrency:       row.RevenueCurrency,
		RevenueCurrencyState:  coresites.RevenueCurrencyState(row.RevenueCurrencyState),
		Demo:                  row.IsDemo,
	}, nil
}

// ParseStoredTracker returns strict stored settings or defaults, logging a
// malformed value once per site without including the stored body.
func ParseStoredTracker(siteID int32, raw []byte) coresites.TrackerSettingsInput {
	tracker, err := coresites.ParseTrackerSettings(raw)
	if err != nil {
		if _, loaded := malformedTrackerLogged.LoadOrStore(siteID, struct{}{}); !loaded {
			slog.Warn("invalid stored tracker settings; using defaults", "site_id", siteID, "error", err)
		}
		tracker = coresites.TrackerSettingsInput{}
	}
	return tracker
}

func mergeTrackerSettings(current, patch coresites.TrackerSettingsInput) coresites.TrackerSettingsInput {
	if patch.Outbound != nil {
		current.Outbound = patch.Outbound
	}
	if patch.Downloads != nil {
		current.Downloads = patch.Downloads
	}
	if patch.Forms != nil {
		current.Forms = patch.Forms
	}
	if patch.Vitals != nil {
		current.Vitals = patch.Vitals
	}
	if patch.NotFound != nil {
		current.NotFound = patch.NotFound
	}
	if patch.Hash != nil {
		current.Hash = patch.Hash
	}
	if patch.Clicks != nil {
		current.Clicks = patch.Clicks
	}
	return current
}

func newPublicID() (string, error) {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("generate site public ID: %w", err)
	}
	return strings.ToLower(publicIDEncoding.EncodeToString(random[:])[:12]), nil
}

func encodeCursor(id int32) string {
	var value [4]byte
	binary.BigEndian.PutUint32(value[:], uint32(id))
	return base64.RawURLEncoding.EncodeToString(value[:])
}

func decodeCursor(cursor string) (int32, error) {
	if cursor == "" {
		return 0, nil
	}
	value, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || len(value) != 4 {
		return 0, fmt.Errorf("%w: invalid cursor", ErrInvalid)
	}
	id := binary.BigEndian.Uint32(value)
	if id > uint32(^uint32(0)>>1) {
		return 0, fmt.Errorf("%w: invalid cursor", ErrInvalid)
	}
	return int32(id), nil
}
