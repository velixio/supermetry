package auth

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"supermetry/internal/platform/mail"
)

const (
	mailQueueSize    = 100
	mailPreparers    = 2
	mailSenders      = 4
	mailSendTimeout  = 2 * time.Minute
	mailStoreTimeout = 5 * time.Second

	// One client or one user can add this many jobs in mailOwnerWindow, which is
	// longer than a job can take. Every job counts for the whole time, so that the
	// limit does not depend on what became of the others, and the client may be told.
	mailOwnerJobs   = 20
	mailOwnerWindow = 8 * time.Minute
	mailOwnersKept  = 10_000
)

// mailRetryWaits are the pauses before the second and the third try.
var mailRetryWaits = []time.Duration{10 * time.Second, time.Minute}

// mailQueue sends emails that no request waits for. It belongs to one process and
// is in memory only: what is left when the process ends is lost, and the person asks
// again. With several servers each has its own. Addresses never go to the log.
//
// A job is prepared (looked up in the database) and sent by different goroutines, so
// one that turns out to need no email never waits for the mail server. Between two
// tries a job has a place in the queue, but no sender.
type mailQueue struct {
	mu        sync.Mutex
	unready   []*mailJob
	ready     []*mailJob
	pausing   map[*mailJob]*time.Timer
	keys      map[string]bool // every job that is not done
	owners    map[string]int  // jobs of a client or a user in mailOwnerWindow
	counted   []countedJob    // the same, oldest first
	preparing int
	sending   int
	closed    bool

	context context.Context
	cancel  context.CancelFunc
	idle    sync.WaitGroup // one for each job
}

type countedJob struct {
	owner string
	at    time.Time
}

type mailJob struct {
	// kind and key name the job. The same two count once until the job is done.
	kind, key string
	// client and user are who it is for. Empty ones do not count.
	client, user string
	sender       mail.Sender
	// prepare writes the email, or returns false when there is none to send.
	prepare func(context.Context) (mail.Message, bool)
	// lost runs when a prepared email was given up, and when there was no place for
	// the job. It may be nil.
	lost func(context.Context)

	message mail.Message
	tries   int
}

func newMailQueue() *mailQueue {
	ctx, cancel := context.WithCancel(context.Background())
	return &mailQueue{
		pausing: map[*mailJob]*time.Timer{}, keys: map[string]bool{}, owners: map[string]int{},
		context: ctx, cancel: cancel,
	}
}

// MailLimitError is an ErrRateLimited of a client that asked for too many emails.
type MailLimitError struct{ RetryAfter time.Duration }

func (*MailLimitError) Error() string { return "too many emails of one client" }
func (*MailLimitError) Unwrap() error { return ErrRateLimited }

// add queues a job. The only error is a MailLimitError, which says nothing about an
// account: it comes before the look at the job, and depends on the number of requests
// only. When there is no place for another reason, a line in the log is all, because
// the answer to the request must not depend on it.
func (q *mailQueue) add(job *mailJob) error {
	job.key = job.kind + "\x00" + job.key
	q.mu.Lock()
	wait, allowed := q.count(job.client, job.user, time.Now())
	if wait > 0 {
		q.mu.Unlock()
		slog.Warn("email not queued", "kind", job.kind, "reason", "too many of one client")
		return &MailLimitError{RetryAfter: wait}
	}
	if q.keys[job.key] {
		q.mu.Unlock()
		return nil
	}
	reason := ""
	switch {
	case !allowed:
		reason = "too many of one user"
	case q.closed:
		reason = "the server stops"
	case len(q.keys) >= mailQueueSize:
		reason = "too many are waiting"
	}
	if reason == "" {
		q.keys[job.key] = true
		q.idle.Add(1)
		q.unready = append(q.unready, job)
		q.start()
	}
	q.mu.Unlock()
	if reason != "" {
		slog.Warn("email not queued", "kind", job.kind, "reason", reason)
		q.giveUp(job)
	}
	return nil
}

