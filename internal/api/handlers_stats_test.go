package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/config"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/dropstats"
	"supermetry/internal/health"
	"supermetry/internal/ingest"
	"supermetry/internal/privacy"
	analyticsquery "supermetry/internal/query"
	"supermetry/internal/realtime"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

type queryFunc struct {
	query  func(api.QueryRequest) (api.QueryResponse, error)
	funnel func(api.FunnelRequest) (api.FunnelResponse, error)
}

type dropStatsReaderStub struct {
	requested []dropstats.SiteDay
	rows      []dropstats.SiteSummary
}

func (s *dropStatsReaderStub) Read(_ context.Context, requested []dropstats.SiteDay) ([]dropstats.SiteSummary, error) {
	s.requested = append([]dropstats.SiteDay(nil), requested...)
	return s.rows, nil
}

func (q queryFunc) Query(_ context.Context, request api.QueryRequest) (api.QueryResponse, error) {
	return q.query(request)
}

func (q queryFunc) Funnel(_ context.Context, request api.FunnelRequest) (api.FunnelResponse, error) {
	if q.funnel != nil {
		return q.funnel(request)
	}
	return api.FunnelResponse{}, nil
}

func TestFunnelResponseKeepsDeprecatedVisitorsAlias(t *testing.T) {
	router := statsTestRouter(queryFunc{
		query: func(api.QueryRequest) (api.QueryResponse, error) { return emptyQueryResponse(), nil },
		funnel: func(api.FunnelRequest) (api.FunnelResponse, error) {
			return api.FunnelResponse{
				CountBy: api.FunnelResponseCountBySessions,
				Steps:   []api.FunnelStepResult{{Step: 1, Count: 7, Visitors: 7, Conversion: 100}},
			}, nil
		},
	}, nil)
	request := httptest.NewRequest(http.MethodPost, "/api/public/v1/funnels/query", strings.NewReader(`{"site_id":1,"date_range":{"from":"2026-10-01","to":"2026-10-01"},"steps":[{"type":"page","match":"exact","value":"/"},{"type":"event","match":"exact","value":"signup"}]}`))
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body struct {
		Steps []map[string]any `json:"steps"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Steps) != 1 || body.Steps[0]["count"] != float64(7) || body.Steps[0]["visitors"] != float64(7) {
		t.Fatalf("steps=%v, want equal count and visitors", body.Steps)
	}
}

func TestStatsGETTranslatesParametersToQuery(t *testing.T) {
	var got api.QueryRequest
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		got = request
		return emptyQueryResponse(), nil
	}}, nil)
	request := httptest.NewRequest(http.MethodGet,
		"/api/public/v1/stats/summary?site_id=1&period=custom&date_from=2026-09-01&date_to=2026-09-30"+
			"&metrics=visitors,pageviews&filter=country:is:US,CA&filter=prop%3Aplan:is_not:free"+
			"&compare=previous_period&timezone=Asia%2FKolkata", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if got.SiteId != 1 || got.DateRange == nil || got.DateRange.From.Format("2006-01-02") != "2026-09-01" || got.DateRange.To.Format("2006-01-02") != "2026-09-30" {
		t.Fatalf("date request = %+v", got)
	}
	if got.Period != nil || got.Timezone == nil || *got.Timezone != "Asia/Kolkata" {
		t.Fatalf("period/timezone = %+v/%v", got.Period, got.Timezone)
	}
	if fmt.Sprint(got.Metrics) != "[visitors pageviews]" {
		t.Fatalf("metrics = %v", got.Metrics)
	}
	if got.Filters == nil || len(*got.Filters) != 2 || (*got.Filters)[0].Dimension != "country" || fmt.Sprint((*got.Filters)[0].Values) != "[US CA]" || (*got.Filters)[1].Dimension != "prop:plan" {
		t.Fatalf("filters = %+v", got.Filters)
	}
	if got.Compare == nil || *got.Compare != api.PreviousPeriod {
		t.Fatalf("compare = %v", got.Compare)
	}
}

func TestStatsBreakdownAcceptsTrafficGridDimensionsForThirtyDays(t *testing.T) {
	var got api.QueryRequest
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		got = request
		return emptyQueryResponse(), nil
	}}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/breakdown?site_id=1&period=30d&dimension=weekday,hour_of_day&metrics=visitors,pageviews&limit=168", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if got.Dimensions == nil || !reflect.DeepEqual(*got.Dimensions, []string{"weekday", "hour_of_day"}) {
		t.Fatalf("dimensions=%v", got.Dimensions)
	}
	if got.Limit == nil || *got.Limit != 168 {
		t.Fatalf("limit=%v", got.Limit)
	}
	hourlyRequest := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/timeseries?site_id=1&period=30d&interval=hour", nil)
	hourlyRequest.Header.Set("Authorization", "Bearer test-key")
	hourlyResponse := httptest.NewRecorder()
	router.ServeHTTP(hourlyResponse, hourlyRequest)
	if hourlyResponse.Code != http.StatusOK {
		t.Fatalf("hourly status=%d body=%s", hourlyResponse.Code, hourlyResponse.Body.String())
	}
	if got.Dimensions == nil || !reflect.DeepEqual(*got.Dimensions, []string{"hour"}) {
		t.Fatalf("hourly dimensions=%v", got.Dimensions)
	}
}

func TestStatsBreakdownAcceptsRepeatedCommaSeparatedAndMixedDimensions(t *testing.T) {
	pool, router := trafficStatsTestRouter(t)
	_ = pool
	const prefix = "/api/private/stats/breakdown?site_id=1&timezone=America%2FNew_York&metrics=visitors&period=custom&date_from=2026-10-10&date_to=2026-10-10&"
	tests := []struct {
		name       string
		dimensions string
		want       []string
	}{
		{name: "comma separated", dimensions: "dimension=weekday,hour_of_day&limit=168", want: []string{"weekday", "hour_of_day"}},
		{name: "repeated exact web request", dimensions: "dimension=weekday&dimension=hour_of_day&limit=168", want: []string{"weekday", "hour_of_day"}},
		{name: "mixed", dimensions: "dimension=weekday,%20hour_of_day&dimension=country&limit=168", want: []string{"weekday", "hour_of_day", "country"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, prefix+tt.dimensions, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			var body api.QueryResponse
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if len(body.Rows) != 1 {
				t.Fatalf("rows=%v, want one traffic row", body.Rows)
			}
			for _, dimension := range tt.want {
				if _, ok := body.Rows[0][dimension]; !ok {
					t.Errorf("row=%v, missing dimension %q", body.Rows[0], dimension)
				}
			}
			if !reflect.DeepEqual(body.Columns[:len(tt.want)], tt.want) {
				t.Errorf("columns=%v, want dimensions in order %v", body.Columns, tt.want)
			}
		})
	}
}

func TestStatsBreakdownRejectsEmptyAndDuplicateDimensions(t *testing.T) {
	_, router := trafficStatsTestRouter(t)
	const prefix = "/api/private/stats/breakdown?site_id=1&timezone=America%2FNew_York&metrics=visitors&period=custom&date_from=2026-10-10&date_to=2026-10-10&"
	tests := []struct {
		name       string
		dimensions string
		want       string
	}{
		{name: "empty repeated value", dimensions: "dimension=weekday&dimension=", want: "dimension must not contain empty values"},
		{name: "duplicate across forms", dimensions: "dimension=weekday,hour_of_day&dimension=weekday", want: "dimension must not contain duplicates"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, prefix+tt.dimensions, nil))
			assertRecorderProblem(t, response, http.StatusBadRequest)
			if !strings.Contains(response.Body.String(), tt.want) {
				t.Fatalf("body=%s, want %q", response.Body.String(), tt.want)
			}
		})
	}
}

func trafficStatsTestRouter(t *testing.T) (*pgxpool.Pool, http.Handler) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, from, from.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,country,pageviews)
values (1,0,1,101,'2026-10-10 18:20Z','2026-10-10 18:20Z','2026-10-10','US',3)`); err != nil {
		t.Fatal(err)
	}
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	registry := orgSites{1: {ID: 1, OrgID: 7, PublicID: "traffic-http", TZ: newYork, Retention: db.RetForever}}
	engine := analyticsquery.NewEngine(pool, nil, registry)
	engine.SetTrackingMode(privacy.Identified)
	return pool, identifiedRouter(api.Deps{
		Query: engine,
		PrivateAuth: principalAuth{principal: api.Principal{
			OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1},
		}},
		Sites: registry,
		Now:   func() time.Time { return time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC) },
	})
}

