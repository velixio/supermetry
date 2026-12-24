// Package ingest validates and accepts analytics intake requests.
package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	identifyEvent     = "identify"
	maxBodyBytes      = 8 << 10
	maxProps          = 30
	maxKeyBytes       = 300
	maxValueBytes     = 2000
	maxURLBytes       = 2000
	maxSiteBytes      = 300
	maxEventNameBytes = 300
	maxEventIDBytes   = 64
	// Profile caps count characters, matching the tracker and the
	// profiles.external_id CHECK; the body cap bounds their byte size.
	maxProfileIDChars  = 128
	maxTraits          = 20
	maxTraitKeyChars   = 64
	maxTraitValueChars = 256
	// One report covers the time on a page since the last one.
	maxEngagementMS = 24 * 60 * 60 * 1000
)

var webVitalCaps = map[string]uint64{"lcp": 60000, "cls": 10000, "inp": 60000, "fcp": 60000, "ttfb": 60000}

var errInvalidHeatmap = errors.New("invalid heatmap payload")

// Payload is the public event intake format. Unknown JSON fields are ignored,
// in particular any client-supplied visitor or session identifiers.
type Payload struct {
	ID              string            `json:"-"`
	TimestampMS     *int64            `json:"-"`
	Version         *int              `json:"-"`
	Site            string            `json:"site"`
	Name            string            `json:"name"`
	URL             string            `json:"url"`
	Referrer        string            `json:"referrer"`
	ScreenWidth     int               `json:"screen_width"`
	Props           map[string]string `json:"props"`
	EngagementMS    int               `json:"engagement_ms"`
	ScrollPct       int               `json:"scroll_pct"`
	Revenue         json.RawMessage   `json:"revenue"`
	RevenueMicros   int64             `json:"-"`
	RevenueCurrency string            `json:"-"`
	RevenueInvalid  bool              `json:"-"`
	propsTruncated  bool
	profileID       json.RawMessage
	traits          json.RawMessage
	Clicks          [][2]int `json:"clicks"`
	DocHeight       int      `json:"doc_h"`
	ViewportWidth   int      `json:"vw"`
}

// ParsePayload decodes and bounds an intake payload. It deliberately returns
// non-specific errors so request data never appears in a response or log.
func ParsePayload(body []byte) (Payload, error) {
	var decoded struct {
		Payload
		ID        json.RawMessage `json:"id"`
		Timestamp json.RawMessage `json:"ts"`
		Version   json.RawMessage `json:"v"`
		Props     json.RawMessage `json:"props"`
		ProfileID json.RawMessage `json:"profile_id"`
		Traits    json.RawMessage `json:"traits"`
	}
	if len(body) == 0 || len(body) > maxBodyBytes || !utf8.Valid(body) {
		return Payload{}, errors.New("invalid payload")
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return Payload{}, errors.New("invalid payload")
	}
	payload := decoded.Payload
	if len(decoded.ID) != 0 {
		if err := json.Unmarshal(decoded.ID, &payload.ID); err != nil || !validEventID(payload.ID) {
			return Payload{}, errors.New("invalid payload")
		}
	}
	if len(decoded.Timestamp) != 0 {
		var timestamp int64
		if err := json.Unmarshal(decoded.Timestamp, &timestamp); err != nil || bytes.Equal(bytes.TrimSpace(decoded.Timestamp), []byte("null")) {
			return Payload{}, errors.New("invalid payload")
		}
		payload.TimestampMS = &timestamp
	}
	if len(decoded.Version) != 0 {
		var version int
		if err := json.Unmarshal(decoded.Version, &version); err != nil || version != 1 {
			return Payload{}, errors.New("invalid payload")
		}
		payload.Version = &version
	}
	payload.profileID = decoded.ProfileID
	payload.traits = decoded.Traits
	props, propsTruncated, err := normalizeProps(decoded.Props)
	if err != nil {
		return Payload{}, errors.New("invalid payload")
	}
	payload.Props, payload.propsTruncated = props, propsTruncated
	if !validText(payload.Site, maxSiteBytes) ||
		!validText(payload.Name, maxEventNameBytes) ||
		!validText(payload.URL, maxURLBytes) ||
		!validText(payload.Referrer, maxValueBytes) {
		return Payload{}, errors.New("invalid payload")
	}
	payload.normalizeWebVitals()
	for key, value := range payload.Props {
		if key == "" || !validText(key, maxKeyBytes) || !validText(value, maxValueBytes) {
			return Payload{}, errors.New("invalid payload")
		}
	}
	if payload.ScreenWidth < 0 || payload.ScreenWidth > math.MaxInt16 ||
		payload.EngagementMS < 0 || payload.EngagementMS > math.MaxInt32 ||
		payload.ScrollPct < 0 || payload.ScrollPct > 100 {
		return Payload{}, errors.New("invalid payload")
	}
	payload.EngagementMS = min(payload.EngagementMS, maxEngagementMS)
	if payload.Name == "heatmap" && !validHeatmap(payload) {
		return payload, errInvalidHeatmap
	}
	payload.normalizeRevenue()
	return payload, nil
}

