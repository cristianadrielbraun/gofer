package handler

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Gofer stops while it sends the first of five due messages. Only that one may
// have been delivered; the others were never started, so they stay in the queue
// and go out on the next start, each of them once.
func TestStoppingWhileSendingLeavesTheOtherSendsInTheQueue(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	server := newRecordingSMTPServer(t)
	receiving, stopped := make(chan struct{}), make(chan struct{})
	var first sync.Once
	server.received = func() {
		first.Do(func() {
			close(receiving)
			<-stopped
		})
	}
	identity := ownSMTPIdentity(t, h, "owner", "victim-account", server)
	var ids []string
	for i := range 5 {
		ids = append(ids, queueAsIdentity(t, h, "victim-account", identity, fmt.Sprintf("Lunch %d", i+1)).ID)
	}
	statuses := func() map[string]int {
		t.Helper()
		counts := map[string]int{}
		for _, id := range ids {
			send, err := db.GetOutgoingSend(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			counts[strings.TrimSpace(send.Status+" "+send.LastError)]++
		}
		return counts
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		h.runDueOutgoingSends(ctx)
	}()
	select {
	case <-receiving:
	case <-time.After(10 * time.Second):
		t.Fatal("no message reached the server")
	}
	// What a killed Gofer leaves behind: everything marked as sending is
	// reported as possibly delivered on the next start.
	if got := statuses(); got[storage.OutgoingSendSending] != 1 || got[storage.OutgoingSendPending] != 4 {
		t.Errorf("while the first message is sent = %v, want 1 sending and 4 pending", got)
	}

	stop()
	<-finished
	close(stopped)
	got := statuses()
	if got[storage.OutgoingSendPending] != 4 {
		t.Errorf("after stopping = %v, want the 4 messages that weren't started pending", got)
	}
	for status := range got {
		if status != storage.OutgoingSendPending && !strings.HasPrefix(status, storage.OutgoingSendAmbiguous) {
			t.Errorf("after stopping, a message is %q", status)
		}
	}

	h.runDueOutgoingSends(t.Context())
	if got := statuses(); got[storage.OutgoingSendSent] != 4 {
		t.Errorf("after the next start = %v, want 4 sent", got)
	}
	delivered := map[string]int{}
	for _, message := range server.messages() {
		for i := range ids {
			if strings.Contains(message.data, fmt.Sprintf("Subject: Lunch %d", i+1)) {
				delivered[ids[i]]++
			}
		}
	}
	for i, id := range ids {
		if delivered[id] != 1 {
			t.Errorf("message %d reached the server %d times, want once", i+1, delivered[id])
		}
	}
}

// A message Gofer had picked up but not handed over when it stopped goes back
// to the queue and is sent right away on the next start.
func TestStoppingBeforeAMessageIsHandedOverSendsItNextTime(t *testing.T) {
	for _, stage := range []string{"before reading the account", "while connecting"} {
		t.Run(stage, func(t *testing.T) {
			h, db := newAccountOwnershipTestHandler(t)
			server := newRecordingSMTPServer(t)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			if stage == "while connecting" {
				server.connected = stop
			}
			identity := ownSMTPIdentity(t, h, "owner", "victim-account", server)
			queued := queueAsIdentity(t, h, "victim-account", identity, "Lunch on Friday")
			claimed, err := db.ClaimDueOutgoingSends(ctx, time.Now(), 1)
			if err != nil || len(claimed) != 1 {
				t.Fatalf("ClaimDueOutgoingSends() = %#v, %v", claimed, err)
			}
			if stage == "before reading the account" {
				stop()
			}

			h.deliverOutgoingSend(ctx, claimed[0])
			send, err := db.GetOutgoingSend(t.Context(), queued.ID)
			if err != nil || send.Status != storage.OutgoingSendPending || send.LastError != "" {
				t.Fatalf("after stopping = %s %q, %v; want pending", send.Status, send.LastError, err)
			}
			if sent := server.messages(); len(sent) != 0 {
				t.Fatalf("the server got %d messages before the next start", len(sent))
			}

			h.runDueOutgoingSends(t.Context())
			if send, err = db.GetOutgoingSend(t.Context(), queued.ID); err != nil || send.Status != storage.OutgoingSendSent {
				t.Fatalf("after the next start = %s %q, %v; want sent", send.Status, send.LastError, err)
			}
			if sent := server.messages(); len(sent) != 1 {
				t.Fatalf("the server got %d messages, want 1", len(sent))
			}
		})
	}
}
