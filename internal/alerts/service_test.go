package alerts

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/platform/authz"
	platformcrypto "supermetry/internal/platform/crypto"
	platformmail "supermetry/internal/platform/mail"
	"supermetry/internal/platform/store"
	"supermetry/internal/testpg"
)

func TestServiceChannelCRUDEncryptsSecretsAndAudits(t *testing.T) {
	service, pool, principal, _, _ := newServiceTest(t)
	ctx := context.Background()
	created, err := service.CreateChannel(ctx, principal, ChannelInput{
		Kind: ChannelWebhook, Name: "Deploy hook", URL: "https://hooks.example.test/private", Secret: "signing-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == 0 || !created.Config.Configured || len(created.Config.Recipients) != 0 {
		t.Fatalf("CreateChannel() = %+v", created)
	}
	var raw string
	if err := pool.QueryRow(ctx, `select config::text from notification_channels where id=$1`, created.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "hooks.example.test") || strings.Contains(raw, "signing-secret") {
		t.Fatalf("stored config contains plaintext: %s", raw)
	}
	channels, err := service.DeliveryChannels(ctx, []int64{created.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(channels) != 1 || channels[0].URL != "https://hooks.example.test/private" || channels[0].Secret != "signing-secret" {
		t.Fatalf("DeliveryChannels() = %+v", channels)
	}
	updated, err := service.UpdateChannel(ctx, principal, created.ID, ChannelInput{Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.Config.Configured || len(updated.Config.Recipients) != 1 || updated.Config.Recipients[0] != "owner@example.test" {
		t.Fatalf("UpdateChannel() = %+v", updated)
	}
	listed, err := service.ListChannels(ctx, principal)
	if err != nil || len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("ListChannels() = %+v, %v", listed, err)
	}
	if err := service.DeleteChannel(ctx, principal, created.ID); err != nil {
		t.Fatal(err)
	}
	if listed, err = service.ListChannels(ctx, principal); err != nil || len(listed) != 0 {
		t.Fatalf("ListChannels() after delete = %+v, %v", listed, err)
	}
	var audits int
	if err := pool.QueryRow(ctx, `select count(*) from audit_log where target_type='notification_channel'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 3 {
		t.Fatalf("channel audit rows = %d, want 3", audits)
	}
}

func TestServiceTelegramChannelEncryptsTokenAndPreservesRedactedEdit(t *testing.T) {
	service, pool, principal, _, _ := newServiceTest(t)
	ctx := context.Background()
	token := "123456:fake-token-value-for-tests"
	created, err := service.CreateChannel(ctx, principal, ChannelInput{
		Kind: ChannelTelegram, Name: "Telegram ops", BotToken: token, ChatID: "-1001234567890",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created.Enabled || !created.Config.Configured || created.Config.ChatID != "-1001234567890" {
		t.Fatalf("created = %+v", created)
	}
	var raw string
	if err := pool.QueryRow(ctx, `select config::text from notification_channels where id=$1`, created.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, token) {
		t.Fatal("stored Telegram config contains plaintext token")
	}
	disabled := false
	updated, err := service.UpdateChannel(ctx, principal, created.ID, ChannelInput{
		Kind: ChannelTelegram, Name: "Telegram incidents", ChatID: "@supermetry_incidents", Enabled: &disabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Enabled || updated.Config.ChatID != "@supermetry_incidents" {
		t.Fatalf("updated = %+v", updated)
	}
	channels, err := service.DeliveryChannels(ctx, []int64{created.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(channels) != 1 || channels[0].BotToken != token || channels[0].ChatID != "@supermetry_incidents" || channels[0].Enabled {
		t.Fatalf("delivery channels = %+v", channels)
	}
	var auditPayload string
	if err := pool.QueryRow(ctx, `select metadata::text from audit_log where action='notification_channel.updated' and target_id=$1 order by id desc limit 1`, created.ID).Scan(&auditPayload); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(auditPayload, token) || strings.Contains(auditPayload, "supermetry_incidents") {
		t.Fatalf("audit payload leaked Telegram config: %s", auditPayload)
	}
}

func TestServiceTelegramChannelIsTenantScoped(t *testing.T) {
	service, pool, principal, _, _ := newServiceTest(t)
	ctx := context.Background()
	created, err := service.CreateChannel(ctx, principal, ChannelInput{
		Kind: ChannelTelegram, Name: "Telegram ops", BotToken: "123456:fake-token-value-for-tests", ChatID: "-1001234567890",
	})
	if err != nil {
		t.Fatal(err)
	}
	var otherOrgID int64
	if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values('Other','other') returning id`).Scan(&otherOrgID); err != nil {
		t.Fatal(err)
	}
	other := authz.Principal{UserID: principal.UserID + 1, OrgID: otherOrgID, Role: authz.RoleOwner}
	if listed, err := service.ListChannels(ctx, other); err != nil || len(listed) != 0 {
		t.Fatalf("other tenant list = %+v, %v", listed, err)
	}
	if _, err := service.UpdateChannel(ctx, other, created.ID, ChannelInput{Kind: ChannelTelegram, Name: "Stolen", ChatID: "@supermetry_alerts"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-tenant update error = %v, want ErrNoRows", err)
	}
	if err := service.TestChannel(ctx, other, created.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-tenant test error = %v, want ErrNoRows", err)
	}
}

func TestServiceAlertCRUDValidatesRelationsAndAudits(t *testing.T) {
	service, pool, principal, siteID, goalID := newServiceTest(t)
	ctx := context.Background()
	channel, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateAlert(ctx, principal, siteID, AlertInput{
		Kind: AlertGoalReached, Threshold: 3, GoalID: &goalID, ChannelIDs: []int64{channel.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created.Enabled || created.GoalID == nil || *created.GoalID != goalID {
		t.Fatalf("CreateAlert() = %+v", created)
	}
	if _, err := service.CreateAlert(ctx, principal, siteID, AlertInput{Kind: AlertTrafficSpike, Threshold: 2, ChannelIDs: []int64{999999}}); err == nil {
		t.Fatal("CreateAlert() accepted channel from outside site's organization")
	}
	disabled := false
	updated, err := service.UpdateAlert(ctx, principal, siteID, created.ID, AlertInput{Kind: AlertTrafficDrop, Threshold: 40, ChannelIDs: []int64{channel.ID}, Enabled: &disabled})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Enabled || updated.GoalID != nil || updated.Kind != AlertTrafficDrop {
		t.Fatalf("UpdateAlert() = %+v", updated)
	}
	listed, err := service.ListAlerts(ctx, principal, siteID)
	if err != nil || len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("ListAlerts() = %+v, %v", listed, err)
	}
	if err := service.DeleteAlert(ctx, principal, siteID, created.ID); err != nil {
		t.Fatal(err)
	}
	var audits int
	if err := pool.QueryRow(ctx, `select count(*) from audit_log where target_type='alert'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 3 {
		t.Fatalf("alert audit rows = %d, want 3", audits)
	}
}

func TestServiceAlertChannelsRequiredOnlyWhenEnabled(t *testing.T) {
	service, pool, principal, siteID, _ := newServiceTest(t)
	ctx := context.Background()
	disabled := false
	enabled := true

	created, err := service.CreateAlert(ctx, principal, siteID, AlertInput{
		Kind: AlertTrafficSpike, Threshold: 3, Enabled: &disabled,
	})
	if err != nil {
		t.Fatalf("CreateAlert() disabled without channels: %v", err)
	}
	if created.Enabled || len(created.ChannelIDs) != 0 {
		t.Fatalf("CreateAlert() = %+v, want disabled without channels", created)
	}
	var storedNil bool
	if err := pool.QueryRow(ctx, `select channel_ids is null from alerts where id=$1`, created.ID).Scan(&storedNil); err != nil {
		t.Fatal(err)
	}
	if storedNil {
		t.Fatal("disabled alert channel_ids stored as SQL NULL")
	}
	if _, err := service.UpdateAlert(ctx, principal, siteID, created.ID, AlertInput{
		Kind: AlertTrafficSpike, Threshold: 3, ChannelIDs: []int64{}, Enabled: &enabled,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("UpdateAlert() enabling without channels error = %v, want ErrInvalid", err)
	}
	if _, err := service.CreateAlert(ctx, principal, siteID, AlertInput{
		Kind: AlertTrafficSpike, Threshold: 3, ChannelIDs: []int64{},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("CreateAlert() enabled without channels error = %v, want ErrInvalid", err)
	}
}

func TestServiceEnabledAlertsExcludesDeletedProjectsAndOrganizations(t *testing.T) {
	service, pool, principal, siteID, _ := newServiceTest(t)
	ctx := context.Background()
	channel, err := service.CreateChannel(ctx, principal, ChannelInput{
		Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	alert, err := service.CreateAlert(ctx, principal, siteID, AlertInput{
		Kind: AlertTrafficSpike, Threshold: 5, ChannelIDs: []int64{channel.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if alerts, err := service.EnabledAlerts(ctx); err != nil || len(alerts) != 1 || alerts[0].ID != alert.ID {
		t.Fatalf("EnabledAlerts() before organization deletion = %+v, %v", alerts, err)
	}
	for _, step := range []struct {
		set  string
		want int
	}{
		{`update sites set deleted_at=now()`, 0},
		{`update sites set deleted_at=null`, 1},
		{`update orgs set deleted_at=now()`, 0},
	} {
		if _, err := pool.Exec(ctx, step.set); err != nil {
			t.Fatal(err)
		}
		if alerts, err := service.EnabledAlerts(ctx); err != nil || len(alerts) != step.want {
			t.Fatalf("%s: EnabledAlerts() = %+v, %v, want %d", step.set, alerts, err, step.want)
		}
	}
}

func TestServiceTestChannelUsesDecryptedConfigurationAndAudits(t *testing.T) {
	deliverer := &fakeDeliverer{}
	service, pool, principal, _, _ := newServiceTestWithDeliverer(t, deliverer)
	created, err := service.CreateChannel(context.Background(), principal, ChannelInput{
		Kind: ChannelWebhook, Name: "Hook", URL: "https://hooks.example.test/secret", Secret: "key",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.TestChannel(context.Background(), principal, created.ID); err != nil {
		t.Fatal(err)
	}
	if deliverer.calls != 1 {
		t.Fatalf("delivery calls = %d, want 1", deliverer.calls)
	}
	var audits int
	if err := pool.QueryRow(context.Background(), `select count(*) from audit_log where action='notification_channel.tested' and target_id=$1`, created.ID).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("channel test audit rows = %d, want 1", audits)
	}
}

func TestServiceTestChannelRateLimitsPerActorAndChannel(t *testing.T) {
	service, _, principal, _, _ := newServiceTestWithDeliverer(t, &fakeDeliverer{})
	created, err := service.CreateChannel(context.Background(), principal, ChannelInput{
		Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 3; attempt++ {
		if err := service.TestChannel(context.Background(), principal, created.ID); err != nil {
			t.Fatalf("attempt %d: %v", attempt+1, err)
		}
	}
	if err := service.TestChannel(context.Background(), principal, created.ID); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("fourth attempt error=%v, want ErrRateLimited", err)
	}
}

func TestServiceAlertMutationsAreScopedToPathSite(t *testing.T) {
	service, pool, principal, siteID, _ := newServiceTest(t)
	ctx := context.Background()
	var otherSite int32
	if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class) values ($1,'siteotherabc','Other','UTC',30) returning id`, principal.OrgID).Scan(&otherSite); err != nil {
		t.Fatal(err)
	}
	channel, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateAlert(ctx, principal, siteID, AlertInput{Kind: AlertTrafficSpike, Threshold: 5, ChannelIDs: []int64{channel.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.UpdateAlert(ctx, principal, otherSite, created.ID, AlertInput{Kind: AlertTrafficSpike, Threshold: 9, ChannelIDs: []int64{channel.ID}}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("UpdateAlert() via other site error = %v, want ErrNoRows", err)
	}
	if err := service.DeleteAlert(ctx, principal, otherSite, created.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("DeleteAlert() via other site error = %v, want ErrNoRows", err)
	}
	if err := service.DeleteAlert(ctx, principal, siteID, created.ID); err != nil {
		t.Fatal(err)
	}
}

func TestServicePersistsDeliveryStateUntilAlertIsMarkedFired(t *testing.T) {
	service, _, principal, siteID, _ := newServiceTest(t)
	ctx := context.Background()
	channel, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	alert, err := service.CreateAlert(ctx, principal, siteID, AlertInput{Kind: AlertTrafficSpike, Threshold: 5, ChannelIDs: []int64{channel.ID}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	state := DeliveryState{
		Notification:        Notification{AlertID: alert.ID, SiteID: siteID, Kind: AlertTrafficSpike, Value: 7, Threshold: 5, From: now.Add(-time.Hour), To: now, FiredAt: now},
		ChannelIDs:          []int64{channel.ID},
		DeliveredChannelIDs: []int64{channel.ID},
	}
	if err := service.SaveDeliveryState(ctx, alert.ID, state); err != nil {
		t.Fatal(err)
	}

	alerts, err := service.EnabledAlerts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].DeliveryState == nil {
		t.Fatalf("enabled alerts = %+v, want persisted delivery state", alerts)
	}
	got := alerts[0].DeliveryState
	if got.Notification != state.Notification || len(got.ChannelIDs) != 1 || got.ChannelIDs[0] != channel.ID || len(got.DeliveredChannelIDs) != 1 || got.DeliveredChannelIDs[0] != channel.ID {
		t.Fatalf("delivery state = %+v, want %+v", got, state)
	}

	if err := service.MarkFired(ctx, alert.ID, now); err != nil {
		t.Fatal(err)
	}
	alerts, err = service.EnabledAlerts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].LastFiredAt == nil || !alerts[0].LastFiredAt.Equal(now) || alerts[0].DeliveryState != nil {
		t.Fatalf("alert after MarkFired = %+v", alerts)
	}
}

func TestServiceUpdatingAlertClearsPendingDeliveryState(t *testing.T) {
	service, _, principal, siteID, _ := newServiceTest(t)
	ctx := context.Background()
	channel, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	alert, err := service.CreateAlert(ctx, principal, siteID, AlertInput{Kind: AlertTrafficSpike, Threshold: 5, ChannelIDs: []int64{channel.ID}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	state := DeliveryState{
		Notification: Notification{AlertID: alert.ID, SiteID: siteID, Kind: AlertTrafficSpike, Value: 7, Threshold: 5, From: now.Add(-time.Hour), To: now, FiredAt: now},
		ChannelIDs:   []int64{channel.ID},
	}
	if err := service.SaveDeliveryState(ctx, alert.ID, state); err != nil {
		t.Fatal(err)
	}
	if _, err := service.UpdateAlert(ctx, principal, siteID, alert.ID, AlertInput{Kind: AlertTrafficSpike, Threshold: 8, ChannelIDs: []int64{channel.ID}}); err != nil {
		t.Fatal(err)
	}

	alerts, err := service.EnabledAlerts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].DeliveryState != nil {
		t.Fatalf("alert after update = %+v, want pending delivery state cleared", alerts)
	}
}

func TestServiceDeleteChannelRejectsChannelInUse(t *testing.T) {
	service, _, principal, siteID, _ := newServiceTest(t)
	ctx := context.Background()
	channel, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateAlert(ctx, principal, siteID, AlertInput{Kind: AlertTrafficSpike, Threshold: 5, ChannelIDs: []int64{channel.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.DeleteChannel(ctx, principal, channel.ID); !errors.Is(err, ErrChannelInUse) {
		t.Fatalf("DeleteChannel() error = %v, want ErrChannelInUse", err)
	}
	if err := service.DeleteAlert(ctx, principal, siteID, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.DeleteChannel(ctx, principal, channel.ID); err != nil {
		t.Fatalf("DeleteChannel() after alert removal = %v", err)
	}
}

// A channel that is deleted while an alert that names it is being saved must not
// leave the alert with a channel that does not exist.
func TestServiceDeleteChannelWaitsForAlertBeingSaved(t *testing.T) {
	service, pool, principal, siteID, _ := newServiceTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	channel, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	input := AlertInput{Kind: AlertTrafficSpike, Threshold: 5, ChannelIDs: []int64{channel.ID}}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := validateAlertRelations(ctx, tx, principal.OrgID, siteID, input); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- service.DeleteChannel(ctx, principal, channel.ID) }()
	for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-deleted:
			t.Fatalf("DeleteChannel() = %v before the alert was saved, want it to wait", err)
		default:
		}
		if err := tx.QueryRow(ctx, `select exists(select 1 from pg_locks where not granted and pg_backend_pid()=any(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `insert into alerts(site_id,kind,threshold,channel_ids,enabled) values ($1,$2,$3,$4,true)`, siteID, input.Kind, input.Threshold, input.ChannelIDs); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; !errors.Is(err, ErrChannelInUse) {
		t.Fatalf("DeleteChannel() = %v after the alert was saved, want ErrChannelInUse", err)
	}
}

func TestServiceDeleteChannelRejectsOtherUses(t *testing.T) {
	service, pool, principal, siteID, _ := newServiceTest(t)
	ctx := context.Background()
	for name, tt := range map[string]struct {
		use, release string
		want         error
	}{
		"star alerts": {
			`with r as (insert into github_star_repos(org_id,public_id,repo,webhook_secret_enc) select org_id,'repoabcdefgh','example/repo','x' from sites where id=$2::int returning id)
			 insert into github_star_alert_channels(repo_id,channel_id) select r.id,$1::bigint from r`,
			`delete from github_star_alert_channels`, ErrChannelInUseByStars,
		},
		"issue webhooks": {
			`insert into app_issue_webhooks(site_id,channel_ids,kinds) values ($2,array[$1::bigint],'{created}')
			 on conflict (site_id) do update set channel_ids=excluded.channel_ids`,
			`update app_issue_webhooks set channel_ids='{}'`, ErrChannelInUseByIssues,
		},
		"issue webhooks of a deleted project": {
			`with s as (update sites set deleted_at=now() where id=$2 returning id)
			 insert into app_issue_webhooks(site_id,channel_ids,kinds) select id,array[$1::bigint],'{created}' from s
			 on conflict (site_id) do update set channel_ids=excluded.channel_ids`,
			`update sites set deleted_at=null`, nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			channel, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: name, Recipients: []string{"owner@example.test"}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, tt.use, channel.ID, siteID); err != nil {
				t.Fatal(err)
			}
			if err := service.DeleteChannel(ctx, principal, channel.ID); !errors.Is(err, tt.want) {
				t.Errorf("DeleteChannel() error = %v, want %v", err, tt.want)
			}
			if _, err := pool.Exec(ctx, tt.release); err != nil {
				t.Fatal(err)
			}
			if tt.want == nil {
				return
			}
			if err := service.DeleteChannel(ctx, principal, channel.ID); err != nil {
				t.Errorf("DeleteChannel() when nothing uses it = %v", err)
			}
		})
	}
}

func TestServiceRetryDeliveryTransitionsFailedToSucceeded(t *testing.T) {
	deliverer := &fakeDeliverer{}
	service, pool, principal, siteID, _ := newServiceTestWithDeliverer(t, deliverer)
	ctx := context.Background()
	created, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	channels, err := service.DeliveryChannels(ctx, []int64{created.ID})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	notification := Notification{AlertID: 44, SiteID: siteID, Kind: AlertTrafficDrop, Value: 4, Threshold: 20, FiredAt: now}
	if err := service.RecordDelivery(ctx, 44, channels[0], notification, 3, DeliveryFailed, DeliveryFailure{Text: "provider failed"}, now); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `select id from alert_delivery_log where alert_id=44`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	// An error of the database is not one of the request.
	if _, err := pool.Exec(ctx, `alter table alert_delivery_log add constraint no_retry check (status<>'pending') not valid`); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RetryDelivery(ctx, principal, siteID, id); err == nil || errors.Is(err, ErrInvalid) {
		t.Fatalf("retry with a failing database: %v, want an error that is not ErrInvalid", err)
	}
	if _, err := pool.Exec(ctx, `alter table alert_delivery_log drop constraint no_retry`); err != nil {
		t.Fatal(err)
	}
	got, err := service.RetryDelivery(ctx, principal, siteID, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != DeliverySucceeded || got.Attempts != 4 || deliverer.calls != 1 {
		t.Fatalf("retry = %+v, calls=%d", got, deliverer.calls)
	}
	if _, err := service.RetryDelivery(ctx, principal, siteID, id); !errors.Is(err, ErrInvalid) {
		t.Fatalf("second retry error=%v, want ErrInvalid", err)
	}
}

func TestServicePurgeHistoryUsesOrganizationRetention(t *testing.T) {
	service, pool, principal, siteID, _ := newServiceTest(t)
	ctx := context.Background()
	created, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	channels, err := service.DeliveryChannels(ctx, []int64{created.ID})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	for index, age := range []time.Duration{8 * 24 * time.Hour, 6 * 24 * time.Hour} {
		fired := now.Add(-age)
		notification := Notification{AlertID: int64(50 + index), SiteID: siteID, Kind: AlertTrafficSpike, FiredAt: fired}
		if err := service.RecordDelivery(ctx, notification.AlertID, channels[0], notification, 1, DeliverySucceeded, DeliveryFailure{}, fired); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `update alert_delivery_log set created_at=$2 where alert_id=$1`, notification.AlertID, fired); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := service.SaveSettings(ctx, principal, 7); err != nil {
		t.Fatal(err)
	}
	count, err := service.PurgeHistory(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("purged=%d, want 1", count)
	}
}

func TestServiceTemplateOverrideAndReset(t *testing.T) {
	service, _, principal, _, _ := newServiceTest(t)
	ctx := context.Background()
	input := TemplateInput{Subject: "Alert {{.alert_kind}}", Body: "Site {{.site_id}} reached {{.value}}"}
	if _, err := service.SaveTemplate(ctx, principal, ChannelEmail, input); err != nil {
		t.Fatal(err)
	}
	items, settings, err := service.ListTemplates(ctx, principal)
	if err != nil {
		t.Fatal(err)
	}
	if settings.HistoryRetentionDays != 30 || len(items) != 6 || items[0].IsDefault || items[0].Body != input.Body {
		t.Fatalf("templates=%+v settings=%+v", items, settings)
	}
	reset, err := service.ResetTemplate(ctx, principal, ChannelEmail)
	if err != nil {
		t.Fatal(err)
	}
	if !reset.IsDefault || reset.Body == input.Body {
		t.Fatalf("reset=%+v", reset)
	}
}

func newServiceTest(t *testing.T) (*Service, *pgxpool.Pool, authz.Principal, int32, int64) {
	return newServiceTestWithDeliverer(t, &fakeDeliverer{})
}

func newServiceTestWithDeliverer(t *testing.T, deliverer Deliverer) (*Service, *pgxpool.Pool, authz.Principal, int32, int64) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var userID, orgID int64
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash) values ('owner@example.test','Owner','hash') returning id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values ('Example','example') returning id`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into memberships(org_id,user_id,role) values ($1,$2,'owner')`, orgID, userID); err != nil {
		t.Fatal(err)
	}
	var siteID int32
	if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class) values ($1,'siteabcdefgh','Site','UTC',30) returning id`, orgID).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	var goalID int64
	if err := pool.QueryRow(ctx, `insert into goals(site_id,kind,match,value,name) values ($1,'event','exact','signup','Signup') returning id`, siteID).Scan(&goalID); err != nil {
		t.Fatal(err)
	}
	box, err := platformcrypto.NewSecretBox([]byte("01234567890123456789012345678901"), "supermetry/alerts/v1")
	if err != nil {
		t.Fatal(err)
	}
	service := New(&store.Store{Pool: pool}, box, deliverer)
	return service, pool, authz.Principal{UserID: userID, OrgID: orgID, Role: authz.RoleOwner}, siteID, goalID
}

// leavingDeliverer fails like a stuck mail server while the person who asked
// leaves the page.
type leavingDeliverer struct {
	leave context.CancelFunc
	limit time.Duration
}

func (d *leavingDeliverer) Deliver(ctx context.Context, _ DeliveryChannel, _ Notification) error {
	end, ok := ctx.Deadline()
	if !ok {
		return errors.New("no limit")
	}
	d.limit = time.Until(end)
	if d.leave != nil {
		d.leave()
	}
	return context.DeadlineExceeded
}

func TestRetryOnAStuckMailServerCanBeRepeated(t *testing.T) {
	deliverer := &leavingDeliverer{}
	service, pool, principal, siteID, _ := newServiceTestWithDeliverer(t, deliverer)
	ctx := context.Background()
	created, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Owners", Recipients: []string{"owner@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.TestChannel(ctx, principal, created.ID); !errors.Is(err, ErrTestDelivery) {
		t.Fatalf("test = %v", err)
	}
	if deliverer.limit <= 0 || deliverer.limit > platformmail.RequestTimeout {
		t.Fatalf("limit of the test = %s", deliverer.limit)
	}
	channels, err := service.DeliveryChannels(ctx, []int64{created.ID})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	notification := Notification{AlertID: 44, SiteID: siteID, Kind: AlertTrafficDrop, Value: 4, Threshold: 20, FiredAt: now}
	if err := service.RecordDelivery(ctx, 44, channels[0], notification, 3, DeliveryFailed, DeliveryFailure{Text: "provider failed"}, now); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `select id from alert_delivery_log where alert_id=44`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for attempt := 4; attempt <= 5; attempt++ {
		request, leave := context.WithCancel(ctx)
		deliverer.leave, deliverer.limit = leave, 0
		got, err := service.RetryDelivery(request, principal, siteID, id)
		leave()
		if err != nil || got.Status != DeliveryFailed || got.Attempts != attempt {
			t.Fatalf("retry = %+v, %v", got, err)
		}
		if deliverer.limit <= 0 || deliverer.limit > platformmail.RequestTimeout {
			t.Fatalf("limit of the retry = %s", deliverer.limit)
		}
		var status DeliveryStatus
		if err := pool.QueryRow(ctx, `select status from alert_delivery_log where id=$1`, id).Scan(&status); err != nil || status != DeliveryFailed {
			t.Fatalf("saved status = %q, %v", status, err)
		}
	}
}
