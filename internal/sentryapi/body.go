package sentryapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"supermetry/internal/intakeshare"
)

// A release request has at most maxReleaseBody bytes, maxCommitsPerPut commits,
// maxRefsPerPut refs and maxProjects projects. The lists are limited while they are read.

const (
	// largeBody is the size of a release body above which its request needs a place.
	largeBody = 1 << 20
	// largeBodies is the number of places, of which one organization gets one at a network
	// address. A body takes up to one and a half times maxReleaseBody while it is read, and
	// up to three times while it is parsed, if it is one long text.
	largeBodies     = 2
	largeBodyWait   = 3 * time.Second
	firstBodyBuffer = 64 << 10
)

var (
	errNoPlace = errors.New("too many large requests")
	errNotUTF8 = errors.New("the body is not valid UTF-8")
)

// eachElement calls visit with the text of each element of a JSON list until it returns
// false. The JSON is valid, as in every call of UnmarshalJSON. It copies nothing.
func eachElement(list []byte, visit func(element []byte) (more bool, err error)) error {
	list = bytes.TrimSpace(list)
	if bytes.Equal(list, []byte("null")) {
		return nil
	}
	if len(list) == 0 || list[0] != '[' {
		return errors.New("not a list")
	}
	depth, start := 0, 1
	for i := 1; i < len(list); i++ {
		switch c := list[i]; {
		case c == '"':
			for i++; i < len(list) && list[i] != '"'; i++ {
				if list[i] == '\\' {
					i++
				}
			}
		case c == '[' || c == '{':
			depth++
		case depth > 0 && (c == ']' || c == '}'):
			depth--
		case depth == 0 && (c == ',' || c == ']'):
			if element := bytes.TrimSpace(list[start:i]); len(element) > 0 {
				if more, err := visit(element); err != nil || !more {
					return err
				}
			}
			start = i + 1
		}
	}
	return nil
}

// readRelease reads the body of a release PUT. A large one needs a place until it is
// parsed. What is kept after that has short texts: the lists shorten or refuse theirs while
// they are parsed, the version in the body is not used, and validate, which comes next,
// refuses other long fields. The server's read timeout is the only limit for the time of an
// upload, also of one that has a place: a shorter one would refuse slow connections.
func (h *Handler) readRelease(w http.ResponseWriter, r *http.Request, c *call, body *releaseBody) bool {
	client := intakeshare.ClientOf(r, h.deps.TrustedProxies, strconv.FormatInt(c.orgID, 10))
	placed := false
	defer func() {
		if placed {
			h.large.Give(client, 1)
		}
	}()
	raw, err := intakeshare.ReadGrowing(http.MaxBytesReader(w, r.Body, maxReleaseBody), nil, firstBodyBuffer, 2, maxReleaseBody, func(size int64) error {
		if size > largeBody && !placed {
			if placed = h.large.Wait(r.Context(), client, 1, largeBodyWait); !placed {
				return errNoPlace
			}
		}
		return nil
	}, func(int64) {})
	if errors.Is(err, errNoPlace) {
		w.Header().Set("Retry-After", "10")
		writeDetail(w, http.StatusServiceUnavailable, "too many large requests, retry shortly")
		return false
	}
	if err == nil && !utf8.Valid(raw) { // the decoder would accept it
		err = errNotUTF8
	}
	if err == nil {
		err = json.Unmarshal(raw, body)
		body.Version = ""
	}
	return decoded(w, err)
}

// decoded reports whether a body was read without an error, and answers the request if not.
func decoded(w http.ResponseWriter, err error) bool {
	tooLarge := (*http.MaxBytesError)(nil)
	switch {
	case err == nil:
		return true
	case errors.As(err, &tooLarge), errors.Is(err, intakeshare.ErrTooLarge):
		writeDetail(w, http.StatusRequestEntityTooLarge, "request body is too large")
	case intakeshare.Slow(err):
		writeDetail(w, http.StatusRequestTimeout, "the request body arrived too slowly")
	case errors.Is(err, errTooManyProjects), errors.Is(err, errLongProject):
		writeDetail(w, http.StatusBadRequest, err.Error())
	default:
		writeDetail(w, http.StatusBadRequest, "invalid JSON body")
	}
	return false
}
