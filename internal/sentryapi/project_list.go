package sentryapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
)

// projectList is a "projects" request field. Sentry clients send project
// slugs as strings, but sentry-cli sends numeric project ids as JSON numbers
// when SENTRY_PROJECT is a number, so both forms are accepted and every entry
// is kept as its string form for resolveProjects.
type projectList []string

const (
	maxProjects    = 1000 // that one request can name
	maxProjectName = 200  // bytes
)

var (
	errTooManyProjects = errors.New("too many projects")
	errLongProject     = errors.New("a project name is too long")
)

func (p *projectList) UnmarshalJSON(data []byte) error {
	*p = nil
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	*p = projectList{}
	return eachElement(data, func(item []byte) (bool, error) {
		if len(*p) == maxProjects {
			return false, errTooManyProjects
		}
		var s string
		if json.Unmarshal(item, &s) != nil {
			var n float64
			if err := json.Unmarshal(item, &n); err != nil || n != math.Trunc(n) || math.Abs(n) > 1<<53 {
				return false, errors.New("projects must be strings or integers")
			}
			s = strconv.FormatInt(int64(n), 10)
		}
		if len(s) > maxProjectName {
			return false, errLongProject
		}
		*p = append(*p, s)
		return true, nil
	})
}
