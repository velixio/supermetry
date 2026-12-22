// Command realtime load-tests the live stream: it opens many server-sent event
// streams, sends events at a steady rate and measures the time from sending an
// event to reading it from each stream. run.sh starts a server for it.
//
// Each stream watches one site. A stream over many sites costs the server more
// writes, which this test does not measure. The run fails when a budget is
// exceeded or when a stream misses or repeats an event.
//
// The client runs on the same machine as the server, so its own CPU use is part
// of the machine load; the reported CPU and memory are the server's alone.
//
// The memory of the streams is what the server frees when half of them close:
// live heap and stacks right after a forced collection. No events are sent
// meanwhile, since the growth of the session store would count too. Socket
// buffers in the kernel are not included.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Budgets of the realtime plan, for the default shape.
const (
	maxLatencyP95  = 1500 * time.Millisecond
	maxStreamCores = 1.0
	maxStreamMB    = 50.0

	requestTimeout = 10 * time.Second
	// drainTime is how long events of the measured time may still arrive after it.
	drainTime = 5 * time.Second
)

// slotsPerSite is how many page paths each site cycles through. A path is
// reused only after slotsPerSite events of its site, which at the default rate
// is ten seconds, so a slower delivery than that would be misread.
const slotsPerSite = 40

var userAgents = []string{
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15",
	"Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0",
}

type site struct {
	id       int
	publicID string
	host     string
	next     atomic.Uint64
	sent     [slotsPerSite]atomic.Pointer[sentEvent] // the latest event per path
	accepted atomic.Int64                            // measured events the server accepted
}

type sentEvent struct {
	at       time.Time
	measured bool // sent in the measured time, so every stream must deliver it
}

type bench struct {
	base    string
	pid     int
	log     string
	cookies map[string]string
	client  *http.Client
	sites   []*site

	measuring atomic.Bool
	mu        sync.Mutex
	posts     []time.Duration
	frames    []time.Duration
	repeated  atomic.Int64
	skipped   atomic.Int64
	ending    atomic.Bool
	failed    atomic.Int64
	accepted  atomic.Int64
	open      atomic.Int64
}

func main() {
	b := &bench{}
	state := flag.String("state", "", "state file written by check.py bootstrap")
	flag.StringVar(&b.base, "base", "", "server base URL")
	flag.IntVar(&b.pid, "pid", 0, "server process ID; the run stops it with SIGTERM, whatever the result")
	flag.StringVar(&b.log, "log", "", "log of a server built with -tags realtimebench, for memory in use")
	streams := flag.Int("streams", 1000, "concurrent streams, one site each")
	siteCount := flag.Int("sites", 50, "sites")
	rate := flag.Int("rate", 200, "events per second over all sites")
	measure := flag.Duration("measure", 30*time.Second, "measured time with streams open")
	flag.Parse()
	err := b.run(*state, *siteCount, *streams, *rate, *measure)
	if stopErr := b.stopServer(); err == nil {
		err = stopErr
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "realtime bench:", err)
		os.Exit(1)
	}
}

// stopServer ends the server on every path out of the run, so run.sh never
// waits for a server that nobody stops.
func (b *bench) stopServer() error {
	if b.pid <= 0 || !b.ending.CompareAndSwap(false, true) {
		return nil
	}
	return syscall.Kill(b.pid, syscall.SIGTERM)
}

