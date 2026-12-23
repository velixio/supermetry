package appingest

import (
	"sync"
	"time"
)

const (
	oldBuildsKept = time.Minute
	maxOldBuilds  = 4096
)

// oldBuild is a release whose events do not reopen an issue resolved in fix.
type oldBuild struct {
	issue   int64
	fix     string
	next    bool // resolved in the release after fix
	release string
}

// oldBuilds remembers for a short time which releases did not reopen a resolved issue
// if that took a look at the stored events. An old build in use sends events all the
// time, and each batch would look again.
//
// The answer also holds if the issue is reopened and resolved again: with another
// release that is another entry, and with the same one the release was seen before the
// second resolution all the more.
type oldBuilds struct {
	now func() time.Time

	mu    sync.Mutex
	until map[oldBuild]time.Time
}

func newOldBuilds() *oldBuilds {
	return &oldBuilds{now: time.Now, until: map[oldBuild]time.Time{}}
}

func (o *oldBuilds) has(g *issueGroup, release string) bool {
	if g.resolvedIn == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.now().Before(o.until[oldBuild{g.id, *g.resolvedIn, g.resolvedNext, release}])
}

// add remembers the releases of g that needed a look.
func (o *oldBuilds) add(g *issueGroup) {
	if g.resolvedIn == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.now()
	for r := range g.releases {
		key := oldBuild{g.id, *g.resolvedIn, g.resolvedNext, r}
		if !needsTimes(g, r) || now.Before(o.until[key]) {
			continue
		}
		if len(o.until) >= maxOldBuilds {
			clear(o.until) // rare: they are read again
		}
		o.until[key] = now.Add(oldBuildsKept)
	}
}
