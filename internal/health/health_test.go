package health_test

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"supermetry/internal/health"
)

func TestGeoIPSourceIsBoundedAndOneHot(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{name: "maxmind", source: "maxmind", want: "maxmind"},
		{name: "dbip", source: "dbip", want: "dbip"},
		{name: "invalid preserves current source", source: "other", want: "dbip"},
		{name: "empty preserves current source", source: "", want: "dbip"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			health.SetGeoIPSource("dbip")
			health.SetGeoIPSource(tt.source)

			if got := health.GeoIPSource(); got != tt.want {
				t.Fatalf("GeoIPSource() = %q, want %q", got, tt.want)
			}
			snapshot := health.Snapshot()
			wantMaxMind := float64(0)
			wantDBIP := float64(1)
			if tt.want == "maxmind" {
				wantMaxMind, wantDBIP = 1, 0
			}
			if got := snapshot[`geoip_source{source="maxmind"}`]; got != wantMaxMind {
				t.Errorf("maxmind source gauge = %v, want %v", got, wantMaxMind)
			}
			if got := snapshot[`geoip_source{source="dbip"}`]; got != wantDBIP {
				t.Errorf("dbip source gauge = %v, want %v", got, wantDBIP)
			}
		})
	}
}

func TestGeoIPMetricsPrometheusTextFormat(t *testing.T) {
	const lastSuccess = 1770000000
	beforeFailures := health.GeoIPUpdateFailures.Load()
	health.GeoIPUpdateLastSuccessUnix.Store(lastSuccess)
	health.GeoIPUpdateFailures.Add(2)
	health.SetGeoIPSource("maxmind")
	t.Cleanup(func() { health.SetGeoIPSource("dbip") })
	if got := health.Snapshot()["geoip_update_last_success_unix"]; got != lastSuccess {
		t.Fatalf("last success gauge = %v, want %v", got, lastSuccess)
	}

	var b bytes.Buffer
	health.WritePrometheus(&b)
	wantFailures := strconv.FormatUint(beforeFailures+2, 10)
	for _, want := range []string{
		"# TYPE supermetry_geoip_update_last_success_unix gauge",
		"supermetry_geoip_update_last_success_unix 1.77e+09",
		"# TYPE supermetry_geoip_update_failures_total counter",
		"supermetry_geoip_update_failures_total " + wantFailures,
		"# TYPE supermetry_geoip_source gauge",
		`supermetry_geoip_source{source="dbip"} 0`,
		`supermetry_geoip_source{source="maxmind"} 1`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in\n%s", want, b.String())
		}
	}
}

func TestDimensionDictionaryFillMetrics(t *testing.T) {
	health.SetDimensionDictionaryFill(0, 0.81)
	health.SetDimensionDictionaryFill(7, 0.96)
	t.Cleanup(func() {
		health.SetDimensionDictionaryFill(0, 0)
		health.SetDimensionDictionaryFill(7, 0)
	})

	snapshot := health.Snapshot()
	if got := snapshot[`dimension_dictionary_fill_ratio{kind="path"}`]; got != 0.81 {
		t.Fatalf("path fill ratio = %v, want 0.81", got)
	}
	if got := snapshot[`dimension_dictionary_fill_ratio{kind="event_name"}`]; got != 0.96 {
		t.Fatalf("event-name fill ratio = %v, want 0.96", got)
	}

	var output strings.Builder
	health.WritePrometheus(&output)
	for _, want := range []string{
		"# TYPE supermetry_dimension_dictionary_fill_ratio gauge",
		`supermetry_dimension_dictionary_fill_ratio{kind="path"} 0.81`,
		`supermetry_dimension_dictionary_fill_ratio{kind="event_name"} 0.96`,
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("Prometheus output missing %q:\n%s", want, output.String())
		}
	}
}

func TestPrometheusTextFormat(t *testing.T) {
	health.IngestAccepted.Add(3)
	health.IngestRevenueInvalid.Add(2)
	health.IngestPropsTruncated.Add(1)
	health.HeatmapInvalid.Add(1)
	health.HeatmapDropped.Add(2)
	health.BotsFiltered[1].Add(2)
	health.ExclusionsFiltered[health.ExclusionPath].Add(4)
	health.ExclusionsFiltered[health.ExclusionCountry].Add(5)
	var b bytes.Buffer
	health.WritePrometheus(&b)
	for _, want := range []string{
		"# TYPE supermetry_ingest_accepted_total counter",
		"supermetry_ingest_accepted_total 3",
		"# TYPE supermetry_ingest_revenue_invalid_total counter",
		"supermetry_ingest_revenue_invalid_total 2",
		"# TYPE supermetry_ingest_props_truncated_total counter",
		"supermetry_ingest_props_truncated_total 1",
		"# TYPE supermetry_heatmap_invalid_total counter",
		"# TYPE supermetry_heatmap_dropped_total counter",
		`supermetry_bots_filtered_total{reason="ua"} 2`,
		`supermetry_ingest_excluded_total{reason="path"} 4`,
		`supermetry_ingest_excluded_total{reason="country"} 5`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in\n%s", want, b.String())
		}
	}
}

