package health

import "sync"

// WriterState says why a writer of website statistics cannot store its rows.
type WriterState string

const (
	WriterFine       WriterState = "none"
	WriterPermission WriterState = "permission" // PostgreSQL refuses the access
	WriterPartition  WriterState = "partition"  // a missing partition cannot be made for now
	WriterDatabase   WriterState = "database"   // anything else, such as a lost connection
)

var writers struct {
	sync.Mutex
	states map[string]WriterState
}

// SetWriterProblem sets the state of one kind of rows.
func SetWriterProblem(rows string, state WriterState) {
	writers.Lock()
	defer writers.Unlock()
	if state == WriterFine {
		delete(writers.states, rows)
		return
	}
	if writers.states == nil {
		writers.states = map[string]WriterState{}
	}
	writers.states[rows] = state
}

// WriterProblem is the state of all writers together. The one that an
// administrator can act on best comes first.
func WriterProblem() WriterState {
	writers.Lock()
	defer writers.Unlock()
	found := map[WriterState]bool{}
	for _, state := range writers.states {
		found[state] = true
	}
	for _, state := range []WriterState{WriterPermission, WriterPartition, WriterDatabase} {
		if found[state] {
			return state
		}
	}
	return WriterFine
}

func writerBlocked() float64 {
	if WriterProblem() == WriterFine {
		return 0
	}
	return 1
}
