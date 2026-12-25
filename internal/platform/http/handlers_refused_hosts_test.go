package platformhttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"supermetry/internal/platform/authz"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/platform/store"
	"supermetry/internal/refusedhosts"
)

func TestRefusedHostsAreForPeopleWhoMayChangeTheProject(t *testing.T) {
	f := newAnnotationFixture(t)
	ctx := context.Background()
	var orgID int64
	if err := f.pool.QueryRow(ctx, `update sites set allowed_hosts='{mysite.example}' where id=$1 returning org_id`, f.siteID).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	data := &store.Store{Pool: f.pool}
	registry := sitesvc.NewRegistry(data, 0)
	t.Cleanup(registry.Close)
	authenticator := actorAuthenticator{}
	for _, role := range []authz.Role{authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer, authz.RoleKey} {
		authenticator[string(role)] = authz.Principal{UserID: f.userID, OrgID: orgID, Role: role}
	}
	authenticator["stranger"] = authz.Principal{UserID: f.userID, OrgID: orgID + 1000, Role: authz.RoleOwner}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	hosts := refusedhosts.New()
	hosts.Record(int32(f.siteID), "www.mysite.example", now.Add(-time.Hour))
	hosts.Record(int32(f.siteID), "mysite.example", now) // allowed since
	hosts.Record(int32(f.siteID), "old.example", now.Add(-25*time.Hour))
	f.handler = platformhttp.New(platformhttp.Deps{
		Authenticator: authenticator, Sites: registry, Store: data, RefusedHosts: hosts, Now: func() time.Time { return now },
	})
	path := fmt.Sprintf("/api/private/sites/%d/refused-hosts", f.siteID)
	for role, want := range map[string]int{
		"owner": http.StatusOK, "admin": http.StatusOK, "editor": http.StatusOK,
		"viewer": http.StatusForbidden, "key": http.StatusForbidden, "stranger": http.StatusNotFound,
	} {
		response := f.request(t, role, http.MethodGet, path, "")
		if response.Code != want {
			t.Errorf("%s: status = %d, want %d: %s", role, response.Code, want, response.Body)
			continue
		}
		if want != http.StatusOK {
			continue
		}
		var body struct {
			Hosts []refusedhosts.Host `json:"hosts"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Hosts) != 1 || body.Hosts[0].Name != "www.mysite.example" || !body.Hosts[0].LastSeen.Equal(now.Add(-time.Hour)) {
			t.Errorf("%s: hosts = %+v", role, body.Hosts)
		}
	}
}
