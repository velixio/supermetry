// Package download makes HTTP requests that give up early on a connection that
// does not answer, and try again.
package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

type policy struct {
	attempts int
	pause    time.Duration // before the second attempt; grows with each one
	answer   time.Duration // to connect and receive the response headers
	idle     time.Duration // without a single byte of the body
}

var standard = policy{attempts: 4, pause: time.Second, answer: 15 * time.Second, idle: 30 * time.Second}

var errStalled = errors.New("the server stopped answering")

// Do sends a request without a body. It tries again when the server cannot be
// reached, does not answer in time, or answers 408, 429 or 5xx, and calls
// onRetry before each new attempt. The caller checks the status, as for
// http.Client.Do. There is no limit on the whole time, which depends on the
// size and the line; the caller sets one through the request's context. A body
// that stalls or breaks off ends in a read error and is not fetched again.
func Do(client *http.Client, request *http.Request, onRetry func(attempt, attempts int)) (*http.Response, error) {
	return standard.do(client, request, onRetry)
}

func (p policy) do(client *http.Client, request *http.Request, onRetry func(attempt, attempts int)) (*http.Response, error) {
	for attempt := 1; ; attempt++ {
		response, err := p.once(client, request)
		if attempt == p.attempts || request.Context().Err() != nil || !temporary(response, err) {
			return response, err
		}
		if response != nil {
			_ = response.Body.Close()
		}
		if onRetry != nil {
			onRetry(attempt, p.attempts-1)
		}
		select {
		case <-request.Context().Done():
			return nil, request.Context().Err()
		case <-time.After(time.Duration(attempt) * p.pause):
		}
	}
}

func temporary(response *http.Response, err error) bool {
	if err == nil {
		return response.StatusCode == http.StatusRequestTimeout || response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500
	}
	// Not a refused redirect or a bad certificate.
	var network *net.OpError
	var timeout net.Error
	return errors.Is(err, errStalled) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &network) || errors.As(err, &timeout) && timeout.Timeout()
}

func (p policy) once(client *http.Client, request *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(request.Context())
	body := &watchedBody{idle: p.idle, cancel: cancel}
	body.timer = time.AfterFunc(p.answer, func() {
		body.stalled.Store(true)
		cancel()
	})
	response, err := client.Do(request.WithContext(ctx))
	body.timer.Stop()
	if err != nil {
		cancel()
		return nil, body.explain(withoutQuery(err))
	}
	body.ReadCloser = response.Body
	response.Body = body
	return response, nil
}

// withoutQuery shortens the address in an error. GitHub redirects a download to
// an address whose query is a signature, and errors end up in logs.
func withoutQuery(err error) error {
	var failed *url.Error
	if !errors.As(err, &failed) {
		return err
	}
	if address, parseErr := url.Parse(failed.URL); parseErr == nil {
		address.RawQuery, address.Fragment, address.User = "", "", nil
		failed.URL = address.String()
	} else {
		failed.URL = "the download address"
	}
	// Go quotes a redirect address that it cannot read.
	if strings.Contains(failed.Err.Error(), "parse Location header") {
		failed.Err = errors.New("the server redirected to an address that is not valid")
	}
	return err
}

type watchedBody struct {
	io.ReadCloser
	idle    time.Duration
	timer   *time.Timer
	cancel  context.CancelFunc
	stalled atomic.Bool
}

func (b *watchedBody) Read(buffer []byte) (int, error) {
	b.timer.Reset(b.idle)
	n, err := b.ReadCloser.Read(buffer)
	b.timer.Stop()
	return n, b.explain(err)
}

func (b *watchedBody) Close() error {
	b.timer.Stop()
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// explain names the reason for a cancellation of our own.
func (b *watchedBody) explain(err error) error {
	if err != nil && err != io.EOF && b.stalled.Load() {
		return fmt.Errorf("%w (%w)", errStalled, err)
	}
	return err
}
