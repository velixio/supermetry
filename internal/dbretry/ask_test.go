package dbretry

import (
	"testing"
	"time"

	"supermetry/internal/testpg"
)

// After a restart or a crash the id can stand for another transaction, so a row has to
// confirm it. A crash without a new start time shows in the time of the statistics.
func TestAskAfterARestart(t *testing.T) {
	pool, _ := testpg.New(t)
	var began transaction
	if err := pool.QueryRow(t.Context(), `select pg_current_xact_id()::text, pg_postmaster_start_time(), now()`).Scan(&began.id, &began.server, &began.at); err != nil {
		t.Fatal(err)
	}
	longAgo := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC) // before the statistics began
	for _, tc := range []struct {
		name          string
		began         transaction
		row           string
		stored, known bool
	}{
		{"same server", began, "false", true, true},
		{"restarted, row there", transaction{began.id, began.server.Add(-time.Hour), began.at}, "true", true, true},
		{"restarted, row gone", transaction{began.id, began.server.Add(-time.Hour), began.at}, "false", false, true},
		{"an id that was lost", transaction{"4611686018427387904", began.server.Add(-time.Hour), began.at}, "false", false, true},
		{"crashed since, row there", transaction{began.id, began.server, longAgo}, "true", true, true},
		{"crashed since, row gone", transaction{began.id, began.server, longAgo}, "false", false, true},
	} {
		stored, known, err := Once{Pool: pool}.ask(t.Context(), tc.began, &Sample{SQL: `select ` + tc.row})
		if stored != tc.stored || known != tc.known || err != nil {
			t.Errorf("%s: stored %t, known %t, %v", tc.name, stored, known, err)
		}
	}
}
