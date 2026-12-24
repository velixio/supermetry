package sentryingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
)

// Electron's crash reporter cuts a value after cutPartBytes, so the Electron SDK (its
// ElectronMinidump integration) sends the event of a crash in form fields sentry__1,
// sentry__2 and so on, cut at any place of the JSON.

const (
	eventPartPrefix = "sentry__"
	cutPartBytes    = 20320
)

// eventPartNumber returns the number of a field that holds a part of the event, or 0.
func eventPartNumber(name string) int {
	digits, ok := strings.CutPrefix(name, eventPartPrefix)
	n, err := strconv.Atoi(digits)
	if !ok || err != nil || n < 1 || n > maxMinidumpParts || digits != strconv.Itoa(n) {
		return 0
	}
	return n
}

// jsonObject reports whether data is one JSON object, and not null or a list.
func jsonObject(data []byte) bool {
	return bytes.HasPrefix(bytes.TrimLeft(data, " \t\r\n"), []byte("{")) && json.Valid(data)
}

// eventParts collects the parts in one buffer, in the order they arrive.
type eventParts struct {
	data   []byte
	places []eventPart
	seen   bool
	broken bool // more than MaxEventBytes together
}

type eventPart struct{ number, from, to int }

// read adds a part. Of two with the same number the first one counts.
func (p *eventParts) read(number int, r io.Reader, lease *bodyLease) error {
	if p.broken || slices.ContainsFunc(p.places, func(e eventPart) bool { return e.number == number }) {
		return nil
	}
	p.seen = true
	from := len(p.data)
	data, err := readGrowing(r, p.data, MaxEventBytes, lease)
	p.data = data
	if errors.Is(err, ErrTooLarge) { // its buffer is returned
		p.places, p.broken = nil, true
		return nil
	}
	p.places = append(p.places, eventPart{number, from, len(data)})
	return err
}

func (p *eventParts) drop(lease *bodyLease) {
	lease.release(int64(cap(p.data)))
	*p = eventParts{seen: p.seen}
}

// join returns the event, or nil if a part is missing or cut, or if the whole is no JSON object.
// Without a piece in the middle the rest can be JSON all the same, with a wrong text in it.
func (p *eventParts) join(lease *bodyLease) ([]byte, error) {
	inOrder := slices.IsSortedFunc(p.places, func(a, b eventPart) int { return a.number - b.number })
	slices.SortFunc(p.places, func(a, b eventPart) int { return a.number - b.number })
	for i, e := range p.places {
		if e.number != i+1 || e.to-e.from == cutPartBytes {
			p.drop(lease)
			return nil, nil
		}
	}
	if !inOrder {
		if err := lease.reserve(int64(len(p.data))); err != nil {
			return nil, err
		}
		sorted := make([]byte, 0, len(p.data))
		for _, e := range p.places {
			sorted = append(sorted, p.data[e.from:e.to]...)
		}
		lease.release(int64(cap(p.data)))
		p.data = sorted
	}
	if len(p.places) == 0 || !jsonObject(p.data) {
		p.drop(lease)
		return nil, nil
	}
	return p.data, nil
}
