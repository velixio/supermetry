package sentryingest

import (
	"context"
	"strings"
	"testing"

	"supermetry/internal/obslogs"
	"supermetry/internal/testpg"
)

// A release name that an upload accepts must reach the database whole, or it
// no longer matches the source maps and commits of the release.
func TestLongReleaseNamesStayWhole(t *testing.T) {
	long := "my-app@1.2.3+" + strings.Repeat("a", 200-len("my-app@1.2.3+"))
	for name, read := range map[string]func(t *testing.T, release string) string{
		"event": func(t *testing.T, release string) string {
			ev, body := normalise(t, `{"message":"m","timestamp":1794924000,"release":"`+release+`"}`)
			if body.Release != ev.Release {
				t.Errorf("the body has %q, the event %q", body.Release, ev.Release)
			}
			return ev.Release
		},
		"session": func(t *testing.T, release string) string {
			evs, _, _, err := parseSession([]byte(`{"sid":"e2d8c5b0","did":"u","init":true,"started":"`+testNow.Format("2006-01-02T15:04:05Z")+`","attrs":{"release":"`+release+`"}}`), EventContext{}, testSite(), testNow)
			if err != nil || len(evs) == 0 {
				t.Fatalf("%d events, %v", len(evs), err)
			}
			return evs[0].Release
		},
		"transaction": func(t *testing.T, release string) string {
			out, _ := parseTx(t, []byte(strings.Replace(string(txPayload("")), "app@1.0", release, 1)))
			return out[0].Release
		},
		"span": func(t *testing.T, release string) string {
			out, _ := parseV2(t, v2Container(v2Item(txRoot, "", true, "GET /x", 0, 0.1, `{"sentry.release":{"value":"`+release+`","type":"string"}}`)))
			return out[0].Release
		},
		"log": func(t *testing.T, release string) string {
			var recs []obslogs.Record
			recs, err := ParseLogItem([]byte(`{"items":[{"timestamp":1794924000,"level":"info","body":"m","attributes":{"sentry.release":{"value":"`+release+`","type":"string"}}}]}`), testSite(), testNow, nil)
			if err != nil || len(recs) != 1 {
				t.Fatalf("%d records, %v", len(recs), err)
			}
			return recs[0].Release
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := read(t, long); got != long {
				t.Errorf("%d bytes kept of %d", len(got), len(long))
			}
			if got := read(t, long+"b"); got != long {
				t.Errorf("%d bytes kept of a name that is too long", len(got))
			}
		})
	}
}

func TestLongReleaseNameFindsItsSourceMap(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	long := "my-app@1.2.3+" + strings.Repeat("a", 100)
	if _, err := pool.Exec(ctx, `
insert into orgs(name,slug) values('A','a');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values (1,1,'appsymb0001a','A1','UTC',30,'app');
insert into app_artifact_bundles(id,org_id,site_ids,release,checksum,state) overriding system value values (1,1,'{1}','`+long+`','`+rep("1")+`','ok');
insert into app_artifact_files(bundle_id,org_id,site_id,release,url,type,blob_key,sourcemap_ref) values
 (1,1,1,'`+long+`','~/app.js','minified_source','b1/app.js','app.js.map'),(1,1,1,'`+long+`','~/app.js.map','source_map','b1/app.js.map','')`); err != nil {
		t.Fatal(err)
	}
	ev, _ := normalise(t, `{"message":"m","timestamp":1794924000,"release":"`+long+`"}`)
	if key, ok, err := NewPGArtifactStore(pool).MapByURL(ctx, 1, ev.Release, "", "~/app.js"); err != nil || !ok || key != "b1/app.js.map" {
		t.Fatalf("map %q, %v, %v", key, ok, err)
	}
}
