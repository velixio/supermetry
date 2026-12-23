package otlpingest

import (
	"errors"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"supermetry/internal/dropstats"
	"supermetry/internal/intakeshare"
	"supermetry/internal/sites"
)

const (
	// maxReading bounds the requests whose bodies are arriving. A Collector
	// sends 10 requests at once for each of its three signals. One client can
	// hold half of the slots, and while it does, another one still gets 32.
	maxReading = 128
	// readingBytes bounds what those requests, and the ones waiting to be
	// decompressed, hold in buffers. A client can hold half, which is 11 of the
	// largest bodies; more of them wait for room before they are read.
	readingBytes = 96 << 20
	// maxDecoding bounds the requests being decompressed, parsed and converted.
	// These steps work on bytes in memory and wait for nothing, so these slots
	// always come free soon. A request takes one twice: once to decompress and
	// weigh its body, and again when there is room for the parsed form.
	maxDecoding = 8
	// inflatedBytes bounds the decompressed bodies, of requests that wait for
	// room for their parsed form too. One takes up to 30 MiB while its buffer
	// grows.
	inflatedBytes = 64 << 20
	// parsedBytes bounds the parsed and converted forms, as weigh counts them.
	// A request may use all of it, so this is also the limit for one. The whole
	// weight is taken at once before parsing, and then only a decoding slot is
	// waited for, so it always comes free soon.
	parsedBytes = 160 << 20

	// maxWait is how long a request waits in all, for its body to be read and
	// for its turn to be decoded, before it is answered 503. Refusing a body
	// costs the sender the whole transfer again, so waiting is better, but SDKs
	// give up after 10 seconds.
	maxWait = 8 * time.Second

	// firstBuffer is the size the buffer of a body of unknown length starts with.
	firstBuffer = 256 << 10
)

var errBusy = errors.New("no room for the request")

// intakeLimits are shared by the traces, metrics and logs routes.
type intakeLimits struct {
	reading, buffers, decoding, inflated, parsed *intakeshare.Shares
	bodyGrace, maxWait                           time.Duration
}

func newIntakeLimits() intakeLimits {
	return intakeLimits{intakeshare.New(maxReading), intakeshare.New(readingBytes), intakeshare.New(maxDecoding),
		intakeshare.NewTurns(inflatedBytes), intakeshare.NewTurns(parsedBytes), intakeshare.BodyGrace, maxWait}
}

// WithTrustedProxies sets the proxies whose X-Forwarded-For names the client.
func (h *Handler) WithTrustedProxies(trusted []netip.Prefix) *Handler {
	h.trusted = trusted
	return h
}

// receive reads and decompresses the body of an authenticated request and makes
// sure there is room for its parsed form. When ok, the caller holds that room and
// a decoding slot until it calls done, which it must do once the parsed request
// is no longer needed; calling it again does nothing. Otherwise the request has
// been answered. Requests refused for lack of room or time are counted as
// queue_full, those that are too heavy to parse as invalid. Both, and bodies
// over the size limit, count as drops of the site too.
func (h *Handler) receive(w http.ResponseWriter, r *http.Request, kind routeKind, site sites.Site, now time.Time, ct, key string, count func(what string)) (body []byte, done func(), ok bool) {
	compressed, known := isGzip(r.Header.Get("Content-Encoding"))
	if !known {
		fail(w, http.StatusUnsupportedMediaType, "unsupported content encoding")
		return nil, nil, false
	}
	client := intakeshare.ClientOf(r, h.trusted, key)
	body, done, err := h.receiveFrom(client, w, r, kind, ct, compressed)
	switch {
	case err == nil:
		return body, done, true
	case errors.Is(err, errBusy):
		count("queue_full")
		h.intake.Drop(site, now, dropstats.AppRequestBusy)
		w.Header().Set("Retry-After", "5")
		fail(w, http.StatusServiceUnavailable, "too many requests in flight")
	case intakeshare.Slow(err):
		count("queue_full")
		h.intake.Drop(site, now, dropstats.AppRequestBusy)
		w.Header().Set("Retry-After", "5")
		fail(w, http.StatusServiceUnavailable, "request body arrived too slowly")
	case errors.Is(err, errTooHeavy):
		count("invalid")
		h.intake.Drop(site, now, dropstats.AppRequestTooLarge)
		fail(w, http.StatusRequestEntityTooLarge, "request too large once parsed: send smaller batches, for example by lowering send_batch_max_size (Collector), OTEL_BSP_MAX_EXPORT_BATCH_SIZE (spans) or OTEL_BLRP_MAX_EXPORT_BATCH_SIZE (logs)")
	case errors.Is(err, ErrTooLarge), errors.Is(err, intakeshare.ErrTooLarge):
		h.intake.Drop(site, now, dropstats.AppRequestTooLarge)
		fail(w, http.StatusRequestEntityTooLarge, "request too large")
	default:
		fail(w, http.StatusBadRequest, "malformed request body")
	}
	return nil, nil, false
}