// count adds a job to its client and its user, unless one of them has too many. For the
// client it returns how long that lasts. The caller holds mu.
func (q *mailQueue) count(client, user string, now time.Time) (wait time.Duration, allowed bool) {
	for len(q.counted) > 0 && (now.Sub(q.counted[0].at) >= mailOwnerWindow || len(q.counted) >= mailOwnersKept) {
		owner := q.counted[0].owner
		q.counted = q.counted[1:]
		if q.owners[owner]--; q.owners[owner] <= 0 {
			delete(q.owners, owner)
		}
	}
	if client != "" {
		client = "client " + client
	}
	if user != "" {
		user = "user " + user
	}
	if q.owners[client] >= mailOwnerJobs {
		first := slices.IndexFunc(q.counted, func(job countedJob) bool { return job.owner == client })
		return q.counted[first].at.Add(mailOwnerWindow).Sub(now), false
	}
	if q.owners[user] >= mailOwnerJobs {
		return 0, false
	}
	for _, owner := range []string{client, user} {
		if owner != "" {
			q.owners[owner]++
			q.counted = append(q.counted, countedJob{owner, now})
		}
	}
	return 0, true
}

// start gives waiting jobs to free goroutines. The caller holds mu.
func (q *mailQueue) start() {
	for ; q.preparing < mailPreparers && len(q.unready) > 0; q.preparing++ {
		go q.prepare(shift(&q.unready))
	}
	for ; q.sending < mailSenders && len(q.ready) > 0; q.sending++ {
		go q.send(shift(&q.ready), q.closed)
	}
}

func shift(jobs *[]*mailJob) *mailJob {
	job := (*jobs)[0]
	(*jobs)[0] = nil
	*jobs = (*jobs)[1:]
	return job
}

func (q *mailQueue) prepare(job *mailJob) {
	ctx, cancel := context.WithTimeout(q.context, mailStoreTimeout)
	message, ok := job.prepare(ctx)
	cancel()
	job.message = message

	q.mu.Lock()
	defer q.mu.Unlock()
	q.preparing--
	if ok {
		q.ready = append(q.ready, job)
	} else {
		q.done(job)
	}
	q.start()
}

// send tries a message once. It is tried three times at most, unless the mail server
// refuses it or may have it already, and once more at a stop, without a pause.
func (q *mailQueue) send(job *mailJob, last bool) {
	err := q.context.Err()
	if err == nil {
		job.tries++
		ctx, cancel := context.WithTimeout(q.context, mailSendTimeout)
		err = job.sender.Send(ctx, job.message)
		cancel()
	}
	maybeSent := mail.MaybeSent(err)
	last = last || job.tries > len(mailRetryWaits) || q.context.Err() != nil || mail.Refused(err) || maybeSent
	if err != nil {
		// Only the step: some answers of mail servers repeat the address.
		step := "send " + job.kind + ": " + mail.ErrorStep(err)
		if maybeSent { // it may have arrived: a link in it must go on working
			slog.Warn("email may not have been sent; it is not repeated", "error", step, "tries", job.tries)
		} else if last {
			slog.Error("email not sent and given up", "error", step, "tries", job.tries)
			q.giveUp(job)
		} else {
			slog.Warn("email not sent, trying again", "error", step, "tries", job.tries)
		}
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	q.sending--
	switch {
	case err == nil || last:
		q.done(job)
	case q.closed:
		q.ready = append(q.ready, job)
	default:
		q.pausing[job] = time.AfterFunc(mailRetryWaits[job.tries-1], func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			q.resume(job)
			q.start()
		})
	}
	q.start()
}

// resume ends the pause of a job. The caller holds mu.
func (q *mailQueue) resume(job *mailJob) {
	if _, ok := q.pausing[job]; ok {
		delete(q.pausing, job)
		q.ready = append(q.ready, job)
	}
}

func (q *mailQueue) giveUp(job *mailJob) {
	if job.lost == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mailStoreTimeout)
	defer cancel()
	job.lost(ctx)
}

// done frees the place of a job. The caller holds mu.
func (q *mailQueue) done(job *mailJob) {
	delete(q.keys, job.key)
	q.idle.Done()
}

// close takes no more emails and gives the others until ctx ends.
func (q *mailQueue) close(ctx context.Context) {
	q.mu.Lock()
	q.closed = true
	for job, pause := range q.pausing {
		pause.Stop()
		q.resume(job)
	}
	q.start()
	q.mu.Unlock()
	done := make(chan struct{})
	go func() {
		q.idle.Wait()
		close(done)
	}()
	select {
	case <-done:
		q.cancel()
		return
	case <-ctx.Done():
	}
	q.mu.Lock()
	left := len(q.keys)
	q.mu.Unlock()
	slog.Warn("the server stops before all emails are sent", "count", left)
	q.cancel()
	select { // they end at once now, and use the database until then
	case <-done:
	case <-time.After(mailStoreTimeout):
	}
}