func TestStatsBreakdownReturnsTrafficRetentionErrorAsProblem(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(api.QueryRequest) (api.QueryResponse, error) {
		return api.QueryResponse{}, &api.QueryInputError{Detail: "Traffic breakdowns are available only within the site's 30-day raw retention window"}
	}}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/breakdown?site_id=1&period=30d&dimension=weekday,hour_of_day", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	assertRecorderProblem(t, response, http.StatusBadRequest)
	if !strings.Contains(response.Body.String(), "30-day raw retention window") {
		t.Fatalf("body=%s", response.Body.String())
	}
}

func TestStatsGETDecodesSerializedFilterComponentsAfterSplitting(t *testing.T) {
	var got api.QueryRequest
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		got = request
		return emptyQueryResponse(), nil
	}}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/timeseries?site_id=1&period=7d&filter=page:is:%252Fdocs%252Capi%2520guide", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if got.Filters == nil || len(*got.Filters) != 1 || fmt.Sprint((*got.Filters)[0].Values) != "[/docs,api guide]" {
		t.Fatalf("filters=%+v", got.Filters)
	}
}

func TestStatsGETPreservesPlusAndBarePercentFilterValues(t *testing.T) {
	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "c plus plus path", path: "/api/public/v1/stats/timeseries?site_id=1&period=7d&filter=page:is:%2Fc%2B%2B", want: "/c++"},
		{name: "literal percent", path: "/api/public/v1/stats/timeseries?site_id=1&period=7d&filter=page:is:50%25", want: "50%"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got api.QueryRequest
			router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
				got = request
				return emptyQueryResponse(), nil
			}}, nil)
			request := httptest.NewRequest(http.MethodGet, tt.path, nil)
			request.Header.Set("Authorization", "Bearer test-key")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			if got.Filters == nil || len(*got.Filters) != 1 || len((*got.Filters)[0].Values) != 1 || (*got.Filters)[0].Values[0] != tt.want {
				t.Fatalf("filters=%+v, want %q", got.Filters, tt.want)
			}
		})
	}
}

func TestStatsGETRejectsInvalidParametersAsProblems(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(api.QueryRequest) (api.QueryResponse, error) {
		t.Fatal("query service called for invalid request")
		return api.QueryResponse{}, nil
	}}, nil)
	tests := []struct {
		name string
		path string
	}{
		{name: "custom period needs dates", path: "/api/public/v1/stats/summary?site_id=1&period=custom"},
		{name: "date is strict ISO", path: "/api/public/v1/stats/summary?site_id=1&period=custom&date_from=09-01-2026&date_to=2026-09-30"},
		{name: "metrics are known", path: "/api/public/v1/stats/summary?site_id=1&period=7d&metrics=visitors,money"},
		{name: "at most ten filters", path: "/api/public/v1/stats/summary?site_id=1&period=7d&" + strings.Repeat("filter=country:is:US&", 11)},
		{name: "filter operator is known", path: "/api/public/v1/stats/summary?site_id=1&period=7d&filter=country:matches:US"},
		{name: "compare is known", path: "/api/public/v1/stats/summary?site_id=1&period=7d&compare=year"},
		{name: "breakdown limit is bounded", path: "/api/public/v1/stats/breakdown?site_id=1&period=7d&dimension=page&limit=1001"},
		{name: "all limit needs CSV", path: "/api/public/v1/stats/breakdown?site_id=1&period=7d&dimension=page&limit=all"},
		{name: "hour is at most thirty days", path: "/api/public/v1/stats/timeseries?site_id=1&period=91d&interval=hour"},
		{name: "format is known", path: "/api/public/v1/stats/summary?site_id=1&period=7d&format=xml"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, tt.path, nil)
			request.Header.Set("Authorization", "Bearer test-key")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			assertRecorderProblem(t, response, http.StatusBadRequest)
		})
	}
}

func TestUnknownPublicAPIRouteReturnsProblem(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(api.QueryRequest) (api.QueryResponse, error) { return emptyQueryResponse(), nil }}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/not-a-route", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	assertRecorderProblem(t, response, http.StatusNotFound)
}

func TestStatsTimeseriesOrdersAndZeroFillsDays(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		if request.Dimensions == nil || fmt.Sprint(*request.Dimensions) != "[time]" {
			t.Fatalf("dimensions = %v", request.Dimensions)
		}
		return api.QueryResponse{
			Columns: []string{"time", "visitors"},
			Rows: []map[string]any{
				{"time": "2026-10-03", "visitors": float64(3)},
				{"time": "2026-10-01", "visitors": float64(1)},
			},
			Totals: map[string]float64{"visitors": 4},
			Meta:   api.QueryMeta{SourcesUsed: []string{"rollup"}},
		}, nil
	}}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/timeseries?site_id=1&period=custom&date_from=2026-10-01&date_to=2026-10-03&interval=day&metrics=visitors", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body api.QueryResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Rows) != 3 || body.Rows[0]["time"] != "2026-10-01" || body.Rows[1]["time"] != "2026-10-02" || body.Rows[1]["visitors"] != float64(0) || body.Rows[2]["time"] != "2026-10-03" {
		t.Fatalf("rows = %#v", body.Rows)
	}
}

func TestStatsTimeseriesForwardsImportedDataPreference(t *testing.T) {
	var got api.QueryRequest
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		got = request
		return emptyQueryResponse(), nil
	}}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/timeseries?site_id=1&period=7d&include_imported=false", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if got.IncludeImported == nil || *got.IncludeImported {
		t.Fatalf("include_imported=%v, want false", got.IncludeImported)
	}
}