func (b *bench) run(state string, siteCount, streams, rate int, measure time.Duration) error {
	raw, err := os.ReadFile(state)
	if err != nil {
		return err
	}
	var login struct {
		Cookies map[string]string `json:"cookies"`
	}
	if err := json.Unmarshal(raw, &login); err != nil {
		return err
	}
	b.cookies = login.Cookies
	b.client = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64}}
	for i := range siteCount {
		if err := b.createSite(i); err != nil {
			return err
		}
	}
	fmt.Printf("machine: load %s\n", loadAverage())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var senders sync.WaitGroup
	senders.Go(func() { b.sendEvents(ctx, rate) })
	time.Sleep(8 * time.Second) // Fill caches and create sessions first.

	before, err := b.phase(10 * time.Second)
	if err != nil {
		return err
	}
	fmt.Printf("ingest only:  %s\n", before)

	streamCtx, closeStreams := context.WithCancel(context.Background())
	defer closeStreams()
	halfCtx, closeHalf := context.WithCancel(streamCtx)
	defer closeHalf()
	var readers sync.WaitGroup
	started := time.Now()
	limit := make(chan struct{}, 50)
	for i := range streams {
		limit <- struct{}{}
		streamContext := streamCtx
		if i >= (streams+1)/2 { // the last ones: Go only frees a block of stacks when all in it ended
			streamContext = halfCtx
		}
		readers.Go(func() { b.stream(streamContext, b.sites[i%len(b.sites)], func() { <-limit }) })
	}
	for b.open.Load()+b.failed.Load() < int64(streams) && time.Since(started) < 30*time.Second {
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Printf("streams open: %d of %d after %s\n", b.open.Load(), streams, time.Since(started).Round(time.Millisecond))
	if b.open.Load() != int64(streams) {
		return errors.New("not every stream opened")
	}
	time.Sleep(3 * time.Second)

	for _, site := range b.sites {
		site.accepted.Store(0)
	}
	sentBefore, droppedBefore := b.metric("realtime_frames_sent_total"), b.metric("realtime_frames_dropped_total")
	after, err := b.phase(measure)
	if err != nil {
		return err
	}
	sent, dropped := b.metric("realtime_frames_sent_total")-sentBefore, b.metric("realtime_frames_dropped_total")-droppedBefore
	fmt.Printf("with streams: %s\n", after)
	// Events of the last tick arrive after the measured time, so count by event,
	// not by when a frame arrived.
	time.Sleep(drainTime)
	expected := 0
	for i := range streams {
		expected += int(b.sites[i%len(b.sites)].accepted.Load())
	}
	b.mu.Lock()
	latencies := slices.Clone(b.frames)
	b.mu.Unlock()
	delivered := len(latencies)
	cores := after.cores - before.cores
	fmt.Printf("event to stream latency: %s\n", percentiles(latencies))
	fmt.Printf("deliveries: %d of %d expected, %d repeated, %d counted as skipped\n", delivered, expected, b.repeated.Load(), b.skipped.Load())
	fmt.Printf("frames: %.0f sent (%.0f/s), %.0f dropped\n", sent, sent/measure.Seconds(), dropped)
	fmt.Printf("cost of %d streams with one site each: %.2f CPU cores\n", streams, cores)
	fmt.Printf("machine: load %s\n", loadAverage())

	var failures []error
	check := func(ok bool, format string, args ...any) {
		if !ok {
			failures = append(failures, fmt.Errorf(format, args...))
		}
	}
	check(expected > 0 && delivered == expected, "%d deliveries, want %d", delivered, expected)
	check(b.repeated.Load() == 0, "%d events were delivered twice", b.repeated.Load())
	check(b.failed.Load() == 0, "%d requests failed", b.failed.Load())
	check(dropped == 0, "%.0f frames were dropped", dropped)
	check(quantile(latencies, 0.95) <= maxLatencyP95, "p95 latency %s is over %s", quantile(latencies, 0.95), maxLatencyP95)
	check(cores <= maxStreamCores, "%.2f CPU cores are over %.1f", cores, maxStreamCores)

	cancel()
	senders.Wait()
	time.Sleep(3 * time.Second) // Let the server write its queued events.
	all, err := b.memoryInUse()
	if err != nil {
		return errors.Join(append(failures, err)...)
	}
	closeHalf()
	want := float64((streams + 1) / 2)
	deadline := time.Now().Add(10 * time.Second)
	for b.metric("realtime_streams_open") != want && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	stillOpen := b.metric("realtime_streams_open")
	fmt.Printf("after closing half the clients the server reports %.0f open streams\n", stillOpen)
	check(stillOpen == want, "%.0f streams open after closing half, want %.0f", stillOpen, want)
	rest, err := b.memoryInUse()
	if err != nil {
		return errors.Join(append(failures, err)...)
	}
	perThousand := (all - rest) / float64(streams/2) * 1000
	fmt.Printf("memory in use: %.1f MB with %d streams, %.1f MB with %.0f: %.1f MB per 1,000 streams\n", all, streams, rest, want, perThousand)
	check(perThousand > 0 && perThousand <= maxStreamMB, "%.1f MB per 1,000 streams, want more than 0 and at most %.0f", perThousand, maxStreamMB)
	if b.pid > 0 {
		started = time.Now()
		if err := b.stopServer(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		ended := make(chan struct{})
		go func() { readers.Wait(); close(ended) }()
		select {
		case <-ended:
			fmt.Printf("SIGTERM ended the remaining streams in %s\n", time.Since(started).Round(time.Millisecond))
		case <-time.After(requestTimeout):
			check(false, "streams were still open %s after SIGTERM", requestTimeout)
		}
	}
	return errors.Join(failures...)
}

func (b *bench) request(ctx context.Context, method, path string, body []byte) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, method, b.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for name, value := range b.cookies {
		request.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	request.Header.Set("Origin", b.base)
	request.Header.Set("X-CSRF-Token", b.cookies["supermetry_csrf"])
	return request, nil
}

func (b *bench) createSite(index int) error {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	host := fmt.Sprintf("site-%d.example.test", index)
	body, err := json.Marshal(map[string]any{"name": host, "hosts": []string{host}, "timezone": "UTC"})
	if err != nil {
		return err
	}
	request, err := b.request(ctx, http.MethodPost, "/api/private/sites", body)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := b.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	var created struct {
		ID       int    `json:"id"`
		PublicID string `json:"public_id"`
	}
	if response.StatusCode != http.StatusCreated {
		return fmt.Errorf("create site: status %d: %s", response.StatusCode, answer)
	}
	if err := json.Unmarshal(answer, &created); err != nil || created.ID == 0 || created.PublicID == "" {
		return fmt.Errorf("create site: unexpected answer %s", answer)
	}
	b.sites = append(b.sites, &site{id: created.ID, publicID: created.PublicID, host: host})
	return nil
}

// sendEvents posts pageviews at a fixed rate, evenly over the sites, from about
// 2,300 synthetic visitors (documentation addresses times three browsers).
func (b *bench) sendEvents(ctx context.Context, rate int) {
	ticker := time.NewTicker(time.Second / time.Duration(rate))
	defer ticker.Stop()
	var inflight sync.WaitGroup
	defer inflight.Wait()
	networks := []string{"192.0.2.", "198.51.100.", "203.0.113."}
	for i := 0; ; i++ {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		target := b.sites[i%len(b.sites)]
		address := networks[rand.IntN(len(networks))] + strconv.Itoa(1+rand.IntN(254))
		agent := userAgents[rand.IntN(len(userAgents))]
		inflight.Go(func() { b.sendEvent(target, address, agent) })
	}
}

func (b *bench) sendEvent(target *site, address, agent string) {
	slot := target.next.Add(1) % slotsPerSite
	// Like the tracker, send the time of the event, which the server uses.
	event := &sentEvent{at: time.Now(), measured: b.measuring.Load()}
	body := fmt.Sprintf(`{"v":1,"ts":%d,"site":%q,"name":"pageview","url":"https://%s/load/%d","screen_width":1440}`, event.at.UnixMilli(), target.publicID, target.host, slot)
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+"/api/public/v1/events", strings.NewReader(body))
	if err != nil {
		panic(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", agent)
	request.Header.Set("X-Forwarded-For", address)
	target.sent[slot].Store(event)
	response, err := b.client.Do(request)
	if err != nil {
		b.failed.Add(1)
		return
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		b.failed.Add(1)
		return
	}
	b.accepted.Add(1)
	if event.measured {
		target.accepted.Add(1)
		b.mu.Lock()
		b.posts = append(b.posts, time.Since(event.at))
		b.mu.Unlock()
	}
}

func (b *bench) stream(ctx context.Context, target *site, opened func()) {
	request, err := b.request(ctx, http.MethodGet, fmt.Sprintf("/api/private/realtime/stream?site_id=%d", target.id), nil)
	if err != nil {
		panic(err)
	}
	response, err := b.client.Do(request)
	opened()
	if err != nil {
		b.failed.Add(1)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		b.failed.Add(1)
		return
	}
	b.open.Add(1)
	lines := bufio.NewScanner(response.Body)
	lines.Buffer(make([]byte, 4096), 1<<20)
	event, seen := "", make(map[*sentEvent]bool)
	for lines.Scan() {
		line := lines.Text()
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			event = name
		}
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || event != "event" {
			continue
		}
		received := time.Now()
		var frame struct {
			Items []struct {
				Page string `json:"page"`
			} `json:"items"`
			Skipped int64 `json:"skipped"`
		}
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			panic(err)
		}
		b.skipped.Add(frame.Skipped)
		latencies := make([]time.Duration, 0, len(frame.Items))
		for _, item := range frame.Items {
			slot, err := strconv.Atoi(strings.TrimPrefix(item.Page, "/load/"))
			if err != nil || slot < 0 || slot >= slotsPerSite {
				panic("unexpected page " + item.Page)
			}
			sent := target.sent[slot].Load()
			switch {
			case sent == nil || !sent.measured:
			case seen[sent]:
				b.repeated.Add(1)
			default:
				seen[sent] = true
				latencies = append(latencies, received.Sub(sent.at))
			}
		}
		b.mu.Lock()
		b.frames = append(b.frames, latencies...)
		b.mu.Unlock()
	}
}

