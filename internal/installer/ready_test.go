package installer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"supermetry/internal/db"
	platformauth "supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
	"supermetry/internal/testpg"
)

func TestCheckSetupRequired(t *testing.T) {
	t.Parallel()
	for _, required := range []bool{true, false} {
		required := required
		t.Run(fmt.Sprintf("required_%t", required), func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/private/setup/status" {
					t.Errorf("path = %q", r.URL.Path)
				}
				fmt.Fprintf(w, `{"available":%t}`, required)
			}))
			defer server.Close()
			got, err := CheckSetupRequired(context.Background(), server.URL)
			if err != nil {
				t.Fatal(err)
			}
			if got != required {
				t.Fatalf("CheckSetupRequired() = %t, want %t", got, required)
			}
		})
	}
}

// The real handler decides the response shape, not a copy of it in this test.
func TestCheckSetupRequiredAgainstServerHandler(t *testing.T) {
	if os.Getenv("SUPERMETRY_TEST_DSN") == "" {
		t.Skip("SUPERMETRY_TEST_DSN is not set")
	}
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	data := &store.Store{Pool: pool}
	box, err := platformcrypto.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"), "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(platformhttp.New(platformhttp.Deps{Auth: platformauth.New(data, &mail.Fake{}, box, "https://supermetry.example")}))
	defer server.Close()
	check := func(want bool) {
		t.Helper()
		got, err := CheckSetupRequired(ctx, server.URL)
		if err != nil || got != want {
			t.Fatalf("CheckSetupRequired() = %t, %v, want %t", got, err, want)
		}
	}
	check(true)
	if _, err := users.New(data).Create(ctx, "owner@example.test", "Owner", "pw-123456789"); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestCheckSetupRequiredRejectsOtherShapes(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"setup_required":true}`)
	}))
	defer server.Close()
	if _, err := CheckSetupRequired(context.Background(), server.URL); err == nil {
		t.Fatal("a response without the available field was accepted")
	}
}

func TestCheckSetupRequiredHonorsContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CheckSetupRequired(ctx, "http://127.0.0.1:1"); err == nil {
		t.Fatal("CheckSetupRequired() error = nil, want canceled request")
	}
}

func TestWaitReady(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			t.Errorf("path = %q, want /readyz", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	if err := WaitReady(context.Background(), server.URL, time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestWaitReadyHonorsContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WaitReady(ctx, "http://127.0.0.1:1", time.Minute); err != context.Canceled {
		t.Fatalf("WaitReady() error = %v, want context.Canceled", err)
	}
}