func TestStatsTimeseriesReadsEveryCursorPageBeforeZeroFill(t *testing.T) {
	calls := 0
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		calls++
		if request.Limit == nil || *request.Limit != 1000 {
			t.Fatalf("limit=%v", request.Limit)
		}
		response := api.QueryResponse{Columns: []string{"time", "visitors"}, Totals: map[string]float64{"visitors": 3}, Meta: api.QueryMeta{}}
		if calls == 1 {
			next := "next"
			response.Rows = []map[string]any{{"time": "2026-10-01", "visitors": float64(1)}}
			response.NextCursor = &next
		} else {
			if value(request.Cursor) != "next" {
				t.Fatalf("cursor=%q", value(request.Cursor))
			}
			response.Rows = []map[string]any{{"time": "2026-10-02", "visitors": float64(2)}}
		}
		return response, nil
	}}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/timeseries?site_id=1&period=custom&date_from=2026-10-01&date_to=2026-10-02&metrics=visitors", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || calls != 2 || !strings.Contains(response.Body.String(), `"time":"2026-10-02","visitors":2`) {
		t.Fatalf("status=%d calls=%d body=%s", response.Code, calls, response.Body.String())
	}
}

func TestStatsTimeseriesIntervals(t *testing.T) {
	tests := []struct {
		name       string
		interval   string
		from       string
		to         string
		columns    []string
		rows       []map[string]any
		wantTimes  []string
		wantValues []float64
		wantDim    string
	}{
		{
			name: "week aggregates and zero fills ISO weeks", interval: "week", from: "2026-09-29", to: "2026-10-14",
			columns: []string{"time", "visitors"}, rows: []map[string]any{{"time": "2026-09-30", "visitors": float64(2)}, {"time": "2026-10-02", "visitors": float64(3)}, {"time": "2026-10-13", "visitors": float64(4)}},
			wantTimes: []string{"2026-09-28", "2026-10-05", "2026-10-12"}, wantValues: []float64{5, 0, 4}, wantDim: "time",
		},
		{
			name: "month aggregates and zero fills months", interval: "month", from: "2026-01-15", to: "2026-03-02",
			columns: []string{"time", "visitors"}, rows: []map[string]any{{"time": "2026-01-20", "visitors": float64(7)}, {"time": "2026-03-01", "visitors": float64(2)}},
			wantTimes: []string{"2026-01-01", "2026-02-01", "2026-03-01"}, wantValues: []float64{7, 0, 2}, wantDim: "time",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
				if request.Dimensions == nil || len(*request.Dimensions) != 1 || (*request.Dimensions)[0] != tt.wantDim {
					t.Fatalf("dimensions=%v want %q", request.Dimensions, tt.wantDim)
				}
				return api.QueryResponse{Columns: tt.columns, Rows: tt.rows, Totals: map[string]float64{}, Meta: api.QueryMeta{}}, nil
			}}, nil)
			path := fmt.Sprintf("/api/public/v1/stats/timeseries?site_id=1&period=custom&date_from=%s&date_to=%s&interval=%s&metrics=visitors", tt.from, tt.to, tt.interval)
			request := httptest.NewRequest(http.MethodGet, path, nil)
			request.Header.Set("Authorization", "Bearer test-key")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			var body api.QueryResponse
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if len(body.Rows) != len(tt.wantTimes) {
				t.Fatalf("rows=%#v", body.Rows)
			}
			for index, row := range body.Rows {
				if row["time"] != tt.wantTimes[index] || row["visitors"] != tt.wantValues[index] {
					t.Fatalf("row %d=%#v want time=%q visitors=%v", index, row, tt.wantTimes[index], tt.wantValues[index])
				}
			}
		})
	}
}

func TestStatsTimeseriesHourUsesEngineDimensionAndZeroFills(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		if request.Dimensions == nil || fmt.Sprint(*request.Dimensions) != "[hour]" {
			t.Fatalf("dimensions=%v", request.Dimensions)
		}
		return api.QueryResponse{
			Columns: []string{"hour", "visitors"},
			Rows:    []map[string]any{{"hour": "2026-10-08T10:00:00", "visitors": float64(2)}},
			Totals:  map[string]float64{"visitors": 2}, Meta: api.QueryMeta{},
		}, nil
	}}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/timeseries?site_id=1&period=custom&date_from=2026-10-08&date_to=2026-10-08&interval=hour&metrics=visitors", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body api.QueryResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(body.Columns) != "[time visitors]" || len(body.Rows) != 24 {
		t.Fatalf("columns=%v rows=%d", body.Columns, len(body.Rows))
	}
	if body.Rows[0]["time"] != "2026-10-08T00:00:00" || body.Rows[0]["visitors"] != float64(0) || body.Rows[10]["time"] != "2026-10-08T10:00:00" || body.Rows[10]["visitors"] != float64(2) || body.Rows[23]["time"] != "2026-10-08T23:00:00" {
		t.Fatalf("hour rows=%#v", body.Rows)
	}
}

func TestStatsTimeseriesAllowsThirtyDaysOfHourlyBuckets(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		if request.Dimensions == nil || fmt.Sprint(*request.Dimensions) != "[hour]" {
			t.Fatalf("dimensions=%v", request.Dimensions)
		}
		return api.QueryResponse{Columns: []string{"hour", "visitors"}, Totals: map[string]float64{}, Meta: api.QueryMeta{}}, nil
	}}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/timeseries?site_id=1&period=30d&interval=hour&metrics=visitors", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body api.QueryResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Rows) != 30*24 {
		t.Fatalf("rows=%d, want %d", len(body.Rows), 30*24)
	}
}

func TestStatsTimeseriesWeekRequeriesBucketsForNonAdditiveMetrics(t *testing.T) {
	calls := 0
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		calls++
		if calls == 1 {
			return api.QueryResponse{
				Columns: []string{"time", "bounce_rate"},
				Rows: []map[string]any{
					{"time": "2026-10-01", "bounce_rate": float64(10)},
					{"time": "2026-10-02", "bounce_rate": float64(20)},
				},
				Totals: map[string]float64{"bounce_rate": 30}, Meta: api.QueryMeta{},
			}, nil
		}
		if request.Dimensions == nil || len(*request.Dimensions) != 0 || request.DateRange == nil {
			t.Fatalf("bucket request=%+v", request)
		}
		value := float64(25)
		if request.DateRange.From.Format("2006-01-02") == "2026-10-05" {
			value = 50
		}
		return api.QueryResponse{Columns: []string{"bounce_rate"}, Totals: map[string]float64{"bounce_rate": value}, Meta: api.QueryMeta{}}, nil
	}}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/timeseries?site_id=1&period=custom&date_from=2026-10-01&date_to=2026-10-10&interval=week&metrics=bounce_rate", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body api.QueryResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || len(body.Rows) != 2 || body.Rows[0]["bounce_rate"] != float64(25) || body.Rows[1]["bounce_rate"] != float64(50) {
		t.Fatalf("calls=%d rows=%#v", calls, body.Rows)
	}
}