type result struct {
	events  int64
	cores   float64
	rssMB   float64
	posts   []time.Duration
	failed  int64
	tickMax float64
	tickAvg float64
}

func (r result) String() string {
	return fmt.Sprintf("%d events accepted, %d failed; intake %s; server %.2f CPU cores, %.1f MB resident; tick avg %.1f ms, max %.1f ms",
		r.events, r.failed, percentiles(r.posts), r.cores, r.rssMB, r.tickAvg*1000, r.tickMax*1000)
}

// phase measures the server for the given time.
func (b *bench) phase(duration time.Duration) (result, error) {
	b.mu.Lock()
	b.posts, b.frames = nil, nil
	b.mu.Unlock()
	b.skipped.Store(0)
	accepted, failed := b.accepted.Load(), b.failed.Load()
	cpu, err := cpuSeconds(b.pid)
	if err != nil {
		return result{}, err
	}
	started := time.Now()
	b.measuring.Store(true)
	var r result
	var ticks int
	for time.Since(started) < duration {
		time.Sleep(time.Second)
		tick := b.metric("realtime_tick_seconds")
		r.tickAvg += tick
		r.tickMax = max(r.tickMax, tick)
		ticks++
	}
	b.measuring.Store(false)
	elapsed := time.Since(started).Seconds()
	spent, err := cpuSeconds(b.pid)
	if err != nil {
		return result{}, err
	}
	r.tickAvg /= float64(ticks)
	r.events, r.failed, r.cores = b.accepted.Load()-accepted, b.failed.Load()-failed, (spent-cpu)/elapsed
	b.mu.Lock()
	r.posts = slices.Clone(b.posts)
	b.mu.Unlock()
	r.rssMB, err = residentMB(b.pid)
	return r, err
}

