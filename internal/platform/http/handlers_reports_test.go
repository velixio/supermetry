package platformhttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"supermetry/internal/platform/authz"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/reports"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/platform/store"
)

func TestReportListNamesRecipientsAndMail(t *testing.T) {
	f := newAnnotationFixture(t)
	ctx := context.Background()
	var orgID, otherID int64
	if err := f.pool.QueryRow(ctx, `select org_id from sites where id=$1`, f.siteID).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `insert into users(email,name,password_hash) values ('other@example.test','Other','hash') returning id`).Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into report_subscriptions(site_id,user_id,cadence) values ($1,$2,'weekly'),($1,$3,'monthly')`, f.siteID, f.userID, otherID); err != nil {
		t.Fatal(err)
	}
	data := &store.Store{Pool: f.pool}
	registry := sitesvc.NewRegistry(data, 0)
	t.Cleanup(registry.Close)
	authenticator := actorAuthenticator{}
	for _, role := range []authz.Role{authz.RoleOwner, authz.RoleEditor, authz.RoleViewer} {
		authenticator[string(role)] = authz.Principal{UserID: f.userID, OrgID: orgID, Role: role}
	}

	for _, test := range []struct {
		role string
		mail mail.Sender
		want []string
	}{
		{"owner", &mail.Fake{}, []string{"annotations@example.test", "other@example.test"}},
		{"editor", nil, []string{"annotations@example.test", ""}},
		{"viewer", nil, []string{"annotations@example.test"}},
	} {
		f.handler = platformhttp.New(platformhttp.Deps{
			Authenticator: authenticator, Sites: registry, Store: data,
			Reports: reports.New(data, nil, registry, test.mail),
		})
		listed := f.request(t, test.role, http.MethodGet, fmt.Sprintf("/api/private/sites/%d/reports", f.siteID), "")
		var body struct {
			Data []struct {
				Email string `json:"email"`
			} `json:"data"`
			MailEnabled *bool `json:"mail_enabled"`
		}
		if err := json.Unmarshal(listed.Body.Bytes(), &body); err != nil || listed.Code != http.StatusOK {
			t.Fatalf("%s: status=%d err=%v body=%s", test.role, listed.Code, err, listed.Body)
		}
		got := make([]string, 0, len(body.Data))
		for _, item := range body.Data {
			got = append(got, item.Email)
		}
		if fmt.Sprintf("%q", got) != fmt.Sprintf("%q", test.want) {
			t.Errorf("%s: recipients = %q, want %q", test.role, got, test.want)
		}
		if body.MailEnabled == nil || *body.MailEnabled != (test.mail != nil) {
			t.Errorf("%s: mail_enabled = %v", test.role, body.MailEnabled)
		}
	}
}