func TestStatsTimeseriesAlignsPreviousPeriodComparisonBuckets(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(api.QueryRequest) (api.QueryResponse, error) {
		return api.QueryResponse{
			Columns: []string{"time", "visitors"},
			Rows:    []map[string]any{{"time": "2026-10-01", "visitors": float64(4)}},
			Totals:  map[string]float64{"visitors": 4}, Meta: api.QueryMeta{},
			Comparison: &api.ComparisonResult{
				DateRange: dateRangeForTest("2026-09-28", "2026-09-30"),
				Rows:      []map[string]any{{"time": "2026-09-29", "visitors": float64(2)}},
				Totals:    map[string]float64{"visitors": 2},
			},
		}, nil
	}}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/timeseries?site_id=1&period=custom&date_from=2026-10-01&date_to=2026-10-03&interval=day&metrics=visitors&compare=previous_period", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body api.QueryResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Comparison == nil || len(body.Comparison.Rows) != 3 || body.Comparison.Rows[0]["time"] != "2026-10-01" || body.Comparison.Rows[1]["visitors"] != float64(2) {
		t.Fatalf("comparison=%+v", body.Comparison)
	}
}

func dateRangeForTest(from, to string) api.DateRange {
	fromDay, _ := time.Parse("2006-01-02", from)
	toDay, _ := time.Parse("2006-01-02", to)
	return api.DateRange{From: openapi_types.Date{Time: fromDay}, To: openapi_types.Date{Time: toDay}}
}

func TestStatsCSVUsesFormatAndDynamicFilename(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(api.QueryRequest) (api.QueryResponse, error) {
		return api.QueryResponse{
			Columns: []string{"page", "visitors"},
			Rows:    []map[string]any{{"page": "/docs", "visitors": float64(2)}},
			Totals:  map[string]float64{"visitors": 2}, Meta: api.QueryMeta{},
		}, nil
	}}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/breakdown?site_id=1&period=custom&date_from=2026-10-01&date_to=2026-10-03&dimension=page&format=csv", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/csv; charset=utf-8" {
		t.Fatalf("status=%d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	if got, want := response.Header().Get("Content-Disposition"), `attachment; filename="tiny-breakdown-2026-10-01-2026-10-03.csv"`; got != want {
		t.Fatalf("Content-Disposition=%q want %q", got, want)
	}
}

func TestQueryCSVLimitAllStreamsPagesAndCapsRows(t *testing.T) {
	const rowsPerPage = 1000
	calls := 0
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		calls++
		if request.Limit == nil || *request.Limit != rowsPerPage {
			t.Fatalf("limit = %v", request.Limit)
		}
		wantCursor := ""
		if calls > 1 {
			wantCursor = fmt.Sprintf("cursor-%d", calls-1)
		}
		if value(request.Cursor) != wantCursor {
			t.Fatalf("call %d cursor=%q want %q", calls, value(request.Cursor), wantCursor)
		}
		rows := make([]map[string]any, rowsPerPage)
		for i := range rows {
			rows[i] = map[string]any{"page": fmt.Sprintf("/%d", i), "visitors": float64(1)}
		}
		next := fmt.Sprintf("cursor-%d", calls)
		return api.QueryResponse{Columns: []string{"page", "visitors"}, Rows: rows, Totals: map[string]float64{"visitors": rowsPerPage}, Meta: api.QueryMeta{}, NextCursor: &next}, nil
	}}, nil)
	body := `{"site_id":1,"period":"7d","metrics":["visitors"],"dimensions":["page"]}`
	request := httptest.NewRequest(http.MethodPost, "/api/public/v1/query?format=csv&limit=all", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer test-key")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if calls != 100 {
		t.Fatalf("query calls=%d want 100", calls)
	}
	if lines := strings.Count(response.Body.String(), "\n"); lines != 100001 {
		t.Fatalf("CSV lines=%d want 100001", lines)
	}
	if got := response.Header().Get("Content-Disposition"); got != `attachment; filename="tiny-query-2026-10-02-2026-10-08.csv"` {
		t.Fatalf("Content-Disposition=%q", got)
	}
}

type realtimeStore struct {
	since time.Time
}

func (s *realtimeStore) Touch(session.Hit) session.Result { return session.Result{} }
func (s *realtimeStore) Dirty(int) []session.Snapshot     { return nil }
func (s *realtimeStore) Restore([]session.Snapshot)       {}
func (s *realtimeStore) Expire(time.Time) int             { return 0 }
func (s *realtimeStore) ActiveSince(_ int32, since time.Time) (int, []int32) {
	s.since = since
	return 4, []int32{12, 34}
}

func (s *realtimeStore) ActiveBreakdownsSince(_ int32, since time.Time) (int, []session.ActiveValue, []session.ActiveValue) {
	s.since = since
	return 4, []session.ActiveValue{{ID: 12, Visitors: 3}, {ID: 34, Visitors: 1}}, []session.ActiveValue{{ID: 56, Visitors: 2}}
}

func TestRealtimeUsesThirtyMinuteWindowAndIncludesSourcesShape(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	store := &realtimeStore{}
	router := statsTestRouter(queryFunc{query: func(api.QueryRequest) (api.QueryResponse, error) {
		return emptyQueryResponse(), nil
	}}, store)
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/realtime?site_id=1", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if want := now.Add(-30 * time.Minute); !store.since.Equal(want) {
		t.Fatalf("since=%s want %s", store.since, want)
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["top_sources"]; !ok {
		t.Fatalf("top_sources missing: %s", response.Body.String())
	}
	sources := body["top_sources"].([]any)
	if len(sources) != 1 || sources[0].(map[string]any)["source"] != "Google" || sources[0].(map[string]any)["visitors"] != float64(2) {
		t.Fatalf("top_sources=%#v", sources)
	}
	pages := body["top_pages"].([]any)
	if len(pages) != 2 || pages[0].(map[string]any)["page"] != "/docs" {
		t.Fatalf("top_pages=%#v", pages)
	}
	for _, field := range []string{
		"visitors_per_minute", "pageviews_last_30m", "top_entry_pages",
		"countries", "regions", "cities", "devices", "browsers",
		"operating_systems", "events", "recent_activity",
	} {
		if _, ok := body[field]; !ok {
			t.Fatalf("%s missing: %s", field, response.Body.String())
		}
	}
}

type realtimeLabels struct{}

func (realtimeLabels) Value(kind dict.Kind, id int32) (string, bool) {
	values := map[dict.Kind]map[int32]string{
		dict.Path:      {12: "/docs", 34: "/pricing"},
		dict.Source:    {56: "Google"},
		dict.Region:    {70: "California"},
		dict.City:      {71: "San Francisco"},
		dict.Browser:   {72: "Firefox"},
		dict.OS:        {73: "Linux"},
		dict.EventName: {74: "Signup"},
	}
	value, ok := values[kind][id]
	return value, ok
}

type richRealtimeStore struct{ *realtimeStore }