func (h *Handler) receiveFrom(client intakeshare.Client, w http.ResponseWriter, r *http.Request, kind routeKind, ct string, compressed bool) (body []byte, done func(), err error) {
	if r.ContentLength > MaxCompressedBytes {
		intakeshare.Refuse(w, r)
		return nil, nil, ErrTooLarge
	}
	left := h.maxWait
	wait := func(s *intakeshare.Shares, n int64) error {
		start := time.Now()
		ok := s.Wait(r.Context(), client, n, left)
		left -= time.Since(start)
		if !ok {
			return errBusy
		}
		return nil
	}

	if err := wait(h.reading, 1); err != nil {
		intakeshare.Refuse(w, r)
		return nil, nil, err
	}
	stopReading := sync.OnceFunc(func() { h.reading.Give(client, 1) })
	defer stopReading()

	buffers := lease{pool: h.buffers, client: client, wait: wait}
	inflated := lease{pool: h.inflated, client: client, wait: wait}
	defer func() {
		if err != nil {
			buffers.close()
			inflated.close()
		}
	}()

	// Room for the whole body is taken before it is read, so requests that wait
	// for room hold none. A body of unknown length starts small and then takes
	// room for the largest body in one step, so while it waits it holds little.
	var buf []byte
	if n := r.ContentLength + 1; n > 0 {
		if err := buffers.take(n); err != nil {
			intakeshare.Refuse(w, r)
			return nil, nil, err
		}
		buf = make([]byte, 0, n)
	}
	paced := intakeshare.Pace(w, r, r.Body, h.bodyGrace)
	raw, err := intakeshare.ReadGrowing(paced, buf, firstBuffer, MaxCompressedBytes/firstBuffer, MaxCompressedBytes, func(n int64) error {
		start := time.Now()
		defer func() { paced.Pause(time.Since(start)) }()
		return buffers.take(n)
	}, buffers.give)
	paced.Done(err)
	stopReading() // from here on the client is not waited for
	if err != nil {
		return nil, nil, err
	}

	// Nothing is waited for while holding a decoding slot, and nothing but a
	// slot while holding room for the parsed form.
	var inflate []byte
	if compressed {
		n := inflatedSize(raw)
		if err := inflated.take(n); err != nil {
			return nil, nil, err
		}
		inflate = make([]byte, 0, n)
	}
	if err := wait(h.decoding, 1); err != nil {
		return nil, nil, err
	}
	if compressed {
		if raw, err = gunzip(raw, inflate, MaxDecompressedBytes, inflated.takeNow, inflated.give); err == nil {
			buffers.close()
		}
	}
	var weight int64
	if err == nil {
		weight, err = weigh(kind, ct, raw, parsedBytes)
	}
	h.decoding.Give(client, 1)
	if err != nil {
		return nil, nil, err
	}
	if err := wait(h.parsed, weight); err != nil {
		return nil, nil, err
	}
	if err := wait(h.decoding, 1); err != nil {
		h.parsed.Give(client, weight)
		return nil, nil, err
	}
	return raw, sync.OnceFunc(func() {
		buffers.close()
		inflated.close()
		h.parsed.Give(client, weight)
		h.decoding.Give(client, 1)
	}), nil
}

// lease is what one request holds of a pool.
type lease struct {
	pool   *intakeshare.Shares
	client intakeshare.Client
	wait   func(*intakeshare.Shares, int64) error
	held   int64
}

func (l *lease) take(n int64) error {
	if err := l.wait(l.pool, n); err != nil {
		return err
	}
	l.held += n
	return nil
}

// takeNow is take that does not wait.
func (l *lease) takeNow(n int64) error {
	if !l.pool.Take(l.client, n) {
		return errBusy
	}
	l.held += n
	return nil
}

func (l *lease) give(n int64) {
	l.held -= n
	l.pool.Give(l.client, n)
}

func (l *lease) close() { l.give(l.held) }
