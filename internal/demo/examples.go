package demo

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/alerts"
	"supermetry/internal/links"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/store"
	"supermetry/internal/sites"
	"supermetry/internal/synth"
)

func (s *Service) createExamples(ctx context.Context, site sites.Site, ownerID int64) error {
	var hasAlerts bool
	if err := pgx.BeginFunc(ctx, s.deps.Pool, func(tx pgx.Tx) error {
		// People can save their own examples while the background seed is running.
		var hasGoals, hasFunnels, hasCohorts, hasLinks, hasAnnotations, hasSegments bool
		if err := tx.QueryRow(ctx, `select
			exists(select 1 from goals where site_id=$1),
			exists(select 1 from funnels where site_id=$1),
			exists(select 1 from cohorts where site_id=$1),
			exists(select 1 from links where site_id=$1),
			exists(select 1 from annotations where site_id=$1),
			exists(select 1 from segments where site_id=$1),
			exists(select 1 from alerts where site_id=$1)`, site.ID).Scan(
			&hasGoals, &hasFunnels, &hasCohorts, &hasLinks, &hasAnnotations, &hasSegments, &hasAlerts); err != nil {
			return fmt.Errorf("check demo examples: %w", err)
		}
		if !hasGoals {
			goals := []store.GoalRow{
				{Kind: "event", Match: "exact", Value: "Signup", Name: "Signup"},
				{Kind: "event", Match: "exact", Value: "Purchase", Name: "Purchase", Currency: "USD"},
				{Kind: "page", Match: "exact", Value: "/pricing", Name: "Visit pricing"},
				{Kind: "scroll", Match: "wildcard", Value: "/blog/*", Name: "Blog scroll 75%", ScrollThreshold: int16Pointer(75)},
			}
			for _, goal := range goals {
				if _, err := store.InsertGoal(ctx, tx, site.ID, goal); err != nil {
					return fmt.Errorf("insert demo goal %q: %w", goal.Name, err)
				}
			}
		}
		if !hasFunnels {
			steps := json.RawMessage(`[{"type":"page","match":"exact","value":"/"},{"type":"page","match":"exact","value":"/pricing"},{"type":"event","match":"exact","value":"Signup"},{"type":"event","match":"exact","value":"Purchase"}]`)
			if _, err := store.InsertFunnel(ctx, tx, site.ID, "Signup flow", steps); err != nil {
				return fmt.Errorf("insert demo funnel: %w", err)
			}
		}
		if !hasCohorts {
			cohorts := []struct {
				name       string
				definition json.RawMessage
			}{
				{"Viewed pricing without purchasing", json.RawMessage(`{"match":"all","window_days":30,"conditions":[
				{"type":"page","path":"/pricing","operator":"is","min_count":1},
				{"type":"event","name":"Purchase","min_count":1,"negate":true}]}`)},
				{"Returning blog readers", json.RawMessage(`{"match":"all","window_days":30,"conditions":[
				{"type":"page","path":"/blog/","operator":"starts_with","min_count":1},
				{"type":"activity","metric":"sessions","min_count":2}]}`)},
			}
			for _, cohort := range cohorts {
				if _, err := tx.Exec(ctx, `insert into cohorts(site_id,name,definition,created_by)
				values ($1,$2,$3,nullif($4::bigint,0))`, site.ID, cohort.name, cohort.definition, ownerID); err != nil {
					return fmt.Errorf("insert demo cohort %q: %w", cohort.name, err)
				}
			}
		}
		if !hasLinks {
			if err := createDemoLinks(ctx, tx, site.ID, ownerID, s.deps.Now().In(site.TZ)); err != nil {
				return err
			}
		}
		if ownerID != 0 && !hasAnnotations {
			campaignDay := s.deps.Now().In(site.TZ).AddDate(0, 0, -synth.DemoCampaignDaysAgo)
			dipDay := s.deps.Now().In(site.TZ).AddDate(0, 0, -synth.DemoDipDaysAgo)
			if _, err := store.InsertAnnotation(ctx, tx, site.ID, campaignDay, "Autumn launch campaign", ownerID); err != nil {
				return fmt.Errorf("insert demo campaign annotation: %w", err)
			}
			if _, err := store.InsertAnnotation(ctx, tx, site.ID, dipDay, "CDN outage", ownerID); err != nil {
				return fmt.Errorf("insert demo outage annotation: %w", err)
			}
		}
		if ownerID != 0 && !hasSegments {
			segments := []struct {
				name    string
				filters json.RawMessage
			}{
				{name: "Mobile visitors", filters: json.RawMessage(`[{"dimension":"device","operator":"is","values":["mobile"]}]`)},
				{name: "Paid search", filters: json.RawMessage(`[{"dimension":"channel","operator":"is","values":["Paid Search"]}]`)},
			}
			for _, segment := range segments {
				if _, err := store.InsertSegment(ctx, tx, site.ID, segment.name, segment.filters, ownerID); err != nil {
					return fmt.Errorf("insert demo segment %q: %w", segment.name, err)
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if s.deps.Definitions != nil {
		if err := s.deps.Definitions.Invalidate(); err != nil {
			return fmt.Errorf("invalidate demo definitions: %w", err)
		}
	}
	if hasAlerts {
		return nil
	}
	disabled := false
	_, err := s.deps.Alerts.CreateAlert(ctx, authz.Principal{
		UserID: ownerID, OrgID: site.OrgID, Role: authz.RoleOwner,
	}, site.ID, alerts.AlertInput{
		Kind: alerts.AlertTrafficSpike, Threshold: 2, ChannelIDs: []int64{}, Enabled: &disabled,
	})
	if err != nil {
		return fmt.Errorf("insert demo alert: %w", err)
	}
	return nil
}

func int16Pointer(value int16) *int16 { return &value }

func createDemoLinks(ctx context.Context, tx pgx.Tx, siteID int32, ownerID int64, today time.Time) error {
	for _, example := range []struct {
		name, campaign, destination string
		clicks                      []int32
	}{
		{"API guide", "docs-week", "https://github.com/velixio/supermetry/blob/main/docs/api.md",
			[]int32{26, 17, 9, 8, 4, 3, 5, 18, 12, 8, 6, 5, 2, 3, 14, 9, 7, 3, 4, 2, 1}},
		{"Product updates", "product-updates", "https://supermetry.com/",
			[]int32{8, 5, 4, 3, 6, 3, 2, 5, 3, 4, 2, 3, 1, 2, 32, 21, 13, 9, 8, 4, 2}},
	} {
		link := links.Link{
			SiteID: siteID, Slug: links.RandomSlug(), Name: example.name, Destination: example.destination, Enabled: true,
			UTM: links.UTM{Source: "newsletter", Medium: "email", Campaign: example.campaign},
		}
		if ownerID != 0 {
			link.CreatedBy = &ownerID
		}
		created, err := links.Create(ctx, tx, link)
		if err != nil {
			return fmt.Errorf("insert demo link %q: %w", link.Name, err)
		}
		start := today.AddDate(0, 0, 1-len(example.clicks))
		if _, err := tx.Exec(ctx, `
			with daily as (
				insert into link_clicks_daily(link_id,day,country,device,clicks)
				select $1, $2::date + (n::int - 1), 'US', case when n % 3 = 0 then 'mobile' else 'desktop' end, clicks
				from unnest($3::int[]) with ordinality as counts(clicks,n)
				returning clicks
			)
			update links set clicks=(select sum(clicks) from daily), created_at=$4 where id=$1`,
			created.ID, start, example.clicks, start); err != nil {
			return fmt.Errorf("insert demo clicks for %q: %w", link.Name, err)
		}
	}
	return nil
}