func (s richRealtimeStore) RealtimeSnapshot(_ int32, now time.Time) session.RealtimeSnapshot {
	minutes := make([]session.MinuteVisitors, 30)
	for i := range minutes {
		minutes[i] = session.MinuteVisitors{Minute: now.Add(time.Duration(i-29) * time.Minute), Visitors: i}
	}
	return session.RealtimeSnapshot{
		ActiveVisitors: 3, Pages: []session.ActiveValue{{ID: 12, Visitors: 3}}, Sources: []session.ActiveValue{{ID: 56, Visitors: 2}},
		EntryPages: []session.ActiveValue{{ID: 34, Visitors: 2}}, Countries: []session.ActiveCountry{{CountryCode: "US", Visitors: 3}},
		Regions: []session.ActiveLocation{{ID: 70, CountryCode: "US", Visitors: 2}}, Cities: []session.ActiveLocation{{ID: 71, CountryCode: "US", Visitors: 1}},
		Devices: []session.ActiveValue{{ID: 0, Visitors: 2}}, Browsers: []session.ActiveValue{{ID: 72, Visitors: 2}}, OperatingSystems: []session.ActiveValue{{ID: 73, Visitors: 2}},
		VisitorsPerMinute: minutes, Pageviews: 9, Events: []session.ActiveEvent{{NameID: 74, Count: 4}},
		RecentActivity: []session.RecentActivity{{Kind: 1, PathID: 12, NameID: 74, CountryCode: "US", CityID: 71, Device: 0, BrowserID: 72, SourceID: 56, Timestamp: now}},
	}
}

type apiMinuteSource struct {
	minutes []session.MinuteVisitors
}

func (s apiMinuteSource) Minutes(context.Context, int32, time.Time, time.Time) ([]session.MinuteVisitors, error) {
	return s.minutes, nil
}

type panicMinuteSource struct{}

func (panicMinuteSource) Minutes(context.Context, int32, time.Time, time.Time) ([]session.MinuteVisitors, error) {
	panic("realtime summary must not read durable minutes")
}

