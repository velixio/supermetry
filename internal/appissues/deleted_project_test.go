package appissues_test

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/appissues"
)

// The emails and messages about issues of a deleted project wait. After a restore they
// are sent.
func TestNoticesOfADeletedProjectWait(t *testing.T) {
	for name, set := range map[string][2]string{
		"project":      {`update sites set deleted_at=now()`, `update sites set deleted_at=null`},
		"organization": {`update orgs set deleted_at=now()`, `update orgs set deleted_at=null`},
	} {
		t.Run(name, func(t *testing.T) {
			n := newNotifyFixture(t)
			ctx := context.Background()
			exec := func(sql string) {
				t.Helper()
				if _, err := n.pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			if err := n.svc.SetWebhookSettings(ctx, 1, 7, appissues.WebhookSettings{ChannelIDs: []int64{n.channel(t, 1)}, Kinds: []string{"assigned"}}); err != nil {
				t.Fatal(err)
			}
			if _, err := n.svc.Update(ctx, 7, []int64{n.issue}, n.bobActorOn7(), appissues.Change{Assignee: i64(n.alice)}); err != nil {
				t.Fatal(err)
			}
			hooks := &fakeSender{}
			deliverer := appissues.New(n.pool, func() time.Time { return n.clock.Now().Add(time.Hour) })
			run := func() int {
				t.Helper()
				if err := deliverer.DeliverWebhooks(ctx, hooks, "https://app.example.test"); err != nil {
					t.Fatal(err)
				}
				return n.run(t)
			}
			exec(set[0])
			if mails := run(); mails != 0 || len(n.sender.sent) != 0 || len(hooks.sends) != 0 {
				t.Fatalf("deleted: %d emails, %d messages", mails, len(hooks.sends))
			}
			exec(set[1])
			if mails := run(); mails != 1 || len(hooks.sends) != 1 {
				t.Fatalf("restored: %d emails, %d messages", mails, len(hooks.sends))
			}
		})
	}
}

// The end of a snooze is for the time after a restore.
func TestWakeLeavesDeletedProjectsAlone(t *testing.T) {
	n := newNotifyFixture(t)
	ctx := context.Background()
	if _, err := n.pool.Exec(ctx, `update app_issues set status='ignored', snooze_until='2026-01-01' where id=$1`, n.issue); err != nil {
		t.Fatal(err)
	}
	waker := appissues.NewWaker(n.pool, n.clock.Now)
	for _, step := range []struct {
		set  string
		want int
	}{{`update sites set deleted_at=now()`, 0}, {`update sites set deleted_at=null`, 1}} {
		if _, err := n.pool.Exec(ctx, step.set); err != nil {
			t.Fatal(err)
		}
		if woken, err := waker.Run(ctx); err != nil || woken != step.want {
			t.Fatalf("%s: woken %d, want %d (%v)", step.set, woken, step.want, err)
		}
	}
}
