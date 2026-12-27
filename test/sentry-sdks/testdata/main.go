package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/getsentry/sentry-go"
)

func main() {
	if sentry.Init(sentry.ClientOptions{
		Dsn:              os.Getenv("SENTRY_DSN"),
		Release:          os.Getenv("SENTRY_RELEASE"),
		Environment:      os.Getenv("SENTRY_ENVIRONMENT"),
		EnableTracing:    true,
		TracesSampleRate: 1,
	}) != nil {
		os.Exit(1)
	}
	sentry.ConfigureScope(func(s *sentry.Scope) {
		s.SetUser(sentry.User{ID: "probe-user", Email: "probe@example.test", Username: "probe-name"})
		s.SetTag("probe", "green")
		s.SetContext("private_probe", sentry.Context{"marker": "probe-hidden"})
	})
	sentry.AddBreadcrumb(&sentry.Breadcrumb{Message: "probe crumb probe@example.test", Category: "check"})
	sentry.CaptureException(fmt.Errorf("probe failure: %w", errors.New("probe cause")))
	sentry.CaptureMessage("probe message")

	ctx := context.Background()
	tx := sentry.StartTransaction(ctx, "probe transaction", sentry.WithOpName("task"))
	child := tx.StartChild("probe.child")
	time.Sleep(20 * time.Millisecond)
	child.Finish()
	tx.Finish()
	sentry.NewLogger(ctx).Info().Emit("probe log")

	check := &sentry.CheckIn{MonitorSlug: os.Getenv("MONITOR"), Status: sentry.CheckInStatusInProgress}
	config := &sentry.MonitorConfig{Schedule: sentry.CrontabSchedule("0 2 * * *")}
	id := sentry.CaptureCheckIn(check, config)
	if id != nil {
		sentry.CaptureCheckIn(&sentry.CheckIn{ID: *id, MonitorSlug: check.MonitorSlug, Status: sentry.CheckInStatusOK}, config)
	}
	if !sentry.Flush(15*time.Second) || id == nil {
		os.Exit(1)
	}
}