func TestRealtimeUsesConfiguredMinuteSource(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 45, 0, time.UTC)
	router := identifiedRouter(api.Deps{
		Config: config.Config{AdminAPIKey: "test-key"}, Query: queryFunc{query: func(api.QueryRequest) (api.QueryResponse, error) { return emptyQueryResponse(), nil }},
		RateLimiter: ingest.NewTokenBuckets(0, 1000), Sessions: session.NewMemory(1, nil),
		MinuteSource: apiMinuteSource{minutes: []session.MinuteVisitors{{Minute: time.Date(2026, 10, 8, 11, 59, 0, 0, time.UTC), Visitors: 6}}},
		Sites:        orgSites{1: sites.Site{ID: 1, OrgID: 1, PublicID: "tiny", TZ: time.UTC, Retention: db.Ret30}},
		Now:          func() time.Time { return now },
	})
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/realtime?site_id=1", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body struct {
		VisitorsPerMinute []api.RealtimeMinute `json:"visitors_per_minute"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if got := body.VisitorsPerMinute[28].Visitors; got != 6 {
		t.Fatalf("stored visitors=%d, want 6", got)
	}
}

func TestRealtimeSummaryMatchesFullRealtimeWithoutDatabaseAccess(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	store := session.NewMemory(1, nil)
	for _, hit := range []session.Hit{
		{SiteID: 1, TS: now.Add(-time.Minute), LocalDay: now, VisitorID: 101, PathID: 12},
		{SiteID: 1, TS: now.Add(-10 * time.Minute), LocalDay: now, VisitorID: 202, PathID: 34},
		{SiteID: 1, TS: now.Add(-31 * time.Minute), LocalDay: now, VisitorID: 303, PathID: 56},
		{SiteID: 2, TS: now.Add(-time.Minute), LocalDay: now, VisitorID: 404, PathID: 78},
	} {
		store.Touch(hit)
		store.RecordActivity(session.Activity{SiteID: hit.SiteID, Timestamp: hit.TS, VisitorID: hit.VisitorID, Kind: hit.Kind, PathID: hit.PathID})
	}
	router := identifiedRouter(api.Deps{
		Config: config.Config{AdminAPIKey: "test-key"}, Sessions: store,
		RateLimiter: ingest.NewTokenBuckets(0, 1000),
		Sites:       orgSites{1: sites.Site{ID: 1, OrgID: 1, PublicID: "tiny", TZ: time.UTC, Retention: db.Ret30}},
		Now:         func() time.Time { return now },
	})

	full := realtimeRequest(t, router, "/api/public/v1/realtime?site_id=1", "Bearer test-key")
	summary := realtimeRequest(t, router, "/api/public/v1/realtime/summary?site_id=1", "Bearer test-key")
	if full.Code != http.StatusOK || summary.Code != http.StatusOK {
		t.Fatalf("full status=%d body=%s; summary status=%d body=%s", full.Code, full.Body.String(), summary.Code, summary.Body.String())
	}
	var fullBody struct {
		ActiveVisitors  int64 `json:"active_visitors"`
		VisitorsLast30m int64 `json:"visitors_last_30m"`
	}
	var summaryBody map[string]int64
	if err := json.Unmarshal(full.Body.Bytes(), &fullBody); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(summary.Body.Bytes(), &summaryBody); err != nil {
		t.Fatal(err)
	}
	if len(summaryBody) != 2 || summaryBody["active_visitors"] != fullBody.ActiveVisitors || summaryBody["visitors_last_30m"] != fullBody.VisitorsLast30m {
		t.Fatalf("summary=%v full=%+v", summaryBody, fullBody)
	}
	if fullBody.ActiveVisitors != 1 || fullBody.VisitorsLast30m != 2 {
		t.Fatalf("full realtime counters=%+v, want 1 active and 2 in 30m", fullBody)
	}
	for _, response := range []*httptest.ResponseRecorder{full, summary} {
		if got := response.Header().Get("X-Realtime-At"); got != now.Format(time.RFC3339Nano) {
			t.Errorf("X-Realtime-At = %q, want snapshot time %v", got, now)
		}
	}
	if got := summary.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", got)
	}

	noDatabaseRouter := identifiedRouter(api.Deps{
		Config: config.Config{AdminAPIKey: "test-key"}, Sessions: store, MinuteSource: panicMinuteSource{},
		RateLimiter: ingest.NewTokenBuckets(0, 1000),
		Sites:       orgSites{1: sites.Site{ID: 1, OrgID: 1}},
		Now:         func() time.Time { return now },
	})
	withoutDatabase := realtimeRequest(t, noDatabaseRouter, "/api/public/v1/realtime/summary?site_id=1", "Bearer test-key")
	if withoutDatabase.Code != http.StatusOK {
		t.Fatalf("summary without database status=%d body=%s", withoutDatabase.Code, withoutDatabase.Body.String())
	}
}

func TestRealtimeSummaryAuthorizationMatchesFullRealtime(t *testing.T) {
	tests := []struct {
		name  string
		auth  api.Authenticator
		sites orgSites
		want  int
	}{
		{name: "unauthenticated", auth: api.StaticKey("test-key"), sites: orgSites{1: {ID: 1, OrgID: 1}}, want: http.StatusUnauthorized},
		{name: "missing stats read scope", auth: principalAuth{principal: api.Principal{OrgID: 1, Scopes: []string{"sites:read"}, SiteIDs: []int32{1}}}, sites: orgSites{1: {ID: 1, OrgID: 1}}, want: http.StatusForbidden},
		{name: "unknown site", auth: principalAuth{principal: api.Principal{OrgID: 1, Scopes: []string{"stats:read"}}}, sites: orgSites{}, want: http.StatusNotFound},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			router := identifiedRouter(api.Deps{
				PublicAuth: test.auth, Sessions: session.NewMemory(1, nil), Sites: test.sites,
				RateLimiter: ingest.NewTokenBuckets(0, 1000),
			})
			authorization := ""
			if test.name != "unauthenticated" {
				authorization = "ignored"
			}
			full := realtimeRequest(t, router, "/api/public/v1/realtime?site_id=1", authorization)
			summary := realtimeRequest(t, router, "/api/public/v1/realtime/summary?site_id=1", authorization)
			if full.Code != test.want || summary.Code != full.Code || summary.Body.String() != full.Body.String() {
				t.Fatalf("full status=%d body=%s; summary status=%d body=%s", full.Code, full.Body.String(), summary.Code, summary.Body.String())
			}
		})
	}
}

func TestPrivateRealtimeSummaryUsesDashboardSessionAuthorization(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	store := session.NewMemory(1, nil)
	store.Touch(session.Hit{SiteID: 1, TS: now.Add(-time.Minute), LocalDay: now, VisitorID: 101, PathID: 12})
	store.RecordActivity(session.Activity{SiteID: 1, Timestamp: now.Add(-time.Minute), VisitorID: 101, Kind: 0, PathID: 12})
	router := identifiedRouter(api.Deps{
		PrivateAuth: principalAuth{principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}}},
		Sessions:    store,
		Sites:       orgSites{1: {ID: 1, OrgID: 7}},
		Now:         func() time.Time { return now },
	})

	full := realtimeRequest(t, router, "/api/private/realtime?site_id=1", "")
	summary := realtimeRequest(t, router, "/api/private/realtime/summary?site_id=1", "")
	if full.Code != http.StatusOK || summary.Code != http.StatusOK {
		t.Fatalf("full status=%d body=%s; summary status=%d body=%s", full.Code, full.Body.String(), summary.Code, summary.Body.String())
	}
	if !strings.Contains(summary.Body.String(), `"active_visitors":1`) || !strings.Contains(summary.Body.String(), `"visitors_last_30m":1`) {
		t.Fatalf("summary body=%s", summary.Body.String())
	}
}

func realtimeRequest(t *testing.T, router http.Handler, path, authorization string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func TestDataHealthShowsRollupBackfillProgress(t *testing.T) {
	router := identifiedRouter(api.Deps{
		Config:      config.Config{AdminAPIKey: "test-key"},
		PrivateAuth: api.StaticKey("test-key"),
		FailedProfileErasures: func(context.Context) (int64, error) {
			return 3, nil
		},
		FailedAppUserErasures: func(context.Context) (int64, error) {
			return 4, nil
		},
		RollupBackfillProgress: func(context.Context) (bool, int, int, error) {
			return true, 37, 120, nil
		},
	})
	request := httptest.NewRequest(http.MethodGet, "/api/private/health", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body api.DataHealthResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.RollupBackfill.Status != "running" || body.RollupBackfill.DaysDone != 37 || body.RollupBackfill.TotalDays != 120 {
		t.Fatalf("rollup backfill = %+v, want running 37/120", body.RollupBackfill)
	}
	if body.FailedProfileErasures != 3 || body.FailedAppUserErasures != 4 {
		t.Fatalf("failed profile erasures=%d app user erasures=%d, want 3 and 4", body.FailedProfileErasures, body.FailedAppUserErasures)
	}
}

func TestDataHealthShowsCollectionReliabilityCounters(t *testing.T) {
	beforeDuplicates := health.IngestDuplicates.Load()
	beforeLateDrops := health.IngestLateDropped.Load()
	beforeClockSkew := health.IngestClockSkew.Load()
	health.IngestDuplicates.Add(3)
	health.IngestLateDropped.Add(5)
	health.IngestClockSkew.Add(7)

	router := identifiedRouter(api.Deps{
		Config:      config.Config{AdminAPIKey: "test-key"},
		PrivateAuth: api.StaticKey("test-key"),
	})
	request := httptest.NewRequest(http.MethodGet, "/api/private/health", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body api.DataHealthResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Duplicates != int64(beforeDuplicates+3) {
		t.Errorf("duplicates = %d, want %d", body.Duplicates, beforeDuplicates+3)
	}
	if body.LateDrops != int64(beforeLateDrops+5) {
		t.Errorf("late drops = %d, want %d", body.LateDrops, beforeLateDrops+5)
	}
	if body.ClockSkewClamps != int64(beforeClockSkew+7) {
		t.Errorf("clock skew clamps = %d, want %d", body.ClockSkewClamps, beforeClockSkew+7)
	}
}

func TestDataHealthIncludesOnlyPrincipalSites(t *testing.T) {
	reader := &dropStatsReaderStub{rows: []dropstats.SiteSummary{{SiteID: 2}, {SiteID: 1}}}
	router := identifiedRouter(api.Deps{
		Config: config.Config{},
		PrivateAuth: principalAuth{principal: api.Principal{
			OrgID: 7, Scopes: []string{"sites:write"}, SiteIDs: []int32{1},
		}},
		Sites: orgSites{
			1: {ID: 1, OrgID: 7, PublicID: "allowed", TZ: time.FixedZone("plus-five-thirty", 19800)},
			2: {ID: 2, OrgID: 8, PublicID: "foreign", TZ: time.UTC},
		},
		DropStats: reader,
		Now:       func() time.Time { return time.Date(2026, 10, 10, 20, 0, 0, 0, time.UTC) },
	})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/private/health", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if len(reader.requested) != 1 || reader.requested[0].SiteID != 1 || reader.requested[0].Today.Format(time.DateOnly) != "2026-10-11" {
		t.Fatalf("requested sites = %+v", reader.requested)
	}
	var body api.DataHealthResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.SiteDrops) != 1 || body.SiteDrops[0].SiteID != 1 {
		t.Fatalf("site drops = %+v", body.SiteDrops)
	}
	if strings.Contains(response.Body.String(), "foreign") || strings.Contains(response.Body.String(), `"site_id":2`) {
		t.Fatalf("foreign site leaked: %s", response.Body.String())
	}
}

func TestDataHealthKeepsInstanceDataBehindAdminScope(t *testing.T) {
	newRouter := func(scopes ...string) http.Handler {
		return identifiedRouter(api.Deps{
			Config: config.Config{},
			PrivateAuth: principalAuth{principal: api.Principal{
				OrgID: 7, Scopes: scopes, SiteIDs: []int32{1},
			}},
			Sites:     orgSites{1: {ID: 1, OrgID: 7, PublicID: "mine", TZ: time.UTC}},
			DropStats: &dropStatsReaderStub{rows: []dropstats.SiteSummary{{SiteID: 1}}},
			Now:       func() time.Time { return time.Date(2026, 10, 10, 20, 0, 0, 0, time.UTC) },
			FailedProfileErasures: func(context.Context) (int64, error) {
				return 9, nil
			},
			FailedAppUserErasures: func(context.Context) (int64, error) {
				return 8, nil
			},
			RollupBackfillProgress: func(context.Context) (bool, int, int, error) {
				return true, 5, 10, nil
			},
		})
	}
	get := func(scopes ...string) (*httptest.ResponseRecorder, api.DataHealthResponse) {
		response := httptest.NewRecorder()
		newRouter(scopes...).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/private/health", nil))
		var body api.DataHealthResponse
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		return response, body
	}

	health.SetWriterProblem("rows of a test", health.WriterPermission)
	defer health.SetWriterProblem("rows of a test", health.WriterFine)
	response, body := get("sites:write")
	if response.Code != http.StatusOK {
		t.Fatalf("sites:write status=%d body=%s", response.Code, response.Body.String())
	}
	if body.InstanceScope || body.FailedProfileErasures != 0 || body.FailedAppUserErasures != 0 || body.RollupBackfill.Status != "finished" || len(body.SiteDrops) != 1 || body.WriterProblem != "none" {
		t.Fatalf("sites:write response exposes instance data or lacks site drops: %+v", body)
	}

	response, body = get("admin:read")
	if response.Code != http.StatusOK || !body.InstanceScope || body.FailedProfileErasures != 9 || body.FailedAppUserErasures != 8 || body.RollupBackfill.Status != "running" || body.WriterProblem != "permission" {
		t.Fatalf("admin:read response lacks instance data: status=%d %+v", response.Code, body)
	}

	if response, _ = get("stats:read"); response.Code != http.StatusForbidden {
		t.Fatalf("stats:read status=%d, want 403", response.Code)
	}
}

var _ realtime.MinuteSource = apiMinuteSource{}

func TestRealtimeResolvesRichSnapshotLabels(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(api.QueryRequest) (api.QueryResponse, error) { return emptyQueryResponse(), nil }}, richRealtimeStore{&realtimeStore{}})
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/realtime?site_id=1", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body struct {
		VisitorsPerMinute []api.RealtimeMinute `json:"visitors_per_minute"`
		Pageviews         int64                `json:"pageviews_last_30m"`
		Devices           []api.RealtimeLabel  `json:"devices"`
		Events            []api.RealtimeEvent  `json:"events"`
		Recent            []api.RecentActivity `json:"recent_activity"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.VisitorsPerMinute) != 30 || body.Pageviews != 9 || body.Devices[0].Label != "Desktop" || body.Events[0].Name != "Signup" {
		t.Fatalf("rich response=%+v body=%s", body, response.Body.String())
	}
	if len(body.Recent) != 1 || body.Recent[0].Kind != "custom" || body.Recent[0].City != "San Francisco" || body.Recent[0].EventName != "Signup" {
		t.Fatalf("recent=%+v", body.Recent)
	}
}

