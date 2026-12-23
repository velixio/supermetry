package appissues_test

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/appissues"
	"supermetry/internal/querylimit"
)

func TestLargeReadsNeedAPlace(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	limit := querylimit.New(1, 30*time.Millisecond) // one place
	svc := f.svc.WithLimit(limit)
	_, done, err := limit.Begin(ctx, f.pool)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	for name, read := range map[string]func() error{
		"impact":   func() error { _, err := svc.Impact(ctx, 7, f.issue); return err },
		"merged":   func() error { _, err := svc.Merged(ctx, 7, f.issue); return err },
		"feedback": func() error { _, err := svc.Feedback(ctx, 7, appissues.FeedbackQuery{Limit: 10}); return err },
	} {
		if err := read(); querylimit.Detail(err) == "" {
			t.Errorf("%s without a free place: %v", name, err)
		}
	}
}
