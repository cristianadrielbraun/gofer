package providerquota

import (
	"testing"
	"time"
)

// The System health page counts the Gmail mailboxes waiting on Google's
// quota and sees when the last may go on; a pause that ended drops out.
func TestGmailPausedCountsWaitingMailboxes(t *testing.T) {
	b, clock := testBudget()
	b.bind("token-alex", "alex@example.com")
	b.bind("token-sam", "sam@example.com")
	b.bind("token-kim", "kim@example.com")
	if got := b.paused(); got.Mailboxes != 0 {
		t.Fatalf("nobody refused = %+v", got)
	}
	start := clock.now
	b.refused(b.mailbox("token-alex"), time.Time{})
	b.refused(b.mailbox("token-sam"), start.Add(2*time.Minute))
	b.mailbox("token-kim")

	if got := b.paused(); got.Mailboxes != 2 || !got.Until.Equal(start.Add(2*time.Minute)) {
		t.Fatalf("two refused = %+v", got)
	}
	clock.now = start.Add(time.Minute)
	if got := b.paused(); got.Mailboxes != 1 {
		t.Fatalf("after the first pause ended = %+v", got)
	}
}
