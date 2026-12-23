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

// oldBuildOf is the entry for a release of g, which is resolved in a release.
func oldBuildOf(g *issueGroup, release string) oldBuild {
	return oldBuild{g.id, *g.resolvedIn, g.resolvedNext, release}
}

// known returns the entries for groups that hold now. A batch asks once: an entry that
// ends in the middle of it would be neither read nor known.
func (o *oldBuilds) known(groups []*issueGroup) map[oldBuild]bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	now, known := o.now(), map[oldBuild]bool{}
	for _, g := range groups {
		if g.resolvedIn == nil {
			continue
		}
		for r := range g.releases {
			if key := oldBuildOf(g, r); now.Before(o.until[key]) {
				known[key] = true
			}
		}
	}
	return known
}

// add remembers builds after a look. Their batch must be committed: what a transaction
// saw that was rolled back never was.
func (o *oldBuilds) add(builds []oldBuild) {
	o.mu.Lock()
	defer o.mu.Unlock()
	until := o.now().Add(oldBuildsKept)
	for _, b := range builds {
		if len(o.until) >= maxOldBuilds {
			clear(o.until) // rare: they are read again
		}
		o.until[b] = until
	}
}
