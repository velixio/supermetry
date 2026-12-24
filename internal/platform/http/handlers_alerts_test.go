package platformhttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"supermetry/internal/alerts"
	"supermetry/internal/platform/authz"
	platformhttp "supermetry/internal/platform/http"
)

type fakeAlertsService struct {
	history     []alerts.HistoryFilter
	historyNext *alerts.HistoryPosition
	channels    []alerts.Channel
	alerts      []alerts.Alert
	channelCall int
	alertCall   int
	channelID   int64
	alertID     int64
	siteID      int32
	channelIn   alerts.ChannelInput
	alertIn     alerts.AlertInput
	err         error
}

func (f *fakeAlertsService) ListChannels(context.Context, authz.Principal) ([]alerts.Channel, error) {
	f.channelCall++
	return f.channels, nil
}

func (f *fakeAlertsService) CreateChannel(_ context.Context, _ authz.Principal, input alerts.ChannelInput) (alerts.Channel, error) {
	f.channelCall++
	f.channelIn = input
	return alerts.Channel{ID: 7, OrgID: 1, Kind: input.Kind, Name: input.Name}, f.err
}

func (f *fakeAlertsService) UpdateChannel(_ context.Context, _ authz.Principal, id int64, input alerts.ChannelInput) (alerts.Channel, error) {
	f.channelCall++
	f.channelID, f.channelIn = id, input
	return alerts.Channel{ID: id, OrgID: 1, Kind: input.Kind, Name: input.Name}, nil
}

func (f *fakeAlertsService) DeleteChannel(context.Context, authz.Principal, int64) error {
	f.channelCall++
	return nil
}

func (f *fakeAlertsService) TestChannel(context.Context, authz.Principal, int64) error {
	f.channelCall++
	return f.err
}

func (f *fakeAlertsService) ListAlerts(context.Context, authz.Principal, int32) ([]alerts.Alert, error) {
	f.alertCall++
	return f.alerts, nil
}

func (f *fakeAlertsService) CreateAlert(_ context.Context, _ authz.Principal, siteID int32, input alerts.AlertInput) (alerts.Alert, error) {
	f.alertCall++
	f.siteID, f.alertIn = siteID, input
	return alerts.Alert{ID: 9, SiteID: siteID, Kind: input.Kind, Threshold: input.Threshold, GoalID: input.GoalID, ChannelIDs: input.ChannelIDs, Enabled: true}, nil
}

func (f *fakeAlertsService) UpdateAlert(_ context.Context, _ authz.Principal, _ int32, id int64, input alerts.AlertInput) (alerts.Alert, error) {
	f.alertCall++
	f.alertID, f.alertIn = id, input
	return alerts.Alert{ID: id, SiteID: 10, Kind: input.Kind, Threshold: input.Threshold, GoalID: input.GoalID, ChannelIDs: input.ChannelIDs, Enabled: true}, nil
}

func (f *fakeAlertsService) DeleteAlert(context.Context, authz.Principal, int32, int64) error {
	f.alertCall++
	return nil
}

