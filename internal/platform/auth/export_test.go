package auth

import "time"

// WaitForMail waits until the queued emails are sent or given up.
func (a *Auth) WaitForMail() { a.mailQueue.idle.Wait() }

// MailWaiting is the number of jobs that are not done.
func (a *Auth) MailWaiting() int {
	a.mailQueue.mu.Lock()
	defer a.mailQueue.mu.Unlock()
	return len(a.mailQueue.keys)
}

// SetMailRetryWaits shortens the pauses between tries.
func SetMailRetryWaits(waits []time.Duration) (restore func()) {
	before := mailRetryWaits
	mailRetryWaits = waits
	return func() { mailRetryWaits = before }
}

const MailQueueSize, MailSenders, MailOwnerJobs = mailQueueSize, mailSenders, mailOwnerJobs
