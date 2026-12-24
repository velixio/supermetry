package alerts

import (
	"encoding/base64"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

const maxHistoryCursorChars = 64

// HistoryPosition is a row of the notification history: its time and, for rows of the
// same time, its ID.
type HistoryPosition struct {
	at time.Time
	id int64
}

// positionOf says where a row stands. A webhook row stands where its last failure belongs.
func positionOf(item DeliveryRecord) HistoryPosition {
	if item.Source == SourceIssueWebhook {
		return HistoryPosition{item.UpdatedAt, item.ID}
	}
	return HistoryPosition{item.CreatedAt, item.ID}
}

func (p HistoryPosition) String() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(p.at.UnixMicro(), 10) + "." + strconv.FormatInt(p.id, 10)))
}

// ParseHistoryPosition reads what String wrote.
func ParseHistoryPosition(s string) (HistoryPosition, error) {
	bad := errors.New("cursor is invalid")
	if len(s) > maxHistoryCursorChars {
		return HistoryPosition{}, bad
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return HistoryPosition{}, bad
	}
	micros, id, _ := strings.Cut(string(raw), ".")
	at, atErr := strconv.ParseInt(micros, 10, 64)
	n, idErr := strconv.ParseInt(id, 10, 64)
	// PostgreSQL's timestamps end long before the largest int64.
	if atErr != nil || idErr != nil || at < 0 || at > math.MaxInt64/1000 || n < 0 {
		return HistoryPosition{}, bad
	}
	return HistoryPosition{time.UnixMicro(at).UTC(), n}, nil
}
