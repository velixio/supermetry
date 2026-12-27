package visitdays_test

import (
	"bytes"
	"net/http"
	"testing"

	"supermetry/internal/testapi"
)

// From the mark of a day on, no visit of it is shown, whichever of its rows are left.
func TestVisitOfAMarkedDayIsNotShown(t *testing.T) {
	env := testapi.New(t)
	org := env.Org(t)
	site := env.DemoSite(t, org, 12)
	exec := func(sql string) {
		t.Helper()
		if _, err := env.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	var id string
	if err := env.Pool.QueryRow(t.Context(), `select min(session_id)::text from sessions_closed where day='2026-10-01'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	ask := func() testapi.Resp {
		return env.Do(t, testapi.Req{Name: t.Name(), Method: http.MethodGet, Path: "/api/private/sessions/" + id + "?site_id=" + site.String(), Cookie: env.Session(t, org.Owner)})
	}
	if response := ask(); response.Status != http.StatusOK {
		t.Fatalf("before the mark: %d %s", response.Status, response.Body)
	}
	exec(`update day_close set detail_removed_at=now(), version=version+1 where day='2026-10-01'`)
	for _, rows := range []string{"custom_closed", "events", "sessions", "sessions_closed"} {
		if response := ask(); !says(response) {
			t.Errorf("before the rows of %s are deleted: %d %.200s", rows, response.Status, response.Body)
		}
		exec(`delete from ` + rows)
	}
	if response := ask(); !says(response) {
		t.Errorf("without rows: %d %.200s", response.Status, response.Body)
	}
}

func says(response testapi.Resp) bool {
	return response.Status >= 400 && response.Status < 500 && bytes.Contains(response.Body, []byte(`"available_from":"2026-10-02"`))
}