func TestRealtimeAuthorization(t *testing.T) {
	tests := []struct {
		name      string
		principal api.Principal
		want      int
	}{
		{name: "missing stats read scope", principal: api.Principal{OrgID: 1, Scopes: []string{"sites:read"}, SiteIDs: []int32{1}}, want: http.StatusForbidden},
		{name: "foreign site is hidden", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, want: http.StatusNotFound},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			router := identifiedRouter(api.Deps{
				Config: config.Config{}, Query: queryFunc{}, Sessions: session.NewMemory(1, nil),
				PublicAuth: principalAuth{principal: test.principal}, RateLimiter: ingest.NewTokenBuckets(0, 1000),
				Sites: orgSites{1: sites.Site{ID: 1, OrgID: 1, PublicID: "tiny", TZ: time.UTC}},
			})
			request := httptest.NewRequest(http.MethodGet, "/api/public/v1/realtime?site_id=1", nil)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			assertRecorderProblem(t, response, test.want)
		})
	}
}

func statsTestRouter(query queryFunc, store session.Store) http.Handler {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	return identifiedRouter(api.Deps{
		Config: config.Config{AdminAPIKey: "test-key"}, Query: query,
		RateLimiter: ingest.NewTokenBuckets(0, 1000), Sessions: store,
		Dictionary: realtimeLabels{},
		Sites:      orgSites{1: sites.Site{ID: 1, OrgID: 1, PublicID: "tiny", TZ: time.UTC, Retention: db.Ret30}},
		Now:        func() time.Time { return now },
	})
}

func emptyQueryResponse() api.QueryResponse {
	return api.QueryResponse{Columns: []string{"visitors"}, Rows: []map[string]any{}, Totals: map[string]float64{}, Meta: api.QueryMeta{}}
}

func value(pointer *string) string {
	if pointer == nil {
		return ""
	}
	return *pointer
}

func (queryFunc) Journey(context.Context, api.JourneyRequest) (api.JourneyResponse, error) {
	return api.JourneyResponse{}, nil
}

func (queryFunc) Retention(context.Context, api.RetentionRequest) (api.RetentionResponse, error) {
	return api.RetentionResponse{}, nil
}

func TestDataHealthMinuteRate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		router := identifiedRouter(api.Deps{Config: config.Config{AdminAPIKey: "test-key"}, PrivateAuth: api.StaticKey("test-key")})
		check := func(want float64) {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, "/api/private/health", nil)
			req.Header.Set("Authorization", "Bearer test-key")
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			var body api.DataHealthResponse
			if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &body) != nil {
				t.Fatal(res.Body.String())
			}
			if body.IngestRate != want {
				t.Errorf("rate = %v, want %v", body.IngestRate, want)
			}
		}
		before := health.IngestAccepted.Load()
		health.IngestAccepted.Add(90)
		check(1.5)
		time.Sleep(59 * time.Second)
		health.IngestAccepted.Add(30)
		check(2)
		time.Sleep(time.Second)
		check(0.5)
		time.Sleep(time.Minute)
		check(0)
		if health.IngestAccepted.Load() != before+120 {
			t.Fatal("accepted total changed after expiry")
		}
	})
}

func statsSeriesCSV(t *testing.T, router http.Handler, params string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/timeseries?site_id=1&format=csv&"+params, nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	return response
}

func TestStatsTimeseriesAverageRevenue(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		return api.QueryResponse{
			Columns: []string{"time", "average_revenue"},
			Rows: []map[string]any{
				{"time": "2026-10-05", "average_revenue": 10.0},
				{"time": "2026-10-06", "average_revenue": 30.0},
			},
			Totals: map[string]float64{"average_revenue": 20},
		}, nil
	}}, nil)
	for interval, start := range map[string]string{"week": "2026-10-05", "month": "2026-10-01"} {
		response := statsSeriesCSV(t, router, "period=custom&date_from=2026-10-05&date_to=2026-10-06&metrics=average_revenue&interval="+interval)
		if got := response.Body.String(); got != "time,average_revenue\r\n"+start+",20\r\n" {
			t.Errorf("%s CSV = %q", interval, got)
		}
	}
}