func (f *fakeAlertsService) ListHistory(_ context.Context, _ authz.Principal, _ int32, filter alerts.HistoryFilter) ([]alerts.DeliveryRecord, *alerts.HistoryPosition, error) {
	f.history = append(f.history, filter)
	return nil, f.historyNext, f.err
}
func (f *fakeAlertsService) RetryDelivery(context.Context, authz.Principal, int32, int64) (alerts.DeliveryRecord, error) {
	return alerts.DeliveryRecord{}, f.err
}
func (f *fakeAlertsService) ListTemplates(context.Context, authz.Principal) ([]alerts.MessageTemplate, alerts.NotificationSettings, error) {
	return nil, alerts.NotificationSettings{HistoryRetentionDays: 30}, f.err
}
func (f *fakeAlertsService) SaveTemplate(_ context.Context, _ authz.Principal, kind alerts.ChannelKind, input alerts.TemplateInput) (alerts.MessageTemplate, error) {
	return alerts.MessageTemplate{Kind: kind, Subject: input.Subject, Body: input.Body}, f.err
}
func (f *fakeAlertsService) ResetTemplate(_ context.Context, _ authz.Principal, kind alerts.ChannelKind) (alerts.MessageTemplate, error) {
	return alerts.MessageTemplate{Kind: kind, IsDefault: true}, f.err
}
func (f *fakeAlertsService) PreviewTemplate(context.Context, authz.Principal, alerts.ChannelKind, alerts.TemplateInput) (alerts.RenderedMessage, error) {
	return alerts.RenderedMessage{Body: "preview"}, f.err
}
func (f *fakeAlertsService) SaveSettings(_ context.Context, _ authz.Principal, days int) (alerts.NotificationSettings, error) {
	return alerts.NotificationSettings{HistoryRetentionDays: days}, f.err
}

func TestAlertRoutesEnforceRoleBoundaries(t *testing.T) {
	actors := actorAuthenticator{
		"owner":  {UserID: 1, OrgID: 1, Role: authz.RoleOwner},
		"admin":  {UserID: 2, OrgID: 1, Role: authz.RoleAdmin},
		"editor": {UserID: 3, OrgID: 1, Role: authz.RoleEditor, SiteIDs: []int32{10}},
		"viewer": {UserID: 4, OrgID: 1, Role: authz.RoleViewer, SiteIDs: []int32{10}},
		"other":  {UserID: 5, OrgID: 2, Role: authz.RoleOwner},
	}
	service := &fakeAlertsService{}
	handler := platformhttp.New(platformhttp.Deps{
		Authenticator: actors,
		Sites: siteRegistry{
			10: {ID: 10, OrgID: 1, PublicID: "siteaaaaaaaa", TZ: time.UTC},
			20: {ID: 20, OrgID: 2, PublicID: "sitebbbbbbbb", TZ: time.UTC},
		},
		Alerts: service,
	})

	tests := []struct {
		name   string
		actor  string
		path   string
		status int
	}{
		{name: "owner lists channels", actor: "owner", path: "/api/private/orgs/1/channels", status: http.StatusOK},
		{name: "admin lists channels", actor: "admin", path: "/api/private/orgs/1/channels", status: http.StatusOK},
		{name: "editor lists sanitized channels", actor: "editor", path: "/api/private/orgs/1/channels", status: http.StatusOK},
		{name: "viewer cannot list channels", actor: "viewer", path: "/api/private/orgs/1/channels", status: http.StatusForbidden},
		{name: "cross-org channels are hidden", actor: "other", path: "/api/private/orgs/1/channels", status: http.StatusNotFound},
		{name: "owner lists alerts", actor: "owner", path: "/api/private/sites/10/alerts", status: http.StatusOK},
		{name: "admin lists alerts", actor: "admin", path: "/api/private/sites/10/alerts", status: http.StatusOK},
		{name: "editor lists alerts", actor: "editor", path: "/api/private/sites/10/alerts", status: http.StatusOK},
		{name: "viewer cannot list alerts", actor: "viewer", path: "/api/private/sites/10/alerts", status: http.StatusForbidden},
		{name: "cross-org alerts are hidden", actor: "owner", path: "/api/private/sites/20/alerts", status: http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, tt.path, nil)
			request.Header.Set("X-Test-Actor", tt.actor)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tt.status {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), tt.status)
			}
		})
	}
}