func TestCollectionReliabilityCountersAreExported(t *testing.T) {
	metrics := []struct {
		name    string
		counter *health.Counter
		delta   uint64
	}{
		{name: "ingest_duplicates_total", counter: &health.IngestDuplicates, delta: 2},
		{name: "ingest_dedup_evicted_total", counter: &health.IngestDedupEvicted, delta: 3},
		{name: "ingest_late_dropped_total", counter: &health.IngestLateDropped, delta: 5},
		{name: "ingest_clock_skew_total", counter: &health.IngestClockSkew, delta: 7},
		{name: "app_ingest_queue_full_total", counter: &health.AppIngestQueueFull, delta: 2},
		{name: "app_ingest_write_failed_total", counter: &health.AppIngestWriteFailed, delta: 1},
		{name: "app_secret_missing_total", counter: &health.AppSecretMissing, delta: 1},
		{name: "app_body_queue_full_total", counter: &health.AppBodyQueueFull, delta: 1},
		{name: "app_body_write_failed_total", counter: &health.AppBodyWriteFailed, delta: 1},
		{name: "app_attachment_dropped_total", counter: &health.AppAttachmentDropped, delta: 1},
		{name: "span_queue_full_total", counter: &health.SpanQueueFull, delta: 3},
		{name: "span_rate_limited_total", counter: &health.SpanRateLimited, delta: 1},
		{name: "span_write_failed_total", counter: &health.SpanWriteFailed, delta: 1},
		{name: "span_no_partition_total", counter: &health.SpanNoPartition, delta: 1},
		{name: "log_queue_full_total", counter: &health.LogQueueFull, delta: 2},
		{name: "log_out_of_range_total", counter: &health.LogOutOfRange, delta: 1},
		{name: "log_write_failed_total", counter: &health.LogWriteFailed, delta: 1},
		{name: "log_attrs_dropped_total", counter: &health.LogAttrsDropped, delta: 1},
		{name: "log_quota_rejected_total", counter: &health.LogQuotaRejected, delta: 1},
		{name: "log_invalid_total", counter: &health.LogInvalid, delta: 1},
		{name: "metric_queue_full_total", counter: &health.MetricQueueFull, delta: 1},
		{name: "metric_write_failed_total", counter: &health.MetricWriteFailed, delta: 1},
		{name: "metric_no_partition_total", counter: &health.MetricNoPartition, delta: 1},
		{name: "metric_series_limit_total", counter: &health.MetricSeriesLimit, delta: 1},
		{name: "metric_unsupported_total", counter: &health.MetricUnsupported, delta: 1},
	}
	wants := make(map[string]uint64, len(metrics))
	for _, metric := range metrics {
		wants[metric.name] = metric.counter.Load() + metric.delta
		metric.counter.Add(metric.delta)
	}

	snapshot := health.Snapshot()
	for name, want := range wants {
		if got := snapshot[name]; got != float64(want) {
			t.Errorf("snapshot %s = %v, want %d", name, got, want)
		}
	}

	var b strings.Builder
	health.WritePrometheus(&b)
	for name, value := range wants {
		for _, want := range []string{
			"# TYPE supermetry_" + name + " counter",
			"supermetry_" + name + " " + strconv.FormatUint(value, 10),
		} {
			if !strings.Contains(b.String(), want) {
				t.Errorf("Prometheus output missing %q:\n%s", want, b.String())
			}
		}
	}
}

func TestDeliveryFailuresAreExported(t *testing.T) {
	before := health.AlertDeliveryFailures.Load()
	health.AlertDeliveryFailures.Add(2)

	snapshot := health.Snapshot()
	if got := snapshot["alert_delivery_failures_total"]; got != float64(before+2) {
		t.Fatalf("alert_delivery_failures_total = %v, want %d", got, before+2)
	}

	var b strings.Builder
	health.WritePrometheus(&b)
	if !strings.Contains(b.String(), "supermetry_alert_delivery_failures_total") {
		t.Fatalf("Prometheus output missing alert delivery failures:\n%s", b.String())
	}
}

