// Package health exposes process-local analytics health metrics.
package health

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Counter is a monotonically increasing metric.
type Counter struct {
	value atomic.Uint64
}

// Add increments the counter by delta.
func (c *Counter) Add(delta uint64) { c.value.Add(delta) }

// Load returns the current counter value.
func (c *Counter) Load() uint64 { return c.value.Load() }

// Gauge is a concurrently accessible floating-point metric.
type Gauge struct {
	bits atomic.Uint64
}

// ExclusionReason is a bounded label value for intentionally filtered traffic.
type ExclusionReason uint8

const (
	ExclusionNone ExclusionReason = iota
	ExclusionIP
	ExclusionPath
	ExclusionCountry
)

// Store replaces the current gauge value.
func (g *Gauge) Store(value float64) { g.bits.Store(math.Float64bits(value)) }

// Observe records the latest observed value.
func (g *Gauge) Observe(value float64) { g.Store(value) }

// Load returns the current gauge value.
func (g *Gauge) Load() float64 { return math.Float64frombits(g.bits.Load()) }

var (
	IngestAccepted           acceptedCounter
	WriterPoisonDropped      Counter
	WriterQueueFullDropped   Counter
	WriterShutdownAbandoned  Counter
	IngestInvalid            Counter
	IngestRevenueInvalid     Counter
	IngestPropsTruncated     Counter
	IngestProfilesSuppressed Counter
	IngestDropped            Counter
	IngestStalePings         Counter
	IngestDuplicates         Counter
	IngestDedupEvicted       Counter
	IngestLateDropped        Counter
	AppIngestQueueFull       Counter
	AppIngestWriteFailed     Counter
	AppSecretMissing         Counter
	AppBodyQueueFull         Counter
	AppBodyWriteFailed       Counter
	AppAttachmentDropped     Counter
	IngestClockSkew          Counter
	SpanQueueFull            Counter
	SpanRateLimited          Counter
	SpanWriteFailed          Counter
	SpanNoPartition          Counter
	LogQueueFull             Counter
	LogOutOfRange            Counter
	LogWriteFailed           Counter
	LogAttrsDropped          Counter
	LogQuotaRejected         Counter
	LogInvalid               Counter
	MetricQueueFull          Counter
	MetricWriteFailed        Counter
	MetricNoPartition        Counter
	MetricSeriesLimit        Counter
	MetricUnsupported        Counter
	IngestRateLimitedIP      Counter
	IngestRateLimitedSite    Counter
	IngestRateLimitedGlobal  Counter
	PrivacySignalsDropped    Counter
	IngestOriginRejected     Counter
	HeatmapInvalid           Counter
	HeatmapDropped           Counter
	ReplayDropped            Counter
	ReplayRejected           Counter
	ReplayNoSession          Counter
	ReplayBytes              Counter
	ReplayDiskLow            Gauge

	// BotsFiltered is indexed by enrich.BotReason. Index zero is the
	// unfiltered case and is intentionally not exported as a metric.
	BotsFiltered [5]Counter
	// ExclusionsFiltered is indexed by ExclusionReason. Index zero is unused.
	ExclusionsFiltered [4]Counter

	// Realtime stream metrics; RealtimeTickSeconds is the last tick that built
	// or sent anything.
	RealtimeStreamsOpen   Gauge
	RealtimeFramesSent    Counter
	RealtimeFramesDropped Counter
	RealtimeTickSeconds   Gauge

	WriterQueueDepth               queueDepth
	CopySeconds                    Gauge
	CloseLagSeconds                closeLag
	CloseDurationSeconds           Gauge
	GeoIPUpdateLastSuccessUnix     Gauge
	GeoIPUpdateFailures            Counter
	AlertDeliveryFailures          Counter
	StorageUsageLastSuccessUnix    Gauge
	StorageUsageFailures           Counter
	StorageUsagePendingSources     Gauge
	StorageUsageRunDurationSeconds Gauge
	StorageUsageRunActive          Gauge
	// StorageUsageUnitTimeouts counts work units that alone exhausted the job
	// budget. StorageUsageStuckAttempts is how many consecutive attempts the
	// same unit has failed; zero while the run makes progress.
	StorageUsageUnitTimeouts  Counter
	StorageUsageStuckAttempts Gauge

	QuerySeconds = newRouteHistogram()

	QueryCacheHits   Counter
	QueryCacheMisses Counter

	geoIPSource atomic.Uint32
)