func TestChannelResponsesDoNotExposeDeliverySecrets(t *testing.T) {
	service := &fakeAlertsService{channels: []alerts.Channel{{
		ID: 1, OrgID: 1, Kind: "webhook", Name: "Deploys",
		Config: alerts.ChannelConfig{Recipients: []string{"ops@example.test"}, Configured: true},
	}}}
	handler := platformhttp.New(platformhttp.Deps{
		Authenticator: actorAuthenticator{"admin": {UserID: 2, OrgID: 1, Role: authz.RoleAdmin}},
		Alerts:        service,
	})
	request := httptest.NewRequest(http.MethodGet, "/api/private/orgs/1/channels", nil)
	request.Header.Set("X-Test-Actor", "admin")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	body := response.Body.String()
	if strings.Contains(body, "url") || strings.Contains(body, "secret") || !strings.Contains(body, `"configured":true`) {
		t.Fatalf("unsafe channel response: %s", body)
	}
}

func TestChannelMutationsValidateInputBeforeService(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "unknown field", body: `{"kind":"email","name":"Ops","config":{"recipients":["ops@example.test"]},"extra":true}`},
		{name: "missing name", body: `{"kind":"email","config":{"recipients":["ops@example.test"]}}`},
		{name: "unknown kind", body: `{"kind":"sms","name":"Ops","config":{"recipients":["ops@example.test"]}}`},
		{name: "email needs recipients", body: `{"kind":"email","name":"Ops","config":{}}`},
		{name: "webhook needs URL", body: `{"kind":"webhook","name":"Hook","config":{}}`},
		{name: "telegram needs token", body: `{"kind":"telegram","name":"Ops","config":{"chat_id":"-100123"}}`},
		{name: "telegram needs chat", body: `{"kind":"telegram","name":"Ops","config":{"bot_token":"123456:fake-token-value-for-tests"}}`},
		{name: "telegram rejects invalid token", body: `{"kind":"telegram","name":"Ops","config":{"bot_token":"not-a-token","chat_id":"-100123"}}`},
		{name: "telegram rejects invalid chat", body: `{"kind":"telegram","name":"Ops","config":{"bot_token":"123456:fake-token-value-for-tests","chat_id":"https://evil.test"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := &fakeAlertsService{}
			handler := platformhttp.New(platformhttp.Deps{
				Authenticator: actorAuthenticator{"admin": {UserID: 2, OrgID: 1, Role: authz.RoleAdmin}},
				Alerts:        service,
			})
			response := requestAs(t, handler, "admin", http.MethodPost, "/api/private/orgs/1/channels", tt.body)
			if response.Code != http.StatusBadRequest || service.channelCall != 0 {
				t.Fatalf("status=%d calls=%d body=%s", response.Code, service.channelCall, response.Body.String())
			}
		})
	}
}

func TestChannelCRUDDelegatesValidatedRequests(t *testing.T) {
	service := &fakeAlertsService{}
	handler := platformhttp.New(platformhttp.Deps{
		Authenticator: actorAuthenticator{"admin": {UserID: 2, OrgID: 1, Role: authz.RoleAdmin}},
		Alerts:        service,
	})
	created := requestAs(t, handler, "admin", http.MethodPost, "/api/private/orgs/1/channels", `{"kind":"webhook","name":"Deploys","config":{"url":"https://hooks.example.test/supermetry","secret":"shared"}}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	if service.channelIn.URL != "https://hooks.example.test/supermetry" || service.channelIn.Secret != "shared" {
		t.Fatalf("create input=%+v", service.channelIn)
	}
	if response := requestAs(t, handler, "admin", http.MethodPatch, "/api/private/orgs/1/channels/7", `{"kind":"email","name":"Ops","config":{"recipients":["ops@example.test"]}}`); response.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", response.Code, response.Body.String())
	}
	if response := requestAs(t, handler, "admin", http.MethodPost, "/api/private/orgs/1/channels/7/test", ""); response.Code != http.StatusNoContent {
		t.Fatalf("test status=%d body=%s", response.Code, response.Body.String())
	}
	if response := requestAs(t, handler, "admin", http.MethodDelete, "/api/private/orgs/1/channels/7", ""); response.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestTelegramChannelCRUDAcceptsWriteOnlyTokenAndDisabledState(t *testing.T) {
	service := &fakeAlertsService{}
	handler := platformhttp.New(platformhttp.Deps{
		Authenticator: actorAuthenticator{"admin": {UserID: 2, OrgID: 1, Role: authz.RoleAdmin}},
		Alerts:        service,
	})
	created := requestAs(t, handler, "admin", http.MethodPost, "/api/private/orgs/1/channels", `{"kind":"telegram","name":"Ops","enabled":false,"config":{"bot_token":"123456:fake-token-value-for-tests","chat_id":"-1001234567890"}}`)
	if created.Code != http.StatusCreated || service.channelIn.BotToken == "" || service.channelIn.ChatID != "-1001234567890" || service.channelIn.Enabled == nil || *service.channelIn.Enabled {
		t.Fatalf("status=%d input=%+v body=%s", created.Code, service.channelIn, created.Body.String())
	}
	updated := requestAs(t, handler, "admin", http.MethodPatch, "/api/private/orgs/1/channels/7", `{"kind":"telegram","name":"Ops","enabled":true,"config":{"bot_token":"","chat_id":"@supermetry_alerts"}}`)
	if updated.Code != http.StatusOK || service.channelIn.BotToken != "" || service.channelIn.ChatID != "@supermetry_alerts" || service.channelIn.Enabled == nil || !*service.channelIn.Enabled {
		t.Fatalf("status=%d input=%+v body=%s", updated.Code, service.channelIn, updated.Body.String())
	}
}

