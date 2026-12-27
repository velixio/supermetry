package retention

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type interruptedRemoval struct {
	pgx.Tx
	marked, committed, detached, detachedBeforeCommit bool
	denied, commitFailed                              bool
}

func (r *interruptedRemoval) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, "COMMENT ON TABLE") {
		if r.denied {
			return pgconn.CommandTag{}, errors.New("comment denied")
		}
		r.marked = strings.Contains(sql, "test-mark")
	}
	if strings.Contains(sql, "DETACH PARTITION") {
		r.detached = true
		r.detachedBeforeCommit = !r.committed
		return pgconn.CommandTag{}, errors.New("lost connection after detach")
	}
	return pgconn.CommandTag{}, nil
}

func TestInterruptedDetachLeavesMark(t *testing.T) {
	for _, denied := range []bool{false, true} {
		r := &interruptedRemoval{denied: denied}
		if err := markAndDetach(t.Context(), r, r, "logs", "logs_20260101", "test-mark", false); err == nil {
			t.Fatal("expected interruption")
		}
		if r.detachedBeforeCommit || r.detached == denied || r.marked != r.detached {
			t.Errorf("comment denied %v, marked %v, committed %v, detached %v", denied, r.marked, r.committed, r.detached)
		}
	}
}

func (r *interruptedRemoval) Commit(context.Context) error {
	if r.commitFailed {
		return errors.New("commit failed")
	}
	r.committed = r.marked
	return nil
}

func TestRemovalRange(t *testing.T) {
	for _, name := range []string{"events_rf_202601", "events_r7_202601", "sessions_r8_20260101", "logs_20260229", "logs_202601", "other_20260101", "app_events_20260101", "replay_sessions_backup"} {
		if _, _, _, ok := removalRange(name); ok {
			t.Errorf("accepted %s", name)
		}
	}
	for name, end := range map[string]string{"events_r30_20260131": "2026-02-01", "sessions_r7_20260228": "2026-03-01", "app_event_bodies_202602": "2026-03-01", "logs_20260101": "2026-01-02", "replay_sessions_202512": "2026-01-01"} {
		_, _, p, ok := removalRange(name)
		if !ok || p.To.Format("2006-01-02") != end {
			t.Errorf("%s has range %v", name, p)
		}
	}
}

func TestRemovalMarkBindsRelationAndRange(t *testing.T) {
	_, _, p, ok := removalRange("events_r7_20260201")
	if !ok {
		t.Fatal("missing raw partition")
	}
	original := relation{namespace: 1, parent: 2, child: 3}
	mark := original.mark(p)
	for _, other := range []relation{
		{namespace: 4, parent: 2, child: 3},
		{namespace: 1, parent: 4, child: 3},
		{namespace: 1, parent: 2, child: 4},
	} {
		if other.mark(p) == mark {
			t.Errorf("same mark for %v", other)
		}
	}
	for _, name := range []string{"events_r30_20260201", "events_r7_20260202"} {
		_, _, other, ok := removalRange(name)
		if !ok || original.mark(other) == mark {
			t.Errorf("invalid mark for %s", name)
		}
	}
}

func TestRemovalChecksListedParentAndBounds(t *testing.T) {
	_, _, want, ok := removalRange("app_events_202603")
	if !ok {
		t.Fatal("missing month")
	}
	p := want
	p.Parent = "app_sessions"
	if matchesPartition(p, want) {
		t.Fatal("accepted another parent")
	}
	p.Parent = "app_events"
	if !matchesPartition(p, want) {
		t.Fatal("rejected matching month")
	}
	p.To = p.To.AddDate(0, 0, 1)
	if matchesPartition(p, want) {
		t.Fatal("accepted a longer month")
	}
}

func TestFailedMarkCommitStopsDetach(t *testing.T) {
	r := &interruptedRemoval{commitFailed: true}
	if err := markAndDetach(t.Context(), r, r, "logs", "logs_20260101", "test-mark", false); err == nil || !r.marked || r.detached {
		t.Fatalf("marked %v, detached %v, error %v", r.marked, r.detached, err)
	}
}
