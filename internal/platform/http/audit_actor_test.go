package platformhttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
)

type listedActor struct {
	Kind, Name, Email, Prefix string
}

func TestAuditLogSaysWhoCausedAnEntry(t *testing.T) {
	e := newStarsEnv(t, false)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`update users set name=initcap(split_part(email,'@',1)) where not is_system`)
	exec(`insert into memberships(org_id,user_id,role) select $1,id,split_part(email,'@',1) from users where name in ('Owner','Admin','Editor','Viewer')`, e.org)
	exec(`insert into memberships(org_id,user_id,role) select $1,id,'owner' from users where name='Owner2'`, e.otherOrg)
	exec(`insert into users(email,name,password_hash,deleted_at) values ('deleted-77@deleted.invalid','Deleted user','x',now())`)
	exec(`insert into api_keys(org_id,name,prefix,hash,scopes,created_by) select $1,'Reporting','abcd1234',decode(repeat('ab',32),'hex'),'{}',id from users where name='Owner'`, e.org)
	// Newest last; each entry is a minute after the one before.
	for i, actor := range []string{
		`null, null`, // of a key that was deleted since, or of the server
		`null, null`, // a failed sign-in before the deletion of the key
		`null, null`, // a locked second factor before it
		`(select id from users where name='Owner'), null`,
		`(select id from users where name='Viewer'), null`,
		`(select id from users where name='Owner2'), null`,
		`(select id from users where name='Root'), null`,
		`(select id from users where name='Deleted user'), null`,
		`(select id from users where is_system), null`,
		`null, (select id from api_keys)`,
		`null, null`, // the deletion of the key
		`null, null`,
		`null, null`, // a failed sign-in after it
		`null, null`, // a locked second factor after it
	} {
		action := "test.entry"
		switch i {
		case 1, 12:
			action = "auth.login_failed"
		case 2, 13:
			action = "auth.totp_locked"
		case 10:
			action = "api_key.erased"
		}
		exec(`insert into audit_log(org_id,actor_user_id,actor_key_id,action,target_type,target_id,created_at) values ($1,`+actor+`,$2,'site',$3::int,now()-interval '1 hour'+$3::int*interval '1 minute')`, e.org, action, i)
	}

	list := func(actor, query string) (int, []listedActor, string) {
		t.Helper()
		response := starsRequest(e.handler, http.MethodGet, fmt.Sprintf("/api/private/orgs/%d/audit%s", e.org, query), actor, "")
		var body struct {
			Data []struct {
				Actor listedActor `json:"actor"`
			} `json:"data"`
			Next string `json:"next_cursor"`
		}
		if response.Code == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
		}
		var actors []listedActor
		for _, entry := range body.Data {
			actors = append(actors, entry.Actor)
		}
		return response.Code, actors, body.Next
	}
	want := []listedActor{
		{Kind: "unknown"},
		{Kind: "unknown"},
		{Kind: "system"},
		{Kind: "system"},
		{Kind: "api_key", Name: "Reporting", Prefix: "abcd1234"},
		{Kind: "admin_api_key"},
		{Kind: "deleted_user"},
		{Kind: "not_member"},
		{Kind: "not_member"},
		{Kind: "user", Name: "Viewer", Email: "viewer@example.test"},
		{Kind: "user", Name: "Owner", Email: "owner@example.test"},
		{Kind: "unknown"},
		{Kind: "unknown"},
		{Kind: "system_or_deleted_api_key"},
	}
	if code, got, _ := list("owner", ""); code != http.StatusOK || !slices.Equal(got, want) {
		t.Fatalf("status %d, actors:\n%+v\nwant:\n%+v", code, got, want)
	}
	// Also in pages, in the same order.
	var paged []listedActor
	for query := "?limit=3"; ; {
		_, got, next := list("owner", query)
		paged = append(paged, got...)
		if next == "" {
			break
		}
		query = "?limit=3&cursor=" + next
	}
	if !slices.Equal(paged, want) {
		t.Fatalf("in pages:\n%+v\nwant:\n%+v", paged, want)
	}

	// Whoever reads the log can see every address in it in the members list as well.
	for _, role := range []string{"owner", "admin", "editor", "viewer", "owner2", "root"} {
		response := starsRequest(e.handler, http.MethodGet, fmt.Sprintf("/api/private/orgs/%d/members", e.org), role, "")
		var members struct {
			Data []struct{ Email string } `json:"data"`
		}
		if response.Code == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
				t.Fatal(err)
			}
		}
		code, actors, _ := list(role, "")
		if reads := role == "owner" || role == "admin"; code != response.Code || (code == http.StatusOK) != reads {
			t.Errorf("%s: audit log %d, members %d", role, code, response.Code)
		}
		for _, actor := range actors {
			if actor.Email != "" && !slices.ContainsFunc(members.Data, func(m struct{ Email string }) bool { return m.Email == actor.Email }) {
				t.Errorf("%s sees %s in the audit log, but not among the members", role, actor.Email)
			}
		}
	}

	// A member who leaves is not shown any more.
	exec(`delete from memberships where org_id=$1 and user_id=(select id from users where name='Viewer')`, e.org)
	if _, got, _ := list("owner", ""); got[9] != (listedActor{Kind: "not_member"}) {
		t.Errorf("a former member is listed as %+v", got[9])
	}
}
