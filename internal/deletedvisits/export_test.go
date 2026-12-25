package deletedvisits

import "time"

// SetNow replaces the clock.
func (f *Follower) SetNow(now func() time.Time) { f.now = now }
