// Package httpjson answers HTTP requests with JSON.
package httpjson

import (
	"encoding/json"
	"net/http"
)

// Write answers with status and value as JSON. If value cannot be encoded, it
// writes nothing, not even the status, and returns the error: the caller can
// still answer 500. A client that went away is not an error.
func Write(w http.ResponseWriter, status int, value any) error {
	answer := &answer{w: w, status: status}
	if err := json.NewEncoder(answer).Encode(value); err != nil && !answer.started {
		return err
	}
	return nil
}

// answer sends the status with the first bytes. The encoder hands them over only
// after it has encoded the whole value, so no second copy of the value is needed.
type answer struct {
	w       http.ResponseWriter
	status  int
	started bool
}

func (a *answer) Write(p []byte) (int, error) {
	if !a.started {
		a.started = true
		a.w.Header().Set("Content-Type", "application/json")
		a.w.WriteHeader(a.status)
	}
	return a.w.Write(p)
}