func normalizeProps(raw json.RawMessage) (map[string]string, bool, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, false, nil
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil || values == nil {
		return nil, false, errors.New("invalid props")
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	truncated := len(keys) > maxProps
	if truncated {
		keys = keys[:maxProps]
	}
	props := make(map[string]string, len(keys))
	for _, key := range keys {
		value, err := normalizePropValue(values[key])
		if err != nil {
			return nil, false, err
		}
		props[key] = value
	}
	return props, truncated, nil
}

func normalizePropValue(raw json.RawMessage) (string, error) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return "", err
	}
	switch value := value.(type) {
	case string:
		return value, nil
	case json.Number:
		return value.String(), nil
	case bool:
		return strconv.FormatBool(value), nil
	default:
		return "", errors.New("prop value must be a string, number, or boolean")
	}
}

func validEventID(value string) bool {
	if len(value) == 0 || len(value) > maxEventIDBytes {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') &&
			(c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// Identity validates the optional profile fields after site lookup. Disabled
// sites deliberately treat their contents as opaque so malformed identity
// data cannot prevent an otherwise valid anonymous event.
func (p Payload) Identity(profilesEnabled bool) (string, map[string]string, bool, error) {
	supplied := len(p.profileID) != 0 || len(p.traits) != 0
	if !profilesEnabled {
		return "", nil, supplied, nil
	}
	if !supplied {
		if p.Name == identifyEvent {
			return "", nil, false, errors.New("invalid payload")
		}
		return "", nil, false, nil
	}
	if len(p.profileID) == 0 {
		return "", nil, true, errors.New("invalid payload")
	}
	var externalID string
	if err := json.Unmarshal(p.profileID, &externalID); err != nil || externalID == "" || !validChars(externalID, maxProfileIDChars) {
		return "", nil, true, errors.New("invalid payload")
	}
	if len(p.traits) == 0 {
		return externalID, nil, true, nil
	}
	if p.Name != identifyEvent {
		return "", nil, true, errors.New("invalid payload")
	}
	var traits map[string]string
	if err := json.Unmarshal(p.traits, &traits); err != nil || traits == nil || len(traits) > maxTraits {
		return "", nil, true, errors.New("invalid payload")
	}
	for key, value := range traits {
		if key == "" || !validChars(key, maxTraitKeyChars) || !validChars(value, maxTraitValueChars) {
			return "", nil, true, errors.New("invalid payload")
		}
	}
	return externalID, traits, true, nil
}

func validHeatmap(payload Payload) bool {
	if len(payload.Clicks) == 0 || len(payload.Clicks) > 200 ||
		payload.DocHeight < 0 || payload.DocHeight > 100000 ||
		payload.ViewportWidth < 0 || payload.ViewportWidth > 10000 {
		return false
	}
	for _, click := range payload.Clicks {
		if click[0] < 0 || click[0] > 1000 || click[1] < 0 || click[1] > 100000 {
			return false
		}
	}
	return true
}

func (p *Payload) normalizeWebVitals() {
	if p.Name != "Web Vitals" {
		return
	}
	for metric, cap := range webVitalCaps {
		value, ok := p.Props[metric]
		if !ok {
			continue
		}
		if value == "" {
			delete(p.Props, metric)
			continue
		}
		for i := range len(value) {
			if value[i] < '0' || value[i] > '9' {
				delete(p.Props, metric)
				break
			}
		}
		if _, ok := p.Props[metric]; !ok {
			continue
		}
		parsed, err := strconv.ParseUint(value, 10, 64)
		if err != nil || parsed > cap {
			delete(p.Props, metric)
		}
	}
}

func (p *Payload) normalizeRevenue() {
	if len(p.Revenue) == 0 || bytes.Equal(bytes.TrimSpace(p.Revenue), []byte("null")) || p.Name == "pageview" || p.Name == "engagement" {
		p.Revenue = nil
		return
	}
	var revenue struct {
		Amount   json.RawMessage `json:"amount"`
		Currency string          `json:"currency"`
	}
	if err := json.Unmarshal(p.Revenue, &revenue); err != nil {
		p.Revenue = nil
		p.RevenueInvalid = true
		return
	}
	micros, ok := parseRevenueMicros(revenue.Amount)
	if !ok || (revenue.Currency != "" && !validCurrency(revenue.Currency)) {
		p.Revenue = nil
		p.RevenueInvalid = true
		return
	}
	p.RevenueMicros = micros
	p.RevenueCurrency = revenue.Currency
}

func parseRevenueMicros(raw json.RawMessage) (int64, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0, false
	}
	text := string(raw)
	if raw[0] == '"' {
		if err := json.Unmarshal(raw, &text); err != nil {
			return 0, false
		}
	}
	mantissa := text
	exponent := 0
	if index := strings.IndexAny(text, "eE"); index >= 0 {
		if strings.IndexAny(text[index+1:], "eE") >= 0 {
			return 0, false
		}
		mantissa = text[:index]
		var err error
		exponent, err = strconv.Atoi(text[index+1:])
		if err != nil || exponent < -100 || exponent > 100 {
			return 0, false
		}
	}
	parts := strings.Split(mantissa, ".")
	if len(parts) > 2 || parts[0] == "" || len(parts) == 2 && (parts[1] == "" || len(parts[1]) > 6) {
		if len(parts) != 2 || exponent == 0 || parts[0] == "" || parts[1] == "" {
			return 0, false
		}
	}
	for _, part := range parts {
		for i := range len(part) {
			if part[i] < '0' || part[i] > '9' {
				return 0, false
			}
		}
	}
	digits := strings.TrimLeft(strings.Join(parts, ""), "0")
	if digits == "" {
		return 0, false
	}
	fractionDigits := 0
	if len(parts) == 2 {
		fractionDigits = len(parts[1])
	}
	scale := 6 + exponent - fractionDigits
	if scale < 0 {
		trim := -scale
		if trim > len(digits) || strings.Trim(digits[len(digits)-trim:], "0") != "" {
			return 0, false
		}
		digits = digits[:len(digits)-trim]
		scale = 0
	}
	if digits == "" || len(digits)+scale > 19 {
		return 0, false
	}
	value, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		return 0, false
	}
	for range scale {
		if value > 1_000_000_000_000_000_000/10 {
			return 0, false
		}
		value *= 10
	}
	if value == 0 || value > 1_000_000_000_000_000_000 {
		return 0, false
	}
	micros := value
	return int64(micros), micros > 0
}

func validCurrency(currency string) bool {
	if len(currency) != 3 {
		return false
	}
	for i := range len(currency) {
		if currency[i] < 'A' || currency[i] > 'Z' {
			return false
		}
	}
	return true
}

func validChars(value string, maxChars int) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= maxChars
}

func validText(value string, maxBytes int) bool {
	return len(value) <= maxBytes && utf8.ValidString(value)
}
