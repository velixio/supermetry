package sentryingest

import "supermetry/internal/appingest"

// attachThreadStack finds the stack of an event whose exceptions carry none.
// SDKs send it under "threads" for messages (Python, Go, and a Go panic with a
// string) and for some crashes, or as the event's own "stacktrace". The frames
// go through parseStack like an exception's, so they are bounded and scrubbed
// the same way, and only the chosen thread is read. An event without exceptions
// gets an entry that only holds the stack.
func attachThreadStack(excs []appingest.Exception, m map[string]any, hasRules bool) []appingest.Exception {
	for _, ex := range excs {
		if len(ex.Frames) > 0 {
			return excs
		}
	}
	at := len(excs) - 1 // the exception that was thrown last
	var owner string
	if raw := asList(m["exception"]); len(raw) > 0 {
		owner = userIDString(asMap(raw[len(raw)-1])["thread_id"])
	}
	thread, stack := pickThread(asList(m["threads"]), owner)
	budget := newStackBudget(hasRules) // no exception has frames, so nothing is used yet
	frames := parseStack(stack, true, budget)
	if len(frames) == 0 {
		if frames = parseStack(m["stacktrace"], true, budget); len(frames) == 0 {
			return excs
		}
		thread = &appingest.Thread{}
	}
	if at < 0 {
		return []appingest.Exception{{Frames: frames, Thread: thread, ForMessage: true}}
	}
	excs[at].Frames, excs[at].Thread = frames, thread
	return excs
}

// pickThread chooses among the threads that have frames: the crashed one, then
// the one the exception names, then the current one, then the only one. With
// several threads and none of these marks there is no telling which one the
// event is about, so none is taken.
func pickThread(threads []any, owner string) (*appingest.Thread, any) {
	var best map[string]any
	rank, withFrames := 0, 0
	for _, t := range threads {
		tm := asMap(t)
		if len(asList(asMap(tm["stacktrace"])["frames"])) == 0 {
			continue
		}
		withFrames++
		r := 1
		if on, _ := tm["crashed"].(bool); on {
			r = 4
		} else if owner != "" && userIDString(tm["id"]) == owner {
			r = 3
		} else if on, _ := tm["current"].(bool); on {
			r = 2
		}
		if r > rank {
			best, rank = tm, r
		}
	}
	if best == nil || (rank == 1 && withFrames > 1) {
		return nil, nil
	}
	crashed, _ := best["crashed"].(bool)
	return &appingest.Thread{ID: scrubClip(userIDString(best["id"]), 32), Name: scrubClip(str(best["name"]), 64), Crashed: crashed}, best["stacktrace"]
}
