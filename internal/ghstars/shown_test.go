package ghstars

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"supermetry/internal/shownerror"
)

type noConnection struct{}

func (noConnection) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("dial tcp: lookup api.github.com on 192.0.2.53:53: no such host")
}

func TestSyncErrorTexts(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	const database = "save star state: relation github_star_state does not exist"
	answer := answerError{errors.New("github request: status 500 (GET /repos/a/b)")}
	for name, tt := range map[string]struct {
		err    error
		want   string
		logged string
	}{
		"database":            {errors.New(database), shownerror.Text, database},
		"answer":              {answer, answer.Error(), ""},
		"answer and database": {errors.Join(answer, errors.New(database)), answer.Error(), ""},
		"token ignored":       {ErrTokenIgnored, ErrTokenIgnored.Error(), ""},
		"token lost":          {errTokenLost, errTokenLost.Error(), ""},
	} {
		log.Reset()
		if got := shownError(context.Background(), 1, tt.err); got != tt.want || !strings.Contains(log.String(), tt.logged) {
			t.Errorf("%s: %q, log %q; want %q and %q in the log", name, got, log.String(), tt.want, tt.logged)
		}
	}
}

func TestSyncWithoutConnection(t *testing.T) {
	_, server := newFakeGitHub(t, 0)
	svc, repo, _ := repoService(t, server)
	svc.HTTP = &http.Client{Transport: noConnection{}}
	ctx := context.Background()
	if err := svc.ReconcileRepo(ctx, repo.ID); err == nil || !strings.Contains(err.Error(), "192.0.2.53") {
		t.Fatalf("error = %v, want the whole cause", err)
	}
	got, err := svc.Get(ctx, orgOf(t, svc), repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastError == nil || !strings.HasPrefix(*got.LastError, "GitHub could not be reached") || strings.Contains(*got.LastError, "192.0.2.53") {
		t.Fatalf("last error = %v", got.LastError)
	}
}
