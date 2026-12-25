package sentryapi

import "testing"

// A token that an earlier version stored with an empty list of projects may use none. It
// must not create a release or a bundle for the whole organization.
func TestTokenWithAnEmptyProjectList(t *testing.T) {
	e := newEnv(t, nil)
	all, none := e.svc(t, e.owner, []string{Scope}, nil), e.svc(t, e.owner, []string{Scope}, []int32{10})
	e.mustExec(t, `update api_keys set site_ids='{}' where site_ids='{10}'`)
	e.createRel(t, all, "everyone", nil)
	b := fixtureBundle(t)
	e.upload(t, all, "file", sha(b), b)
	before := e.countOf(t, `select count(*) from app_releases`)

	const org = "/api/0/organizations/acme/"
	bundle := map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}}
	named := map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": []string{"appsite00010"}}
	for _, c := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"POST", org + "releases/", map[string]any{"version": "mine"}, 403},
		{"POST", org + "releases/", map[string]any{"version": "mine", "projects": []string{"appsite00010"}}, 403},
		{"POST", org + "releases/", map[string]any{"version": "everyone"}, 403},
		{"GET", org + "releases/everyone/", nil, 404},
		{"PUT", org + "releases/everyone/", map[string]any{"url": "https://example.test"}, 404},
		{"DELETE", org + "releases/everyone/", nil, 404},
		{"POST", org + "releases/everyone/deploys/", map[string]any{"environment": "production"}, 404},
		{"POST", org + "artifactbundle/assemble/", bundle, 403},
		{"POST", org + "artifactbundle/assemble/", named, 403},
	} {
		if s, out := e.json(t, c.method, c.path, none, c.body); s != c.want {
			t.Errorf("%s %s %v = %d %v, want %d", c.method, c.path, c.body, s, out, c.want)
		}
	}
	if s, rows, _ := e.list(t, org+"releases/", none); s != 200 || len(rows) != 0 {
		t.Errorf("releases = %d %v, want none", s, rows)
	}
	if n := e.countOf(t, `select count(*) from app_releases`); n != before {
		t.Errorf("%d releases, want %d", n, before)
	}
	if n := e.countOf(t, `select (select count(*) from app_artifact_bundles) + (select count(*) from app_deploys)`); n != 0 {
		t.Errorf("%d bundles and deploys, want none", n)
	}
}