func TestPagerDutyChannelInputRules(t *testing.T) {
	key := "R0UT1NGKEYabcdefghijklmnopqrstuv"
	for _, tt := range []struct {
		name, method, path, body string
		status                   int
	}{
		{"create with key", http.MethodPost, "/api/private/orgs/1/channels", `{"kind":"pagerduty","name":"On call","config":{"routing_key":"` + key + `"}}`, http.StatusCreated},
		{"create without key", http.MethodPost, "/api/private/orgs/1/channels", `{"kind":"pagerduty","name":"On call","config":{}}`, http.StatusBadRequest},
		{"create with short key", http.MethodPost, "/api/private/orgs/1/channels", `{"kind":"pagerduty","name":"On call","config":{"routing_key":"abc"}}`, http.StatusBadRequest},
		{"create with url", http.MethodPost, "/api/private/orgs/1/channels", `{"kind":"pagerduty","name":"On call","config":{"routing_key":"` + key + `","url":"https://x.test"}}`, http.StatusBadRequest},
		{"create in the EU", http.MethodPost, "/api/private/orgs/1/channels", `{"kind":"pagerduty","name":"On call","config":{"routing_key":"` + key + `","region":"eu"}}`, http.StatusCreated},
		{"create with an address as region", http.MethodPost, "/api/private/orgs/1/channels", `{"kind":"pagerduty","name":"On call","config":{"routing_key":"` + key + `","region":"https://x.test"}}`, http.StatusBadRequest},
		{"region of an email channel", http.MethodPost, "/api/private/orgs/1/channels", `{"kind":"email","name":"Mail","config":{"recipients":["a@example.test"],"region":"eu"}}`, http.StatusBadRequest},
		{"edit the region", http.MethodPatch, "/api/private/orgs/1/channels/7", `{"kind":"pagerduty","name":"On call","config":{"region":"us"}}`, http.StatusOK},
		{"edit keeps the key", http.MethodPatch, "/api/private/orgs/1/channels/7", `{"kind":"pagerduty","name":"On call","config":{}}`, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			service := &fakeAlertsService{}
			handler := platformhttp.New(platformhttp.Deps{
				Authenticator: actorAuthenticator{"admin": {UserID: 2, OrgID: 1, Role: authz.RoleAdmin}},
				Alerts:        service,
			})
			response := requestAs(t, handler, "admin", tt.method, tt.path, tt.body)
			if response.Code != tt.status {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), tt.status)
			}
			if strings.Contains(response.Body.String(), key) {
				t.Fatalf("response echoes the routing key: %s", response.Body.String())
			}
		})
	}
}

