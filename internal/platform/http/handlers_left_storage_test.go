package platformhttp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"supermetry/internal/config"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/replay"
)

const leftPath = "/api/private/instance/replay-storage/left"

type leftAPI struct {
	replayFixture
	running string
}

func newLeftAPI(t *testing.T) *leftAPI {
	t.Helper()
	f := &leftAPI{newReplayFixture(t, config.ReplayEnv{Enabled: true}), t.TempDir()}
	running := replay.ResolveStorage(config.ReplayEnv{}, "", replay.StoredStorage{Backend: "disk", Dir: f.running})
	disk, err := replay.NewDiskStore(f.running)
	if err != nil {
		t.Fatal(err)
	}
	f.deps.ReplayStore, f.deps.ReplayRunning = disk, &running
	f.deps.ReplayLeft = replay.NewLeftStorages(f.pool.Pool, f.deps.SecretKey, running, disk, func(storage replay.StorageSettings) (replay.BlobStore, error) {
		if storage.Backend.V == "s3" {
			return replay.NewS3Store(storage.S3.V, t.TempDir())
		}
		return replay.NewDiskStore(storage.Dir.V)
	})
	f.handler = platformhttp.New(f.deps)
	return f
}

func (f *leftAPI) call(t *testing.T, method, path string, body any, status int, code string) []replay.LeftStatus {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	response := f.request(t, "owner", method, leftPath+path, string(raw))
	if response.Code != status || code != "" && !strings.Contains(response.Body.String(), `"`+code+`"`) {
		t.Fatalf("%s %s: status=%d body=%s; want %d %s", method, path, response.Code, response.Body.String(), status, code)
	}
	var answer struct{ Storages []replay.LeftStatus }
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer.Storages
}

