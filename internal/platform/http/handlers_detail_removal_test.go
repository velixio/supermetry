package platformhttp_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"supermetry/internal/api"
	"supermetry/internal/platform/admin"
	"supermetry/internal/platform/authz"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/platform/store"
)

type removalState struct{ asked []int32 }

func (s *removalState) DetailRemovalStatus(_ context.Context, siteID int32) (api.DetailRemovalStatus, error) {
	s.asked = append(s.asked, siteID)
	by := "command line (jane)"
	pending := true
	return api.DetailRemovalStatus{RecordingDeletionsPending: &pending, Reasons: []string{"older_server"}, Server: &api.DetailRemovalServer{PausedBy: &by, OlderConnections: []string{"reporting-tool"}}}, nil
}

func TestDetailRemovalNamesConnectionsOnlyToInstanceAdmins(t *testing.T) {
	f := newAnnotationFixture(t)
	var orgID, adminID int64
	if err := f.pool.QueryRow(t.Context(), `select org_id from sites where id=$1`, f.siteID).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(t.Context(), `insert into users(email,name,password_hash,is_admin) values ('admin@example.test','Admin','hash',true) returning id`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	data := &store.Store{Pool: f.pool}
	registry := sitesvc.NewRegistry(data, 0)
	t.Cleanup(registry.Close)
	state := &removalState{}
	f.handler = platformhttp.New(platformhttp.Deps{
		Authenticator: actorAuthenticator{
			"owner":           {UserID: f.userID, OrgID: orgID, Role: authz.RoleOwner},
			"admin":           {UserID: f.userID, OrgID: orgID, Role: authz.RoleAdmin},
			"editor":          {UserID: f.userID, OrgID: orgID, Role: authz.RoleEditor},
			"viewer":          {UserID: f.userID, OrgID: orgID, Role: authz.RoleViewer},
			"viewer of none":  {UserID: f.userID, OrgID: orgID, Role: authz.RoleViewer, SiteIDs: []int32{f.siteID + 1000}},
			"key":             {KeyID: 11, OrgID: orgID, Role: authz.RoleKey, Scopes: []string{"stats:read"}},
			"stranger":        {UserID: f.userID, OrgID: orgID + 1000, Role: authz.RoleOwner},
			"instance admin":  {UserID: adminID, OrgID: orgID, Role: authz.RoleViewer},
			"opened by admin": {UserID: adminID, OrgID: orgID, Role: authz.RoleOwner, ImpersonatedBy: adminID},
		},
		Sites: registry, Store: data, Admin: admin.New(data), DetailRemoval: state,
	})
	path := fmt.Sprintf("/api/private/sites/%d/detail-removal", f.siteID)
	for who, want := range map[string]int{
		"owner": 200, "admin": 200, "editor": 200, "viewer": 200, "instance admin": 200, "opened by admin": 200,
		"viewer of none": 404, "key": 403, "stranger": 404, "nobody": 401,
	} {
		state.asked = nil
		response := f.request(t, who, http.MethodGet, path, "")
		body := response.Body.String()
		if response.Code != want {
			t.Errorf("%s: status = %d, want %d: %s", who, response.Code, want, body)
		}
		if want != http.StatusOK {
			if len(state.asked) != 0 {
				t.Errorf("%s: the state was read", who)
			}
			continue
		}
		if !strings.Contains(body, "older_server") {
			t.Errorf("%s: %s", who, body)
		}
		if pending := strings.Contains(body, `"recording_deletions_pending":true`); pending != (who == "owner") {
			t.Errorf("%s: recording deletion visibility: %s", who, body)
		}
		if named := strings.Contains(body, "reporting-tool") || strings.Contains(body, "jane") || strings.Contains(body, `"server"`); named != (who == "instance admin") {
			t.Errorf("%s: %s", who, body)
		}
	}
}