const (
	geoIPSourceDBIP uint32 = iota
	geoIPSourceMaxMind
)

var botReasons = [...]string{"", "ua", "headless", "datacenter", "spam_referrer"}
var exclusionReasons = [...]string{"", "ip", "path", "country"}

var querySecondBuckets = [...]float64{
	0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25,
	0.5, 1, 2.5, 5, 10, 30,
}

// SetGeoIPSource records the active GeoIP database provider. Unsupported
// values leave the current provider unchanged.
func SetGeoIPSource(source string) {
	switch source {
	case "dbip":
		geoIPSource.Store(geoIPSourceDBIP)
	case "maxmind":
		geoIPSource.Store(geoIPSourceMaxMind)
	}
}

// GeoIPSource returns the active GeoIP database provider.
func GeoIPSource() string {
	if geoIPSource.Load() == geoIPSourceMaxMind {
		return "maxmind"
	}
	return "dbip"
}

type bucketHistogram struct {
	buckets [len(querySecondBuckets) + 1]atomic.Uint64
	count   atomic.Uint64
}

// RouteHistogram keeps a bounded fixed-bucket latency histogram for every
// query planner route. Snapshot reports the upper bound of its p95 bucket.
type RouteHistogram struct {
	routes sync.Map // map[string]*bucketHistogram
}

func newRouteHistogram() *RouteHistogram { return &RouteHistogram{} }

// Observe adds a query duration in seconds for route.
func (h *RouteHistogram) Observe(route string, seconds float64) {
	if h == nil || route == "" || math.IsNaN(seconds) || seconds < 0 {
		return
	}
	value, _ := h.routes.LoadOrStore(route, &bucketHistogram{})
	histogram := value.(*bucketHistogram)
	index := sort.SearchFloat64s(querySecondBuckets[:], seconds)
	histogram.buckets[index].Add(1)
	histogram.count.Add(1)
}

func (h *RouteHistogram) snapshot() map[string]float64 {
	result := make(map[string]float64)
	if h == nil {
		return result
	}
	h.routes.Range(func(key, value any) bool {
		histogram := value.(*bucketHistogram)
		count := histogram.count.Load()
		if count == 0 {
			return true
		}
		target := (count*95 + 99) / 100
		var cumulative uint64
		p95 := math.Inf(1)
		for i := range histogram.buckets {
			cumulative += histogram.buckets[i].Load()
			if cumulative >= target {
				if i < len(querySecondBuckets) {
					p95 = querySecondBuckets[i]
				}
				break
			}
		}
		result[key.(string)] = p95
		return true
	})
	return result
}

