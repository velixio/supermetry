package api

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"supermetry/internal/csvsafe"
	"supermetry/internal/querylimit"
	"supermetry/internal/reqlog"
)

const (
	csvPageSize = 1000
	csvMaxRows  = 100000
)

func writeCSV(w http.ResponseWriter, response QueryResponse, filename string) {
	writeCSVHeaders(w, response, filename)
	writer := csv.NewWriter(w)
	writer.UseCRLF = true
	writeCSVRows(writer, response.Columns, response.Rows, true)
	writer.Flush()
}

func streamQueryCSV(w http.ResponseWriter, r *http.Request, service queryService, request QueryRequest, filename string) {
	// Cursor exports can legitimately outlive the server-wide write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	writer := csv.NewWriter(w)
	writer.UseCRLF = true
	ctx := querylimit.Patient(r.Context())
	written := 0
	header := true
	limit := csvPageSize
	request.Limit = &limit
	for written < csvMaxRows {
		response, err := service.Query(ctx, request)
		if err != nil {
			if written == 0 {
				writeQueryError(w, r, err)
				return
			}
			reqlog.Failure(w, r, "CSV export stopped early", err)
			// The status is already sent. A response that ends without its last
			// chunk tells the client that the file is incomplete.
			panic(http.ErrAbortHandler)
		}
		if header {
			// Nobody knows yet how many rows there are, only where the file ends.
			w.Header().Set("X-Supermetry-Row-Limit", strconv.Itoa(csvMaxRows))
			writeCSVHeaders(w, response, filename)
		}
		rows := response.Rows
		if remaining := csvMaxRows - written; len(rows) > remaining {
			rows = rows[:remaining]
		}
		writeCSVRows(writer, response.Columns, rows, header)
		header = false
		written += len(rows)
		writer.Flush()
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if response.NextCursor == nil || len(rows) == 0 {
			return
		}
		request.Cursor = response.NextCursor
	}
}

// Privacy metadata has already been validated by the anonymous query wrapper.
// CSV keeps the existing table shape; headers and the filename declare its scope.
func writeCSVHeaders(w http.ResponseWriter, response QueryResponse, filename string) {
	if scope := response.Meta.Privacy; scope != nil {
		w.Header().Set("X-Supermetry-Privacy-Scope", "verified-only")
		w.Header().Set("X-Supermetry-Privacy-Path-Sanitizer-Version", strconv.Itoa(scope.PathSanitizerVersion))
		w.Header().Set("X-Supermetry-Privacy-Policy-Id", scope.PolicyId)
		w.Header().Set("X-Supermetry-Privacy-Unverified-Excluded", strconv.FormatBool(scope.UnverifiedExcluded))
		w.Header().Set("X-Supermetry-Privacy-Imports-Excluded", strconv.FormatBool(scope.ImportsExcluded))
		filename = strings.TrimSuffix(filename, ".csv") + "-verified-only.csv"
	}
	if day := response.Meta.CohortAvailableFrom; day != nil {
		w.Header().Set("X-Supermetry-Cohort-Available-From", day.Format(time.DateOnly))
	}
	if grouped := response.Meta.NamesGrouped; grouped != nil && *grouped {
		w.Header().Set("X-Supermetry-Names-Grouped", "true")
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
}

func writeCSVRows(writer *csv.Writer, columns []string, rows []map[string]any, header bool) {
	if header {
		_ = writer.Write(columns)
	}
	record := make([]string, len(columns))
	for _, row := range rows {
		for index, column := range columns {
			record[index] = csvValue(row[column])
		}
		_ = writer.Write(record)
	}
}

func csvFilename(site, endpoint, from, to string) string {
	return filenamePart(site) + "-" + endpoint + "-" + from + "-" + to + ".csv"
}

func filenamePart(value string) string {
	return strings.Map(func(char rune) rune {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("._-", char) {
			return char
		}
		return '_'
	}, value)
}

func csvValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return csvsafe.Cell(typed)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(typed), 'f', -1, 32)
	case int:
		return strconv.Itoa(typed)
	case int32:
		return strconv.FormatInt(int64(typed), 10)
	case int64:
		return strconv.FormatInt(typed, 10)
	case bool:
		return strconv.FormatBool(typed)
	default:
		return fmt.Sprint(typed)
	}
}
