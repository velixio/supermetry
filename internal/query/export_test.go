package query

// SetTotalsNames changes how many names of a kind a day keeps, until restore.
func SetTotalsNames(limit int) (restore func()) {
	before := totalsNames
	totalsNames = limit
	return func() { totalsNames = before }
}