func TestTelegramChannelAuthorizationAndTenantIsolation(t *testing.T) {
	service := &fakeAlertsService{}
	handler := platformhttp.New(platformhttp.Deps{
		Authenticator: actorAuthenticator{
			"admin":  {UserID: 2, OrgID: 1, Role: authz.RoleAdmin},
			"editor": {UserID: 3, OrgID: 1, Role: authz.RoleEditor},
			"other":  {UserID: 4, OrgID: 2, Role: authz.RoleOwner},
		},
		Alerts: service,
	})
	body := `{"kind":"telegram","name":"Ops","config":{"bot_token":"123456:fake-token-value-for-tests","chat_id":"-1001234567890"}}`
	tests := []struct {
		name, actor, method, path, body string
		status                          int
	}{
		{name: "admin creates", actor: "admin", method: http.MethodPost, path: "/api/private/orgs/1/channels", body: body, status: http.StatusCreated},
		{name: "editor cannot create", actor: "editor", method: http.MethodPost, path: "/api/private/orgs/1/channels", body: body, status: http.StatusForbidden},
		{name: "other org cannot create", actor: "other", method: http.MethodPost, path: "/api/private/orgs/1/channels", body: body, status: http.StatusNotFound},
		{name: "other org cannot test", actor: "other", method: http.MethodPost, path: "/api/private/orgs/1/channels/7/test", status: http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := service.channelCall
			response := requestAs(t, handler, tt.actor, tt.method, tt.path, tt.body)
			if response.Code != tt.status {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), tt.status)
			}
			if tt.status != http.StatusCreated && service.channelCall != before {
				t.Fatalf("unauthorized request reached service: calls %d -> %d", before, service.channelCall)
			}
		})
	}
}