// Snapshot returns a consistent-enough point-in-time view of every metric.
// Individual values are loaded atomically; the map is independent of future
// updates.
func Snapshot() map[string]float64 {
	snapshot := map[string]float64{
		"ingest_accepted_total":                      float64(IngestAccepted.Load()),
		"ingest_invalid_total":                       float64(IngestInvalid.Load()),
		"ingest_revenue_invalid_total":               float64(IngestRevenueInvalid.Load()),
		"ingest_props_truncated_total":               float64(IngestPropsTruncated.Load()),
		"ingest_profiles_suppressed_total":           float64(IngestProfilesSuppressed.Load()),
		"ingest_dropped_total":                       float64(IngestDropped.Load()),
		"ingest_stale_pings_total":                   float64(IngestStalePings.Load()),
		"ingest_duplicates_total":                    float64(IngestDuplicates.Load()),
		"ingest_dedup_evicted_total":                 float64(IngestDedupEvicted.Load()),
		"ingest_late_dropped_total":                  float64(IngestLateDropped.Load()),
		"app_ingest_queue_full_total":                float64(AppIngestQueueFull.Load()),
		"app_ingest_write_failed_total":              float64(AppIngestWriteFailed.Load()),
		"app_secret_missing_total":                   float64(AppSecretMissing.Load()),
		"app_body_queue_full_total":                  float64(AppBodyQueueFull.Load()),
		"app_body_write_failed_total":                float64(AppBodyWriteFailed.Load()),
		"app_attachment_dropped_total":               float64(AppAttachmentDropped.Load()),
		"span_queue_full_total":                      float64(SpanQueueFull.Load()),
		"span_rate_limited_total":                    float64(SpanRateLimited.Load()),
		"span_write_failed_total":                    float64(SpanWriteFailed.Load()),
		"span_no_partition_total":                    float64(SpanNoPartition.Load()),
		"log_queue_full_total":                       float64(LogQueueFull.Load()),
		"log_out_of_range_total":                     float64(LogOutOfRange.Load()),
		"log_write_failed_total":                     float64(LogWriteFailed.Load()),
		"log_attrs_dropped_total":                    float64(LogAttrsDropped.Load()),
		"log_quota_rejected_total":                   float64(LogQuotaRejected.Load()),
		"log_invalid_total":                          float64(LogInvalid.Load()),
		"metric_queue_full_total":                    float64(MetricQueueFull.Load()),
		"metric_write_failed_total":                  float64(MetricWriteFailed.Load()),
		"metric_no_partition_total":                  float64(MetricNoPartition.Load()),
		"metric_series_limit_total":                  float64(MetricSeriesLimit.Load()),
		"metric_unsupported_total":                   float64(MetricUnsupported.Load()),
		"ingest_clock_skew_total":                    float64(IngestClockSkew.Load()),
		`ingest_rate_limited_total{reason="ip"}`:     float64(IngestRateLimitedIP.Load()),
		`ingest_rate_limited_total{reason="site"}`:   float64(IngestRateLimitedSite.Load()),
		`ingest_rate_limited_total{reason="global"}`: float64(IngestRateLimitedGlobal.Load()),
		"heatmap_invalid_total":                      float64(HeatmapInvalid.Load()),
		"heatmap_dropped_total":                      float64(HeatmapDropped.Load()),
		"replay_dropped_total":                       float64(ReplayDropped.Load()),
		"replay_rejected_total":                      float64(ReplayRejected.Load()),
		"replay_no_session_total":                    float64(ReplayNoSession.Load()),
		"replay_bytes_total":                         float64(ReplayBytes.Load()),
		"replay_disk_low":                            ReplayDiskLow.Load(),
		"ingest_privacy_dropped_total":               float64(PrivacySignalsDropped.Load()),
		"ingest_origin_rejected_total":               float64(IngestOriginRejected.Load()),
		"realtime_streams_open":                      RealtimeStreamsOpen.Load(),
		"realtime_frames_sent_total":                 float64(RealtimeFramesSent.Load()),
		"realtime_frames_dropped_total":              float64(RealtimeFramesDropped.Load()),
		"realtime_tick_seconds":                      RealtimeTickSeconds.Load(),
		"writer_queue_depth":                         WriterQueueDepth.Load(),
		"writer_blocked":                             writerBlocked(),
		"writer_poison_dropped_total":                float64(WriterPoisonDropped.Load()),
		"writer_queue_full_dropped_total":            float64(WriterQueueFullDropped.Load()),
		"writer_shutdown_abandoned_total":            float64(WriterShutdownAbandoned.Load()),
		"copy_seconds":                               CopySeconds.Load(),
		"close_lag_seconds":                          CloseLagSeconds.Load(),
		"close_duration_seconds":                     CloseDurationSeconds.Load(),
		"geoip_update_last_success_unix":             GeoIPUpdateLastSuccessUnix.Load(),
		"geoip_update_failures_total":                float64(GeoIPUpdateFailures.Load()),
		"alert_delivery_failures_total":              float64(AlertDeliveryFailures.Load()),
		"storage_usage_last_success_unix":            StorageUsageLastSuccessUnix.Load(),
		"storage_usage_failures_total":               float64(StorageUsageFailures.Load()),
		"storage_usage_pending_sources":              StorageUsagePendingSources.Load(),
		"storage_usage_run_duration_seconds":         StorageUsageRunDurationSeconds.Load(),
		"storage_usage_run_active":                   StorageUsageRunActive.Load(),
		"storage_usage_unit_timeouts_total":          float64(StorageUsageUnitTimeouts.Load()),
		"storage_usage_stuck_attempts":               StorageUsageStuckAttempts.Load(),
		"query_cache_hit_ratio":                      cacheHitRatio(),
	}
	snapshot[`geoip_source{source="dbip"}`] = 0
	snapshot[`geoip_source{source="maxmind"}`] = 0
	snapshot[fmt.Sprintf(`geoip_source{source=%q}`, GeoIPSource())] = 1
	for reason := 1; reason < len(BotsFiltered); reason++ {
		snapshot[fmt.Sprintf(`bots_filtered_total{reason=%q}`, botReasons[reason])] = float64(BotsFiltered[reason].Load())
	}
	for reason := 1; reason < len(ExclusionsFiltered); reason++ {
		snapshot[fmt.Sprintf(`ingest_excluded_total{reason=%q}`, exclusionReasons[reason])] = float64(ExclusionsFiltered[reason].Load())
	}
	for route, p95 := range QuerySeconds.snapshot() {
		snapshot[fmt.Sprintf(`query_seconds{route=%q}`, escapeLabel(route))] = p95
	}
	addDimensionDictionaryFill(snapshot)
	return snapshot
}

