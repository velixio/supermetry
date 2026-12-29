// Package refusedhosts remembers, in the memory of this server only, from which host names
// events of a project were refused. Anybody can send events with any host name, so the
// memory is bounded and random names cannot push out one that comes often.
package refusedhosts

import (
	"context"
	"hash/maphash"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// MaxNames is how many names of one project are kept.
	MaxNames = 5
	// Lifetime is how long a name is kept after its last refused event.
	Lifetime = 24 * time.Hour

	maxProjects   = 1_000
	maxNameLength = 253
	sweepEvery    = 5 * time.Minute

	// The counters hold no names. Four rows of 512 keep the estimate of a name close to its
	// real number while very many other names come in, and cost 4 KiB for a project.
	rows       = 4
	columnBits = 9
	columns    = 1 << columnBits
	ageAt      = 60_000 // halve all counters before one overflows
)

// Host is one refused name.
type Host struct {
	Name     string    `json:"host"`
	LastSeen time.Time `json:"last_seen_at"`
}

type entry struct {
	name  string
	count uint16
	seen  time.Time
}

type project struct {
	mu       sync.Mutex
	counters [rows][columns]uint16
	entries  [MaxNames]entry // an empty name is a free place
}

// Recorder keeps the names. A nil Recorder records nothing.
type Recorder struct {
	seed     maphash.Seed // random, so that nobody can choose names that share counters
	mu       sync.RWMutex
	projects map[int32]*project
}

// New returns an empty recorder.
func New() *Recorder {
	return &Recorder{seed: maphash.MakeSeed(), projects: map[int32]*project{}}
}

// Record notes one refused event. It never waits: when another request notes a name of the
// same project at this moment, this one is left out. host must be in lower case.
func (r *Recorder) Record(siteID int32, host string, now time.Time) {
	if r == nil || siteID <= 0 || !Valid(host) {
		return
	}
	r.mu.RLock()
	p := r.projects[siteID]
	full := len(r.projects) >= maxProjects
	r.mu.RUnlock()
	if p == nil {
		if full {
			return
		}
		r.mu.Lock()
		if p = r.projects[siteID]; p == nil {
			if len(r.projects) >= maxProjects {
				r.mu.Unlock()
				return
			}
			p = &project{}
			r.projects[siteID] = p
		}
		r.mu.Unlock()
	}
	if !p.mu.TryLock() {
		return
	}
	defer p.mu.Unlock()
	p.note(maphash.String(r.seed, host), host, now)
}

func (p *project) note(hash uint64, host string, now time.Time) {
	count := p.add(hash)
	place := 0
	for i := range p.entries {
		e := &p.entries[i]
		if e.name == host {
			e.count, e.seen = max(e.count, count), now
			return
		}
		if e.name != "" && now.Sub(e.seen) >= Lifetime {
			*e = entry{}
		}
		if rank(e) < rank(&p.entries[place]) {
			place = i
		}
	}
	// A new name takes the place of another only when it came more often.
	if p.entries[place].name == "" || count > p.entries[place].count {
		p.entries[place] = entry{name: strings.Clone(host), count: count, seen: now} // host is a part of the request
	}
}

func rank(e *entry) int {
	if e.name == "" {
		return -1
	}
	return int(e.count)
}

// add counts the name and returns an estimate that is never too low.
func (p *project) add(hash uint64) uint16 {
	var cells [rows]*uint16
	lowest := uint16(1<<16 - 1)
	// Use a separate group of bits for each row. A shared starting
	// column and stride made unrelated names share all four counters.
	for row := range rows {
		cells[row] = &p.counters[row][hash%columns]
		hash >>= columnBits
		lowest = min(lowest, *cells[row])
	}
	for _, cell := range cells {
		if *cell == lowest { // only the lowest: the others already count other names too
			*cell++
		}
	}
	if lowest+1 >= ageAt {
		p.age()
	}
	return lowest + 1
}

func (p *project) age() {
	for row := range p.counters {
		for i := range p.counters[row] {
			p.counters[row][i] /= 2
		}
	}
	for i := range p.entries {
		p.entries[i].count /= 2
	}
}

// List returns the names of a project, the most frequent first.
func (r *Recorder) List(siteID int32, now time.Time) []Host {
	hosts := []Host{}
	if r == nil {
		return hosts
	}
	r.mu.RLock()
	p := r.projects[siteID]
	r.mu.RUnlock()
	if p == nil {
		return hosts
	}
	p.mu.Lock()
	entries := p.entries
	p.mu.Unlock()
	slices.SortStableFunc(entries[:], func(a, b entry) int { return rank(&b) - rank(&a) })
	for _, e := range entries {
		if e.name != "" && now.Sub(e.seen) < Lifetime {
			hosts = append(hosts, Host{Name: e.name, LastSeen: e.seen.UTC()})
		}
	}
	return hosts
}

// Sweep deletes old names, and the counters of projects that have no name left.
func (r *Recorder) Sweep(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for siteID, p := range r.projects {
		p.mu.Lock()
		left := false
		for i := range p.entries {
			if e := &p.entries[i]; e.name != "" && now.Sub(e.seen) >= Lifetime {
				*e = entry{}
			}
			left = left || p.entries[i].name != ""
		}
		p.mu.Unlock()
		if !left {
			delete(r.projects, siteID)
		}
	}
}

// Run deletes old names until ctx ends.
func (r *Recorder) Run(ctx context.Context, now func() time.Time) error {
	ticker := time.NewTicker(sweepEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			r.Sweep(now())
		}
	}
}

// Valid reports whether host can be the public name of a website: lower case, with a dot,
// no IP address and no name of a local network.
func Valid(host string) bool {
	if len(host) > maxNameLength || !strings.Contains(host, ".") {
		return false
	}
	label := 0 // the length of the label at hand
	for i := 0; i < len(host); i++ {
		switch c := host[i]; {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			label++
		case c == '-' && label > 0:
			label++
		case c == '.' && label > 0 && host[i-1] != '-':
			label = 0
		default:
			return false
		}
		if label > 63 {
			return false
		}
	}
	if label == 0 || host[len(host)-1] == '-' {
		return false
	}
	// No top-level domain begins with a digit; an IP address does, also in its odd forms.
	if first := host[len(host)-label]; first >= '0' && first <= '9' {
		return false
	}
	for _, local := range [...]string{".localhost", ".local", ".localdomain", ".internal", ".lan", ".home.arpa"} {
		if strings.HasSuffix(host, local) {
			return false
		}
	}
	return true
}