func TestChannelTestFailureReturnsUsefulSanitizedError(t *testing.T) {
	service := &fakeAlertsService{err: alerts.ErrTestDelivery}
	handler := platformhttp.New(platformhttp.Deps{
		Authenticator: actorAuthenticator{"admin": {UserID: 2, OrgID: 1, Role: authz.RoleAdmin}},
		Alerts:        service,
	})
	response := requestAs(t, handler, "admin", http.MethodPost, "/api/private/orgs/1/channels/7/test", "")
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "verify the channel credentials") {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestChannelServiceValidationErrorIsBadRequest(t *testing.T) {
	service := &fakeAlertsService{err: alerts.ErrInvalid}
	handler := platformhttp.New(platformhttp.Deps{
		Authenticator: actorAuthenticator{"admin": {UserID: 2, OrgID: 1, Role: authz.RoleAdmin}},
		Alerts:        service,
	})
	response := requestAs(t, handler, "admin", http.MethodPost, "/api/private/orgs/1/channels", `{"kind":"email","name":"Ops","config":{"recipients":["ops@example.test"]}}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), http.StatusBadRequest)
	}
}

func TestAlertMutationsValidateInputBeforeService(t *testing.T) {
	goalID := int64(3)
	tests := []struct {
		name string
		body string
	}{
		{name: "unknown field", body: `{"kind":"traffic_spike","threshold":2,"channel_ids":[1],"extra":true}`},
		{name: "unknown kind", body: `{"kind":"unknown","threshold":2,"channel_ids":[1]}`},
		{name: "threshold must be positive", body: `{"kind":"traffic_spike","threshold":0,"channel_ids":[1]}`},
		{name: "channels required", body: `{"kind":"traffic_spike","threshold":2,"channel_ids":[]}`},
		{name: "goal alert requires goal", body: `{"kind":"goal_reached","threshold":2,"channel_ids":[1]}`},
		{name: "traffic alert rejects goal", body: fmt.Sprintf(`{"kind":"traffic_drop","threshold":2,"goal_id":%d,"channel_ids":[1]}`, goalID)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := &fakeAlertsService{}
			handler := platformhttp.New(platformhttp.Deps{
				Authenticator: actorAuthenticator{"editor": {UserID: 3, OrgID: 1, Role: authz.RoleEditor, SiteIDs: []int32{10}}},
				Sites:         siteRegistry{10: {ID: 10, OrgID: 1, PublicID: "siteaaaaaaaa", TZ: time.UTC}},
				Alerts:        service,
			})
			response := requestAs(t, handler, "editor", http.MethodPost, "/api/private/sites/10/alerts", tt.body)
			if response.Code != http.StatusBadRequest || service.alertCall != 0 {
				t.Fatalf("status=%d calls=%d body=%s", response.Code, service.alertCall, response.Body.String())
			}
		})
	}
}

func TestDisabledAlertHTTPValidation(t *testing.T) {
	service := &fakeAlertsService{}
	handler := platformhttp.New(platformhttp.Deps{
		Authenticator: actorAuthenticator{"editor": {UserID: 3, OrgID: 1, Role: authz.RoleEditor, SiteIDs: []int32{10}}},
		Sites:         siteRegistry{10: {ID: 10, OrgID: 1, PublicID: "siteaaaaaaaa", TZ: time.UTC}},
		Alerts:        service,
	})

	created := requestAs(t, handler, "editor", http.MethodPost, "/api/private/sites/10/alerts", `{"kind":"traffic_spike","threshold":2,"enabled":false}`)
	if created.Code < 200 || created.Code >= 300 {
		t.Fatalf("disabled create status=%d body=%s", created.Code, created.Body.String())
	}
	if service.alertIn.Enabled == nil || *service.alertIn.Enabled || len(service.alertIn.ChannelIDs) != 0 {
		t.Fatalf("disabled create input=%+v, want disabled without channels", service.alertIn)
	}

	before := service.alertCall
	enabled := requestAs(t, handler, "editor", http.MethodPatch, "/api/private/sites/10/alerts/9", `{"kind":"traffic_spike","threshold":2,"enabled":true}`)
	if enabled.Code != http.StatusBadRequest || service.alertCall != before {
		t.Fatalf("enable without channels status=%d calls=%d->%d body=%s", enabled.Code, before, service.alertCall, enabled.Body.String())
	}

	updated := requestAs(t, handler, "editor", http.MethodPatch, "/api/private/sites/10/alerts/9", `{"kind":"traffic_spike","threshold":3,"enabled":false}`)
	if updated.Code < 200 || updated.Code >= 300 || service.alertIn.Threshold != 3 {
		t.Fatalf("disabled threshold update status=%d input=%+v body=%s", updated.Code, service.alertIn, updated.Body.String())
	}
}

func TestAlertCRUDDelegatesValidatedRequests(t *testing.T) {
	service := &fakeAlertsService{}
	handler := platformhttp.New(platformhttp.Deps{
		Authenticator: actorAuthenticator{"editor": {UserID: 3, OrgID: 1, Role: authz.RoleEditor, SiteIDs: []int32{10}}},
		Sites:         siteRegistry{10: {ID: 10, OrgID: 1, PublicID: "siteaaaaaaaa", TZ: time.UTC}},
		Alerts:        service,
	})
	created := requestAs(t, handler, "editor", http.MethodPost, "/api/private/sites/10/alerts", `{"kind":"goal_reached","threshold":2.5,"goal_id":3,"channel_ids":[1]}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	var alert alerts.Alert
	if err := json.NewDecoder(created.Body).Decode(&alert); err != nil || alert.ID != 9 || alert.SiteID != 10 {
		t.Fatalf("created alert=%+v error=%v", alert, err)
	}
	if service.siteID != 10 || service.alertIn.Kind != alerts.AlertGoalReached || service.alertIn.GoalID == nil || *service.alertIn.GoalID != 3 || service.alertIn.Threshold != 2.5 {
		t.Fatalf("create input site=%d input=%+v", service.siteID, service.alertIn)
	}
	if response := requestAs(t, handler, "editor", http.MethodPatch, "/api/private/sites/10/alerts/9", `{"kind":"traffic_drop","threshold":3,"channel_ids":[1],"enabled":false}`); response.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", response.Code, response.Body.String())
	}
	if service.alertID != 9 || service.alertIn.Enabled == nil || *service.alertIn.Enabled {
		t.Fatalf("update id=%d input=%+v", service.alertID, service.alertIn)
	}
	if response := requestAs(t, handler, "editor", http.MethodDelete, "/api/private/sites/10/alerts/9", ""); response.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", response.Code, response.Body.String())
	}
}