func TestStatsTimeseriesAllRange(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(api.QueryRequest) (api.QueryResponse, error) {
		return api.QueryResponse{Columns: []string{"time", "visitors"}}, nil
	}}, nil)
	response := statsSeriesCSV(t, router, "period=all&metrics=visitors&timezone=Pacific%2FAuckland")
	lines := strings.Split(strings.TrimSpace(response.Body.String()), "\r\n")
	if len(lines) != 367 || lines[1] != "2025-10-09,0" || lines[366] != "2026-10-09,0" {
		t.Errorf("got %d lines, want header and 366 local days", len(lines))
	}
	if name := response.Header().Get("Content-Disposition"); !strings.Contains(name, "2025-10-09-2026-10-09.csv") {
		t.Errorf("filename = %q", name)
	}
}

func TestStatsTimeseriesCSVLimitAll(t *testing.T) {
	for _, interval := range []string{"hour", "day", "week", "month"} {
		router := statsTestRouter(queryFunc{query: func(api.QueryRequest) (api.QueryResponse, error) {
			key, date := "time", "2026-10-06"
			if interval == "hour" {
				key, date = "hour", "2026-10-06T01:00:00"
			}
			return api.QueryResponse{Columns: []string{key, "visitors"}, Rows: []map[string]any{{key: date, "visitors": 3.0}}}, nil
		}}, nil)
		params := "period=7d&metrics=visitors&interval=" + interval
		want := statsSeriesCSV(t, router, params)
		got := statsSeriesCSV(t, router, params+"&limit=all")
		if got.Body.String() != want.Body.String() || got.Header().Get("X-Supermetry-Row-Limit") != "100000" {
			t.Errorf("%s limit=all CSV differs from regular export", interval)
		}
	}
}

func TestStatsTimeseriesPreviousYearCalendar(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		if request.Compare == nil || *request.Compare != api.PreviousYear {
			t.Fatal("missing previous-year comparison")
		}
		return api.QueryResponse{Columns: []string{"time", "visitors"}, Comparison: &api.ComparisonResult{
			DateRange: dateRangeForTest("2023-02-28", "2023-03-06"),
			Rows: []map[string]any{
				{"time": "2023-02-28", "visitors": 2.0},
				{"time": "2023-03-01", "visitors": 3.0},
				{"time": "2023-03-02", "visitors": 5.0},
				{"time": "2023-03-04", "visitors": 7.0},
			},
		}}, nil
	}}, nil)
	const params = "period=custom&date_from=2024-02-28&date_to=2024-03-06&metrics=visitors&compare=previous_year&interval="
	for interval, want := range map[string]string{
		"day":   "2024-02-28,0,2\r\n2024-02-29,0,\r\n2024-03-01,0,3\r\n2024-03-02,0,5\r\n2024-03-03,0,0\r\n2024-03-04,0,7\r\n2024-03-05,0,0\r\n2024-03-06,0,0\r\n",
		"week":  "2024-02-26,0,10\r\n2024-03-04,0,7\r\n",
		"month": "2024-02-01,0,2\r\n2024-03-01,0,15\r\n",
	} {
		got := statsSeriesCSV(t, router, params+interval+"&limit=all").Body.String()
		if got != "time,visitors,previous_year_visitors\r\n"+want {
			t.Errorf("%s: %q", interval, got)
		}
	}
	request := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/timeseries?site_id=1&"+params+"day", nil)
	request.Header.Set("Authorization", "Bearer test-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	var answer api.QueryResponse
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Comparison == nil {
		t.Fatalf("response %s", response.Body.String())
	}
	rows := answer.Comparison.Rows
	if len(rows) != 8 || rows[1]["time"] != "2024-02-29" || rows[1]["visitors"] != nil || rows[2]["visitors"] != 3.0 || rows[3]["visitors"] != 5.0 {
		t.Fatalf("comparison %v", rows)
	}
}

func TestStatsTimeseriesPreviousYearWeightedWeek(t *testing.T) {
	pool, router := trafficStatsTestRouter(t)
	ctx := context.Background()
	from := time.Date(2024, 2, 27, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, from, from.AddDate(0, 0, 5)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,country,pageviews)
values (1,0,2,102,'2024-02-28 18:20Z','2024-02-28 18:20Z','2024-02-28','US',2),
       (1,0,3,103,'2024-02-29 18:20Z','2024-02-29 18:20Z','2024-02-29','US',90),
       (1,0,4,104,'2024-03-01 18:20Z','2024-03-01 18:20Z','2024-03-01','US',4),
       (1,0,5,105,'2024-03-01 19:20Z','2024-03-01 19:20Z','2024-03-01','US',6)`); err != nil {
		t.Fatal(err)
	}
	checkPreviousYearWeek(t, router)
}

func checkPreviousYearWeek(t *testing.T, router http.Handler) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/private/stats/timeseries?site_id=1&period=custom&date_from=2025-02-28&date_to=2025-03-02&metrics=views_per_visit&interval=week&compare=previous_year", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	var answer api.QueryResponse
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Comparison == nil || len(answer.Comparison.Rows) != 1 || answer.Comparison.Rows[0]["views_per_visit"] != 4.0 {
		t.Fatalf("week %s", response.Body.String())
	}
}

func TestStatsTimeseriesPreviousYearImportedWeek(t *testing.T) {
	pool, router := trafficStatsTestRouter(t)
	if _, err := pool.Exec(context.Background(), `
insert into orgs(id,name,slug) overriding system value values (7,'Calendar','calendar');
insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value
values (1,7,'calendartest','Calendar','America/New_York',0);
with imported as (
  insert into imports(site_id,source,status,file_name) values (1,'plausible','completed','calendar.zip') returning id
)
insert into imported_day(site_id,import_id,day,visits,pageviews)
select 1,id,day,visits,pageviews from imported cross join
(values ('2024-02-28'::date,1,2),('2024-02-29'::date,1,90),('2024-03-01'::date,2,10)) as days(day,visits,pageviews)`); err != nil {
		t.Fatal(err)
	}
	checkPreviousYearWeek(t, router)
}

func TestStatsTimeseriesPreviousYearHours(t *testing.T) {
	router := statsTestRouter(queryFunc{query: func(request api.QueryRequest) (api.QueryResponse, error) {
		return api.QueryResponse{Columns: []string{"hour", "visitors"}, Comparison: &api.ComparisonResult{
			DateRange: dateRangeForTest("2023-03-01", "2023-03-01"),
			Rows:      []map[string]any{{"hour": "2023-03-01T09:00:00", "visitors": 6.0}},
		}}, nil
	}}, nil)
	got := statsSeriesCSV(t, router, "period=custom&date_from=2024-02-29&date_to=2024-03-01&metrics=visitors&compare=previous_year&interval=hour").Body.String()
	if !strings.Contains(got, "2024-02-29T09:00:00,0,\r\n") || !strings.Contains(got, "2024-03-01T09:00:00,0,6\r\n") {
		t.Fatalf("hour CSV %q", got)
	}
}

func TestSummaryComparisonGuide(t *testing.T) {
	guide, err := os.ReadFile("../../docs/api.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(guide), "\n") {
		if strings.Contains(line, "`/stats/summary?") {
			if !strings.Contains(line, "compare=previous_period") || !strings.Contains(line, "/stats/timeseries") || !strings.Contains(line, "compare=previous_year") {
				t.Fatalf("summary comparison guidance: %s", line)
			}
			return
		}
	}
	t.Fatal("summary endpoint missing from guide")
}