func cacheHitRatio() float64 {
	hits := QueryCacheHits.Load()
	total := hits + QueryCacheMisses.Load()
	if total == 0 {
		return 0
	}
	return float64(hits) / float64(total)
}

// WritePrometheus writes metrics in the Prometheus text exposition format.
func WritePrometheus(w io.Writer) {
	snapshot := Snapshot()
	writeFamily(w, snapshot, "ingest_accepted_total", "counter")
	writeFamily(w, snapshot, "ingest_invalid_total", "counter")
	writeFamily(w, snapshot, "ingest_revenue_invalid_total", "counter")
	writeFamily(w, snapshot, "ingest_props_truncated_total", "counter")
	writeFamily(w, snapshot, "ingest_profiles_suppressed_total", "counter")
	writeFamily(w, snapshot, "ingest_dropped_total", "counter")
	writeFamily(w, snapshot, "ingest_stale_pings_total", "counter")
	writeFamily(w, snapshot, "ingest_duplicates_total", "counter")
	writeFamily(w, snapshot, "ingest_dedup_evicted_total", "counter")
	writeFamily(w, snapshot, "ingest_late_dropped_total", "counter")
	writeFamily(w, snapshot, "app_ingest_queue_full_total", "counter")
	writeFamily(w, snapshot, "app_ingest_write_failed_total", "counter")
	writeFamily(w, snapshot, "app_secret_missing_total", "counter")
	writeFamily(w, snapshot, "app_body_queue_full_total", "counter")
	writeFamily(w, snapshot, "app_body_write_failed_total", "counter")
	writeFamily(w, snapshot, "app_attachment_dropped_total", "counter")
	writeFamily(w, snapshot, "span_queue_full_total", "counter")
	writeFamily(w, snapshot, "span_rate_limited_total", "counter")
	writeFamily(w, snapshot, "span_write_failed_total", "counter")
	writeFamily(w, snapshot, "span_no_partition_total", "counter")
	writeFamily(w, snapshot, "log_queue_full_total", "counter")
	writeFamily(w, snapshot, "log_out_of_range_total", "counter")
	writeFamily(w, snapshot, "log_write_failed_total", "counter")
	writeFamily(w, snapshot, "log_attrs_dropped_total", "counter")
	writeFamily(w, snapshot, "log_quota_rejected_total", "counter")
	writeFamily(w, snapshot, "log_invalid_total", "counter")
	writeFamily(w, snapshot, "metric_queue_full_total", "counter")
	writeFamily(w, snapshot, "metric_write_failed_total", "counter")
	writeFamily(w, snapshot, "metric_no_partition_total", "counter")
	writeFamily(w, snapshot, "metric_series_limit_total", "counter")
	writeFamily(w, snapshot, "metric_unsupported_total", "counter")
	writeFamily(w, snapshot, "ingest_clock_skew_total", "counter")
	writeFamily(w, snapshot, "ingest_rate_limited_total", "counter")
	writeFamily(w, snapshot, "ingest_privacy_dropped_total", "counter")
	writeFamily(w, snapshot, "ingest_origin_rejected_total", "counter")
	writeFamily(w, snapshot, "dimension_dictionary_fill_ratio", "gauge")
	writeFamily(w, snapshot, "heatmap_invalid_total", "counter")
	writeFamily(w, snapshot, "heatmap_dropped_total", "counter")
	writeFamily(w, snapshot, "replay_dropped_total", "counter")
	writeFamily(w, snapshot, "replay_rejected_total", "counter")
	writeFamily(w, snapshot, "replay_no_session_total", "counter")
	writeFamily(w, snapshot, "replay_bytes_total", "counter")
	writeFamily(w, snapshot, "replay_disk_low", "gauge")
	writeFamily(w, snapshot, "bots_filtered_total", "counter")
	writeFamily(w, snapshot, "ingest_excluded_total", "counter")
	writeFamily(w, snapshot, "realtime_streams_open", "gauge")
	writeFamily(w, snapshot, "realtime_frames_sent_total", "counter")
	writeFamily(w, snapshot, "realtime_frames_dropped_total", "counter")
	writeFamily(w, snapshot, "realtime_tick_seconds", "gauge")
	writeFamily(w, snapshot, "writer_queue_depth", "gauge")
	writeFamily(w, snapshot, "writer_blocked", "gauge")
	writeFamily(w, snapshot, "writer_poison_dropped_total", "counter")
	writeFamily(w, snapshot, "writer_queue_full_dropped_total", "counter")
	writeFamily(w, snapshot, "writer_shutdown_abandoned_total", "counter")
	writeFamily(w, snapshot, "copy_seconds", "gauge")
	writeFamily(w, snapshot, "close_lag_seconds", "gauge")
	writeFamily(w, snapshot, "close_duration_seconds", "gauge")
	writeFamily(w, snapshot, "geoip_update_last_success_unix", "gauge")
	writeFamily(w, snapshot, "geoip_update_failures_total", "counter")
	writeFamily(w, snapshot, "alert_delivery_failures_total", "counter")
	writeFamily(w, snapshot, "storage_usage_last_success_unix", "gauge")
	writeFamily(w, snapshot, "storage_usage_failures_total", "counter")
	writeFamily(w, snapshot, "storage_usage_pending_sources", "gauge")
	writeFamily(w, snapshot, "storage_usage_run_duration_seconds", "gauge")
	writeFamily(w, snapshot, "storage_usage_run_active", "gauge")
	writeFamily(w, snapshot, "storage_usage_unit_timeouts_total", "counter")
	writeFamily(w, snapshot, "storage_usage_stuck_attempts", "gauge")
	writeFamily(w, snapshot, "geoip_source", "gauge")
	writeFamily(w, snapshot, "query_seconds", "gauge")
	writeFamily(w, snapshot, "query_cache_hit_ratio", "gauge")
}

func writeFamily(w io.Writer, snapshot map[string]float64, name, metricType string) {
	_, _ = fmt.Fprintf(w, "# TYPE supermetry_%s %s\n", name, metricType)
	keys := make([]string, 0)
	for key := range snapshot {
		if key == name || strings.HasPrefix(key, name+"{") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		_, _ = fmt.Fprintf(w, "supermetry_%s %s\n", key, strconv.FormatFloat(snapshot[key], 'g', -1, 64))
	}
}

func escapeLabel(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, "\n", `\n`)
	return strings.ReplaceAll(value, `"`, `\"`)
}