func TestStorageUsageMetricsAreExported(t *testing.T) {
	beforeFailures := health.StorageUsageFailures.Load()
	health.StorageUsageLastSuccessUnix.Store(1_793_010_600)
	health.StorageUsageFailures.Add(2)
	health.StorageUsagePendingSources.Store(7)
	health.StorageUsageRunDurationSeconds.Store(1.25)
	health.StorageUsageRunActive.Store(1)
	beforeTimeouts := health.StorageUsageUnitTimeouts.Load()
	health.StorageUsageUnitTimeouts.Add(1)
	health.StorageUsageStuckAttempts.Store(4)

	snapshot := health.Snapshot()
	wants := map[string]float64{
		"storage_usage_last_success_unix":    1_793_010_600,
		"storage_usage_failures_total":       float64(beforeFailures + 2),
		"storage_usage_pending_sources":      7,
		"storage_usage_run_duration_seconds": 1.25,
		"storage_usage_run_active":           1,
		"storage_usage_unit_timeouts_total":  float64(beforeTimeouts + 1),
		"storage_usage_stuck_attempts":       4,
	}
	for key, want := range wants {
		if got := snapshot[key]; got != want {
			t.Errorf("Snapshot()[%q] = %v, want %v", key, got, want)
		}
	}

	var output strings.Builder
	health.WritePrometheus(&output)
	for _, name := range []string{
		"supermetry_storage_usage_last_success_unix",
		"supermetry_storage_usage_failures_total",
		"supermetry_storage_usage_pending_sources",
		"supermetry_storage_usage_run_duration_seconds",
		"supermetry_storage_usage_run_active",
		"supermetry_storage_usage_unit_timeouts_total",
		"supermetry_storage_usage_stuck_attempts",
	} {
		if !strings.Contains(output.String(), name) {
			t.Errorf("Prometheus output missing %q", name)
		}
	}
}

func TestProfilesSuppressedIsExported(t *testing.T) {
	snapshot := health.Snapshot()
	if _, ok := snapshot["ingest_profiles_suppressed_total"]; !ok {
		t.Fatal("snapshot missing ingest_profiles_suppressed_total")
	}

	var b strings.Builder
	health.WritePrometheus(&b)
	if !strings.Contains(b.String(), "# TYPE supermetry_ingest_profiles_suppressed_total counter") {
		t.Fatalf("Prometheus output missing suppressed profile counter:\n%s", b.String())
	}
}

func TestPrivacySignalDropsAreExportedSeparately(t *testing.T) {
	before := health.PrivacySignalsDropped.Load()
	health.PrivacySignalsDropped.Add(1)

	snapshot := health.Snapshot()
	if got := snapshot["ingest_privacy_dropped_total"]; got != float64(before+1) {
		t.Fatalf("privacy signal drop metric = %v, want %d", got, before+1)
	}
	var b strings.Builder
	health.WritePrometheus(&b)
	if !strings.Contains(b.String(), "supermetry_ingest_privacy_dropped_total ") {
		t.Fatalf("Prometheus output missing privacy signal drop counter:\n%s", b.String())
	}
}

func TestOriginRejectedIsExportedSeparately(t *testing.T) {
	before := health.IngestOriginRejected.Load()
	health.IngestOriginRejected.Add(1)

	snapshot := health.Snapshot()
	if got := snapshot["ingest_origin_rejected_total"]; got != float64(before+1) {
		t.Fatalf("origin rejection metric = %v, want %d", got, before+1)
	}
	var b strings.Builder
	health.WritePrometheus(&b)
	if !strings.Contains(b.String(), "supermetry_ingest_origin_rejected_total ") {
		t.Fatalf("Prometheus output missing origin rejection counter:\n%s", b.String())
	}
}

func TestIngestRateLimitReasonsAreExported(t *testing.T) {
	counters := []struct {
		reason  string
		counter *health.Counter
	}{
		{reason: "ip", counter: &health.IngestRateLimitedIP},
		{reason: "site", counter: &health.IngestRateLimitedSite},
		{reason: "global", counter: &health.IngestRateLimitedGlobal},
	}
	for _, item := range counters {
		before := item.counter.Load()
		item.counter.Add(1)
		key := `ingest_rate_limited_total{reason="` + item.reason + `"}`
		if got := health.Snapshot()[key]; got != float64(before+1) {
			t.Fatalf("%s = %v, want %d", key, got, before+1)
		}
	}
	var output strings.Builder
	health.WritePrometheus(&output)
	for _, reason := range []string{"ip", "site", "global"} {
		if !strings.Contains(output.String(), `supermetry_ingest_rate_limited_total{reason="`+reason+`"}`) {
			t.Fatalf("Prometheus output missing %s rate-limit counter:\n%s", reason, output.String())
		}
	}
}

func TestReplayDiskLowIsExported(t *testing.T) {
	health.ReplayDiskLow.Store(1)
	t.Cleanup(func() { health.ReplayDiskLow.Store(0) })
	if got := health.Snapshot()["replay_disk_low"]; got != 1 {
		t.Fatalf("replay_disk_low = %v, want 1", got)
	}
	var b strings.Builder
	health.WritePrometheus(&b)
	if !strings.Contains(b.String(), "supermetry_replay_disk_low 1") {
		t.Fatalf("Prometheus output missing replay disk guard:\n%s", b.String())
	}
}

// WritePrometheus names each family itself, so a new metric can be forgotten.
func TestEveryMetricIsExported(t *testing.T) {
	exceptions := map[string]string{}
	var b bytes.Buffer
	health.WritePrometheus(&b)
	for key := range health.Snapshot() {
		exported := strings.Contains(b.String(), "\nsupermetry_"+key+" ")
		if reason := exceptions[key]; exported == (reason != "") {
			t.Errorf("%s: exported = %v, exception %q", key, exported, reason)
		}
	}
}
