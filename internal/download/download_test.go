package download

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var quick = policy{attempts: 4, pause: time.Millisecond, answer: 100 * time.Millisecond, idle: 100 * time.Millisecond}

// serve starts a server that hands each request and its number to handle.
func serve(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, n int32)) (*http.Request, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handle(w, r, requests.Add(1))
	}))
	t.Cleanup(server.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	return request, &requests
}

func TestDoTriesAgain(t *testing.T) {
	for name, first := range map[string]func(http.ResponseWriter, *http.Request){
		"no answer":         func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		"connection closed": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"busy":              func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
		"too many requests": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) },
	} {
		t.Run(name, func(t *testing.T) {
			request, requests := serve(t, func(w http.ResponseWriter, r *http.Request, n int32) {
				if n == 1 {
					first(w, r)
					return
				}
				_, _ = io.WriteString(w, "file")
			})
			retries := 0
			response, err := quick.do(http.DefaultClient, request, func(int, int) { retries++ })
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil || string(body) != "file" || requests.Load() != 2 || retries != 1 {
				t.Fatalf("body=%q err=%v requests=%d retries=%d", body, err, requests.Load(), retries)
			}
		})
	}
}

func TestDoGivesUp(t *testing.T) {
	request, requests := serve(t, func(_ http.ResponseWriter, r *http.Request, _ int32) { <-r.Context().Done() })
	if _, err := quick.do(http.DefaultClient, request, nil); !errors.Is(err, errStalled) || requests.Load() != 4 {
		t.Fatalf("err=%v requests=%d, want 4 attempts", err, requests.Load())
	}
}

func TestDoAsksOnceWhenAnotherAttemptCannotHelp(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		request, requests := serve(t, func(w http.ResponseWriter, _ *http.Request, _ int32) { w.WriteHeader(http.StatusNotFound) })
		response, err := quick.do(http.DefaultClient, request, nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound || requests.Load() != 1 {
			t.Fatalf("status=%d requests=%d", response.StatusCode, requests.Load())
		}
	})
	t.Run("refused redirect", func(t *testing.T) {
		request, requests := serve(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		})
		refused := errors.New("refused")
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return refused }}
		if _, err := quick.do(client, request, nil); !errors.Is(err, refused) || requests.Load() != 1 {
			t.Fatalf("err=%v requests=%d", err, requests.Load())
		}
	})
	t.Run("canceled", func(t *testing.T) {
		request, requests := serve(t, func(w http.ResponseWriter, _ *http.Request, _ int32) { w.WriteHeader(http.StatusBadGateway) })
		ctx, cancel := context.WithCancel(t.Context())
		slow := quick
		slow.pause = time.Hour
		if _, err := slow.do(http.DefaultClient, request.WithContext(ctx), func(int, int) { cancel() }); !errors.Is(err, context.Canceled) || requests.Load() != 1 {
			t.Fatalf("err=%v requests=%d", err, requests.Load())
		}
	})
}

// GitHub sends a download on to an address that is signed.
func TestAnErrorDoesNotShowASignedAddress(t *testing.T) {
	stopped := httptest.NewServer(http.NotFoundHandler())
	stopped.Close()
	for name, target := range map[string]string{
		"not reachable":  stopped.URL + "/file?sig=SECRET#SECRET",
		"not an address": "https://files.example/%zz?sig=SECRET",
		"with a sign-in": strings.Replace(stopped.URL, "//", "//user:SECRET@", 1) + "/file",
	} {
		t.Run(name, func(t *testing.T) {
			request, _ := serve(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
				w.Header().Set("Location", target)
				w.WriteHeader(http.StatusFound)
			})
			_, err := quick.do(http.DefaultClient, request, nil)
			if err == nil || strings.Contains(err.Error(), "SECRET") {
				t.Fatalf("err = %v", err)
			}
			if name == "not reachable" && !strings.Contains(err.Error(), stopped.URL+"/file") {
				t.Fatalf("the address is missing: %v", err)
			}
		})
	}
}

// The whole download may take long, but not a single silence in it.
func TestBodyMayBeSlowButNotSilent(t *testing.T) {
	for name, silent := range map[string]bool{"slow": false, "silent": true} {
		t.Run(name, func(t *testing.T) {
			request, _ := serve(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
				for range 10 {
					_, _ = io.WriteString(w, "x")
					w.(http.Flusher).Flush()
					if silent {
						<-r.Context().Done()
						return
					}
					time.Sleep(30 * time.Millisecond)
				}
			})
			response, err := quick.do(http.DefaultClient, request, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if silent && !errors.Is(err, errStalled) || !silent && (err != nil || len(body) != 10) {
				t.Fatalf("read %d bytes, err=%v", len(body), err)
			}
		})
	}
}

// Only the server's silence counts, not the time the caller takes.
func TestBodyWaitsForTheReader(t *testing.T) {
	request, _ := serve(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		_, _ = w.Write(make([]byte, 1<<20))
	})
	response, err := quick.do(http.DefaultClient, request, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if _, err := io.ReadFull(response.Body, make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * quick.idle)
	if n, err := io.Copy(io.Discard, response.Body); err != nil || n != 1<<20-10 {
		t.Fatalf("read %d bytes, err=%v", n, err)
	}
}

// Closing the body early has to end the request, or the connection stays open.
func TestCloseCancelsTheRequest(t *testing.T) {
	request, _ := serve(t, func(w http.ResponseWriter, _ *http.Request, _ int32) { _, _ = io.WriteString(w, "file") })
	var sent context.Context
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent = r.Context()
		return http.DefaultTransport.RoundTrip(r)
	})}
	response, err := Do(client, request, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sent.Err() != nil {
		t.Fatal("the request was canceled before its body was read")
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(sent.Err(), context.Canceled) {
		t.Fatalf("context after Close = %v, want canceled", sent.Err())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The other tests use shorter times.
func TestStandardPolicy(t *testing.T) {
	want := policy{attempts: 4, pause: time.Second, answer: 15 * time.Second, idle: 30 * time.Second}
	if standard != want {
		t.Fatalf("standard = %+v, want %+v", standard, want)
	}
}