var memoryLine = regexp.MustCompile(`bench memory: (\d+) heap bytes, (\d+) stack bytes\n`)

// memoryInUse makes the server collect garbage and returns the lowest of three
// readings in MB, since requests in progress only add to it.
func (b *bench) memoryInUse() (float64, error) {
	lowest := 0.0
	for i := range 3 {
		logged, err := os.Stat(b.log)
		if err != nil {
			return 0, err
		}
		if err := syscall.Kill(b.pid, syscall.SIGUSR1); err != nil {
			return 0, err
		}
		var match [][]byte
		for deadline := time.Now().Add(requestTimeout); match == nil; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				return 0, errors.New("the server reported no memory; build it with -tags realtimebench")
			}
			raw, err := os.ReadFile(b.log)
			if err != nil {
				return 0, err
			}
			match = memoryLine.FindSubmatch(raw[logged.Size():])
		}
		heap, _ := strconv.ParseFloat(string(match[1]), 64)
		stacks, _ := strconv.ParseFloat(string(match[2]), 64)
		if used := (heap + stacks) / 1e6; i == 0 || used < lowest {
			lowest = used
		}
		time.Sleep(200 * time.Millisecond)
	}
	return lowest, nil
}

func (b *bench) metric(name string) float64 {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, b.base+"/metrics", nil)
	if err != nil {
		return -1
	}
	response, err := b.client.Do(request)
	if err != nil {
		return -1
	}
	defer response.Body.Close()
	lines := bufio.NewScanner(response.Body)
	for lines.Scan() {
		if value, ok := strings.CutPrefix(lines.Text(), "supermetry_"+name+" "); ok {
			number, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return -1
			}
			return number
		}
	}
	return -1
}

func percentiles(values []time.Duration) string {
	if len(values) == 0 {
		return "no samples"
	}
	at := func(p float64) time.Duration { return quantile(values, p) }
	return fmt.Sprintf("p50 %s, p95 %s, p99 %s, max %s", at(0.5), at(0.95), at(0.99), at(1))
}

func quantile(values []time.Duration, p float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(values))
	return sorted[int(p*float64(len(sorted)-1))].Round(100 * time.Microsecond)
}

// cpuSeconds reads user plus system time; the kernel counts in 1/100 s.
func cpuSeconds(pid int) (float64, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(raw[bytes.LastIndexByte(raw, ')')+1:]))
	user, err1 := strconv.ParseFloat(fields[11], 64)
	system, err2 := strconv.ParseFloat(fields[12], 64)
	return (user + system) / 100, errors.Join(err1, err2)
}

func residentMB(pid int) (float64, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(raw)) {
		if value, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			kb, err := strconv.ParseFloat(strings.Fields(value)[0], 64)
			return kb / 1024, err
		}
	}
	return 0, errors.New("no VmRSS in process status")
}

func loadAverage() string {
	raw, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return "unknown"
	}
	return strings.Join(strings.Fields(string(raw))[:3], " ")
}