func (f *leftAPI) audit(t *testing.T) (text string) {
	t.Helper()
	if err := f.pool.Pool.QueryRow(t.Context(), `select coalesce(string_agg(concat_ws(' ', actor_user_id is not null, replace(action, 'instance.replay_storage.', ''), metadata->>'place', metadata->>'pending_deletions', metadata->>'erasures_started_again'), ', ' order by id), '') from audit_log where action like 'instance.replay\_storage.%'`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

func TestLeftReplayStorages(t *testing.T) {
	f := newLeftAPI(t)
	if got := f.call(t, http.MethodGet, "", nil, 200, ""); len(got) != 0 {
		t.Fatalf("storages %+v", got)
	}
	dir := t.TempDir()
	add := map[string]any{"backend": "disk", "dir": dir}
	got := f.call(t, http.MethodPost, "", add, 200, "")
	if len(got) != 1 || got[0].State != replay.LeftUnconfirmed || got[0].Place != dir || got[0].Reason != replay.LeftAdded || got[0].LastOKAt != nil {
		t.Fatalf("storages %+v", got)
	}
	f.call(t, http.MethodPost, "", add, 409, "replay_left_listed")
	f.call(t, http.MethodPost, "", map[string]any{"backend": "disk", "dir": f.running}, 409, "replay_left_listed")
	f.call(t, http.MethodPost, "", map[string]any{"backend": "disk", "dir": dir + "/none"}, 409, "replay_left_empty")
	f.call(t, http.MethodPost, "", map[string]any{"backend": "s3"}, 400, "")

	one := "/" + got[0].ID
	place := map[string]any{"place": dir}
	f.call(t, http.MethodPost, one+"/confirm", map[string]any{"place": "x"}, 409, "replay_left_changed")
	f.call(t, http.MethodPost, "/none/confirm", place, 409, "replay_left_changed")
	f.call(t, http.MethodPost, one+"/confirm", place, 409, "replay_left_empty")
	old, err := replay.NewDiskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	put := func(key, text string) {
		t.Helper()
		if _, err := old.PutIfAbsent(t.Context(), key, strings.NewReader(text)); err != nil {
			t.Fatal(err)
		}
	}
	const file, id = "replay/1/2026-10-08/1.gz", "supermetry-installation.txt"
	put(file, "x")
	put(id, "id-of-another")
	f.call(t, http.MethodPost, one+"/confirm", place, 409, "replay_left_foreign")
	if _, err := old.Delete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(t.Context(), `
		insert into profile_erasure_requests(site_id, profile_id, external_hash, requested_by, status, attempts, last_error)
		values ($1, 1, sha256('1'), 'user:1', 'failed', 20, $2)`, f.siteID, replay.OldStorageFailure); err != nil {
		t.Fatal(err)
	}
	got = f.call(t, http.MethodPost, one+"/confirm", place, 200, "")
	if got[0].State != replay.LeftOK || got[0].LastOKAt == nil || got[0].Error != nil {
		t.Errorf("confirmed: %+v", got[0])
	}
	if _, err := replay.Erasing(f.deps.ReplayStore, f.deps.ReplayLeft).Delete(t.Context(), file); err != nil {
		t.Error(err)
	}
	if _, err := old.Open(t.Context(), file); err == nil {
		t.Error("the file is still there")
	}
	f.call(t, http.MethodPut, one+"/keys", map[string]any{"place": dir, "access_key": "a", "secret_key": "b"}, 409, "replay_left_no_keys")

	// Its disk is away, and then it is gone for good.
	if err := os.Rename(dir, dir+"-away"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(t.Context(), `
		insert into old_storage_deletions(storage, name) select entry->>'marker', name from instance_settings, jsonb_array_elements(settings->'replay_left_storages') entry, unnest('{a,b}'::text[]) name
		union all select 'other', 'a'`); err != nil {
		t.Fatal(err)
	}
	if got = f.call(t, http.MethodGet, "", nil, 200, ""); got[0].State != replay.LeftAway || got[0].Error == nil || *got[0].Error != "files_missing" || got[0].PendingDeletions != 2 || got[0].LastOKAt == nil {
		t.Errorf("away: %+v", got[0])
	}
	f.call(t, http.MethodDelete, one, map[string]any{"place": dir, "pending_deletions": 1}, 409, "replay_left_deletions_changed")
	f.call(t, http.MethodDelete, one, map[string]any{"place": dir}, 400, "")
	if got = f.call(t, http.MethodDelete, one, map[string]any{"place": dir, "pending_deletions": 2}, 200, ""); len(got) != 0 {
		t.Errorf("storages %+v", got)
	}
	var left string
	if err := f.pool.Pool.QueryRow(t.Context(), `select concat((select string_agg(storage, ' ') from old_storage_deletions), ' ', (select count(*) from old_storage_looks))`).Scan(&left); err != nil || left != "other 0" {
		t.Errorf("rows left: %q, %v", left, err)
	}
	if got, want := f.audit(t), "t left_added "+dir+", t left_confirmed "+dir+" 1, t left_gone "+dir+" 2 0"; got != want {
		t.Errorf("audit %q, want %q", got, want)
	}
}

func TestStoragesThatAnEarlierVersionHasLeft(t *testing.T) {
	f := newLeftAPI(t)
	dir := t.TempDir()
	if _, err := f.pool.Pool.Exec(t.Context(), `
		update instance_settings set settings=settings || jsonb_build_object('replay_earlier_storages', jsonb_build_array(
			jsonb_build_object('backend', 'disk', 'place', $1::text, 'left_at', '2026-10-01T00:00:00Z'),
			jsonb_build_object('backend', 'disk', 'place', '/gone', 'left_at', '2026-10-02T00:00:00Z')))`, dir); err != nil {
		t.Fatal(err)
	}
	const earlier = "/api/private/instance/replay-storage/earlier"
	places := func(method, path, body string) (places string) {
		t.Helper()
		response := f.request(t, "owner", method, path, body)
		var answer struct {
			Earlier []struct{ Place string }
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != 200 || answer.Earlier == nil {
			t.Fatalf("%s %s: %d %s", method, path, response.Code, response.Body.String())
		}
		for _, one := range answer.Earlier {
			places += one.Place + " "
		}
		return places
	}
	if got := places("GET", leftPath, ""); got != dir+" /gone " {
		t.Errorf("earlier %q", got)
	}
	if got := places("DELETE", earlier, `{"place":"/other"}`); got != dir+" /gone " {
		t.Errorf("earlier %q after another place", got)
	}
	if got := places("DELETE", earlier, `{"place":"/gone"}`); got != dir+" " {
		t.Errorf("earlier %q after it was dismissed", got)
	}
	if got := places("POST", leftPath, `{"backend":"disk","dir":"`+dir+`"}`); got != "" {
		t.Errorf("earlier %q after it was added", got)
	}
	if got, want := f.audit(t), "t earlier_dismissed /gone, t left_added "+dir; got != want {
		t.Errorf("audit %q, want %q", got, want)
	}
}

// The storage in use can be on the list until the restart.
func TestTheStorageInUseIsNotGivenUp(t *testing.T) {
	f := newLeftAPI(t)
	if response := f.request(t, "owner", http.MethodPut, "/api/private/instance/replay-storage", `{"backend":"disk","dir":"`+f.running+`","migrate":false}`); response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	if response := f.request(t, "owner", http.MethodPut, "/api/private/instance/replay-storage", `{"backend":"disk","dir":"`+t.TempDir()+`","migrate":false}`); response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	got := f.call(t, http.MethodGet, "", nil, 200, "")
	if len(got) != 1 || got[0].State != replay.LeftInUse {
		t.Fatalf("storages %+v", got)
	}
	f.call(t, http.MethodDelete, "/"+got[0].ID, map[string]any{"place": f.running, "pending_deletions": 0}, 409, "replay_left_in_use")
	f.call(t, http.MethodPost, "/"+got[0].ID+"/confirm", map[string]any{"place": f.running}, 409, "replay_left_in_use")
}

func TestNewKeysForALeftStorage(t *testing.T) {
	good := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if good = strings.Contains(r.Header.Get("Authorization"), "Credential=good/"); good {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	f := newLeftAPI(t)
	s3 := map[string]any{"endpoint": server.URL, "bucket": "old", "region": "r", "access_key": "bad", "secret_key": "secret-one"}
	f.call(t, http.MethodPost, "", map[string]any{"backend": "s3", "s3": s3}, 409, "replay_left_keys_refused")
	s3["access_key"] = "good"
	got := f.call(t, http.MethodPost, "", map[string]any{"backend": "s3", "s3": s3}, 200, "")
	if len(got) != 1 || !got[0].SecretKeySet || got[0].Place != server.URL+"/old" {
		t.Fatalf("storages %+v", got)
	}
	keys := map[string]any{"place": got[0].Place, "access_key": "bad", "secret_key": "secret-two"}
	f.call(t, http.MethodPut, "/"+got[0].ID+"/keys", keys, 409, "replay_left_keys_refused")
	keys["access_key"] = "good"
	if got = f.call(t, http.MethodPut, "/"+got[0].ID+"/keys", keys, 200, ""); got[0].State != replay.LeftUnconfirmed {
		t.Errorf("new keys confirm the storage: %+v", got[0])
	}
	var stored string
	if err := f.pool.Pool.QueryRow(t.Context(), `select concat(settings, (select string_agg(metadata::text, '') from audit_log)) from instance_settings`).Scan(&stored); err != nil || strings.Contains(stored, "secret-") {
		t.Errorf("a secret key is stored in clear, %v", err)
	}
}

func TestTheAnswerSaysWhyALeftStorageStays(t *testing.T) {
	f := newLeftAPI(t)
	dir := t.TempDir()
	old, err := replay.NewDiskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"replay/1/2026-10-08/1.gz", "other/file"} {
		if _, err := old.PutIfAbsent(t.Context(), file, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	one := "/" + f.call(t, http.MethodPost, "", map[string]any{"backend": "disk", "dir": dir}, 200, "")[0].ID
	got := f.call(t, http.MethodPost, one+"/confirm", map[string]any{"place": dir}, 200, "")
	if got[0].KeptReason != nil || got[0].CountTriedAt != nil {
		t.Errorf("before a count: %+v", got[0])
	}
	files := replay.Erasing(f.deps.ReplayStore, f.deps.ReplayLeft)
	if _, err := files.DeletePrefix(t.Context(), "replay/1/"); err != nil {
		t.Fatal(err)
	}
	if _, err := replay.LookAtLeft(t.Context(), files, config.ReplayEnv{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	body := f.request(t, "owner", http.MethodGet, leftPath, "").Body.String()
	if !strings.Contains(body, `"kept_reason":"other_files"`) || !strings.Contains(body, `"files":0`) || strings.Contains(body, `"count_tried_at":null`) {
		t.Error(body)
	}
}

func TestFilesOfALeftStorageAreGone(t *testing.T) {
	f := newLeftAPI(t)
	dir := t.TempDir()
	old, err := replay.NewDiskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	const file = "replay/1/2026-10-08/1.gz"
	put := func() {
		t.Helper()
		if _, err := old.PutIfAbsent(t.Context(), file, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	put()
	one := "/" + f.call(t, http.MethodPost, "", map[string]any{"backend": "disk", "dir": dir}, 200, "")[0].ID
	f.call(t, http.MethodPost, one+"/confirm", map[string]any{"place": dir}, 200, "")
	vanish := func() {
		t.Helper()
		if err := os.RemoveAll(dir + "/replay"); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(place string, kinds []string, status int, code string) []replay.LeftStatus {
		t.Helper()
		return f.call(t, http.MethodPost, one+"/files-gone", map[string]any{"place": place, "kinds": kinds}, status, code)
	}
	gone(dir, []string{"replay"}, 409, "replay_left_kinds_changed") // it is there
	vanish()
	files := replay.Erasing(f.deps.ReplayStore, f.deps.ReplayLeft)
	if _, err := files.Delete(t.Context(), file); !replay.OnlyOld(err) {
		t.Fatalf("error = %v", err)
	}
	var list struct{ Storages []replay.LeftStatus }
	if err := json.Unmarshal(f.request(t, "owner", http.MethodGet, leftPath, "").Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if got := list.Storages[0]; got.State != replay.LeftAway || got.Error == nil || *got.Error != "files_vanished" || strings.Join(got.VanishedKinds, " ") != "replay" {
		t.Fatalf("%+v", got)
	}
	gone(dir, nil, 400, "")
	gone("/another", []string{"replay"}, 409, "replay_left_changed")
	gone(dir, []string{"bundles", "replay"}, 409, "replay_left_kinds_changed")
	put()
	gone(dir, []string{"replay"}, 409, "replay_left_kinds_changed")
	vanish()
	if strings.Contains(f.audit(t), "left_files_gone") {
		t.Error("a refused answer is in the audit log")
	}
	got := gone(dir, []string{"replay"}, 200, "")
	if len(got) != 1 || got[0].State != replay.LeftOK || got[0].Error != nil || got[0].KeptReason != nil || got[0].VanishedKinds == nil || len(got[0].VanishedKinds) != 0 {
		t.Errorf("%+v", got)
	}
	if _, err := files.Delete(t.Context(), file); err != nil {
		t.Errorf("a deletion still waits: %v", err)
	}
	var kinds string
	if err := f.pool.Pool.QueryRow(t.Context(), `select metadata->>'kinds' from audit_log where action='instance.replay_storage.left_files_gone' and metadata->>'place'=$1`, dir).Scan(&kinds); err != nil || kinds != `["replay"]` {
		t.Errorf("audit: %s, %v", kinds, err)
	}

	// Off the list, nothing is remembered.
	put()
	f.call(t, http.MethodGet, "", nil, 200, "")
	remembered := func() (n int) {
		t.Helper()
		if err := f.pool.Pool.QueryRow(t.Context(), `select count(*) from old_storage_kinds`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := replay.LookAtLeft(t.Context(), files, config.ReplayEnv{}, time.Now()); err != nil || remembered() != 1 {
		t.Fatalf("%d kinds, %v", remembered(), err)
	}
	f.call(t, http.MethodDelete, one, map[string]any{"place": dir, "pending_deletions": 0}, 200, "")
	if n := remembered(); n != 0 {
		t.Errorf("%d kinds are left", n)
	}
}

func TestWhoMayChangeLeftReplayStorages(t *testing.T) {
	f := newLeftAPI(t)
	routes := map[string]string{"": "GET", "POST ": "POST", "/x/confirm": "POST", "/x/keys": "PUT", "/x/files-gone": "POST", "/x": "DELETE", "/../earlier": "DELETE"}
	for path, method := range routes {
		path = strings.TrimPrefix(path, "POST ")
		for _, actor := range []string{"foreign", "viewer", "editor", "admin"} {
			if response := f.request(t, actor, method, strings.Replace(leftPath+path, "/left/..", "", 1), `{}`); response.Code != http.StatusForbidden {
				t.Errorf("%s %s as %s: %d", method, path, actor, response.Code)
			}
		}
	}
	f.deps.StepUp = oldSession{}
	f.handler = platformhttp.New(f.deps)
	for path, method := range routes {
		path = strings.TrimPrefix(path, "POST ")
		response := f.request(t, "owner", method, strings.Replace(leftPath+path, "/left/..", "", 1), `{}`)
		if want := method != "GET"; strings.Contains(response.Body.String(), "reauth_required") != want {
			t.Errorf("%s %s with an old session: %d %s", method, path, response.Code, response.Body.String())
		}
	}
}