func requestAs(t *testing.T, handler http.Handler, actor, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("X-Test-Actor", actor)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", "token")
	request.AddCookie(&http.Cookie{Name: "supermetry_csrf", Value: "token"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func appAlertHandler(service *fakeAlertsService) http.Handler {
	return platformhttp.New(platformhttp.Deps{
		Authenticator: actorAuthenticator{"editor": {UserID: 3, OrgID: 1, Role: authz.RoleEditor, SiteIDs: []int32{10, 11}}},
		Sites: siteRegistry{
			10: {ID: 10, OrgID: 1, PublicID: "siteaaaaaaaa", Kind: "web", TZ: time.UTC},
			11: {ID: 11, OrgID: 1, PublicID: "siteaaaaaaab", Kind: "app", TZ: time.UTC},
		},
		Alerts: service,
	})
}

func TestAppAlertKindOnWebSiteIsBadRequest(t *testing.T) {
	for _, kind := range []string{"app_new_issue", "app_issue_regressed", "app_crash_free_below", "app_issue_spike"} {
		service := &fakeAlertsService{}
		body := fmt.Sprintf(`{"kind":%q,"threshold":99,"channel_ids":[1]}`, kind)
		for _, method := range []string{http.MethodPost, http.MethodPatch} {
			path := "/api/private/sites/10/alerts"
			if method == http.MethodPatch {
				path += "/9"
			}
			response := requestAs(t, appAlertHandler(service), "editor", method, path, body)
			if response.Code != http.StatusBadRequest || service.alertCall != 0 {
				t.Fatalf("%s %s on web site: status=%d calls=%d body=%s", method, kind, response.Code, service.alertCall, response.Body.String())
			}
		}
	}
}

func TestWebAlertKindOnAppSiteIsBadRequest(t *testing.T) {
	service := &fakeAlertsService{}
	response := requestAs(t, appAlertHandler(service), "editor", http.MethodPost, "/api/private/sites/11/alerts", `{"kind":"traffic_spike","threshold":5,"channel_ids":[1]}`)
	if response.Code != http.StatusBadRequest || service.alertCall != 0 {
		t.Fatalf("status=%d calls=%d body=%s", response.Code, service.alertCall, response.Body.String())
	}
}

func TestV1AppKindsAskForAppRule(t *testing.T) {
	for _, kind := range []string{"app_new_issue", "app_issue_regressed", "app_crash_free_below", "app_issue_spike"} {
		service := &fakeAlertsService{}
		response := requestAs(t, appAlertHandler(service), "editor", http.MethodPost, "/api/private/sites/11/alerts", fmt.Sprintf(`{"kind":%q,"threshold":99,"channel_ids":[1]}`, kind))
		if response.Code != http.StatusBadRequest || service.alertCall != 0 || !strings.Contains(response.Body.String(), "use kind app_rule") {
			t.Errorf("%s: status=%d calls=%d body=%s", kind, response.Code, service.alertCall, response.Body.String())
		}
	}
}

func TestAppRuleIsPassedToTheServiceAndNotAllowedOnWebSites(t *testing.T) {
	body := `{"kind":"app_rule","name":"New crashes","rule":{"trigger":{"type":"issue","issue":{"on":["new"]}},"filters":{"kinds":["crash"]},"actions":[{"type":"channel","channel_ids":[1]}]}}`
	service := &fakeAlertsService{}
	response := requestAs(t, appAlertHandler(service), "editor", http.MethodPost, "/api/private/sites/11/alerts", body)
	in := service.alertIn
	if response.Code != http.StatusCreated || in.Kind != "app_rule" || in.Name != "New crashes" || in.Rule == nil ||
		in.Rule.Trigger.Type != "issue" || len(in.Rule.Filters.Kinds) != 1 || in.Rule.Actions[0].ChannelIDs[0] != 1 {
		t.Fatalf("status=%d input=%+v body=%s", response.Code, in, response.Body.String())
	}
	service = &fakeAlertsService{}
	response = requestAs(t, appAlertHandler(service), "editor", http.MethodPost, "/api/private/sites/10/alerts", body)
	if response.Code != http.StatusBadRequest || service.alertCall != 0 {
		t.Fatalf("rule on web site: status=%d calls=%d", response.Code, service.alertCall)
	}
}

// Issue webhooks are in the history only for who asks for them.
func TestNotificationHistoryInclude(t *testing.T) {
	for query, want := range map[string]int{"": http.StatusOK, "?include=issue_webhooks": http.StatusOK, "?include=all": http.StatusBadRequest} {
		service := &fakeAlertsService{}
		handler := platformhttp.New(platformhttp.Deps{
			Authenticator: actorAuthenticator{"admin": {UserID: 2, OrgID: 1, Role: authz.RoleAdmin}},
			Sites:         siteRegistry{10: {ID: 10, OrgID: 1, PublicID: "siteaaaaaaaa", TZ: time.UTC}},
			Alerts:        service,
		})
		response := requestAs(t, handler, "admin", http.MethodGet, "/api/private/sites/10/notification-history"+query, "")
		if response.Code != want {
			t.Errorf("%q: status=%d body=%s", query, response.Code, response.Body.String())
			continue
		}
		if want == http.StatusOK && (len(service.history) != 1 || service.history[0].IssueWebhooks != (query != "")) {
			t.Errorf("%q: filter = %+v", query, service.history)
		}
	}
}

func TestNotificationHistoryCursor(t *testing.T) {
	position, err := alerts.ParseHistoryPosition("MTc2NjU3MDQwMDEyMzQ1Ni43") // 1766570400123456.7
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		query, next string
		want        int
	}{
		{"", "null", http.StatusOK},
		{"?limit=100&cursor=" + position.String(), `"` + position.String() + `"`, http.StatusOK},
		{"?cursor=abc", "", http.StatusBadRequest},
	} {
		service := &fakeAlertsService{}
		if c.next != "null" {
			service.historyNext = &position
		}
		handler := platformhttp.New(platformhttp.Deps{
			Authenticator: actorAuthenticator{"admin": {UserID: 2, OrgID: 1, Role: authz.RoleAdmin}},
			Sites:         siteRegistry{10: {ID: 10, OrgID: 1, PublicID: "siteaaaaaaaa", TZ: time.UTC}},
			Alerts:        service,
		})
		response := requestAs(t, handler, "admin", http.MethodGet, "/api/private/sites/10/notification-history"+c.query, "")
		if response.Code != c.want {
			t.Errorf("%q: status=%d body=%s", c.query, response.Code, response.Body.String())
			continue
		}
		if c.want != http.StatusOK {
			if len(service.history) != 0 {
				t.Errorf("%q was read", c.query)
			}
			continue
		}
		var body struct {
			Next json.RawMessage `json:"next_cursor"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || string(body.Next) != c.next {
			t.Errorf("%q: next_cursor = %s, %v; want %s", c.query, body.Next, err, c.next)
		}
		after := service.history[0].After
		if (after != nil) != (c.query != "") || after != nil && *after != position {
			t.Errorf("%q: after = %v", c.query, after)
		}
	}
}
