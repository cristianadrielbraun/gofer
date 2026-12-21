package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func TestOutgoingSendContextIsBoundedAndKeepsParentCancellation(t *testing.T) {
	started := time.Now()
	parent, cancelParent := context.WithCancel(context.Background())
	ctx, cancel := outgoingSendContext(parent)
	defer cancel()

	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("outgoingSendContext() has no deadline")
	}
	if remaining := deadline.Sub(started); remaining < outgoingSendTimeout-time.Second || remaining > outgoingSendTimeout+time.Second {
		t.Fatalf("outgoing send deadline = %v, want about %v", remaining, outgoingSendTimeout)
	}

	cancelParent()
	select {
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("outgoing send context error = %v, want parent cancellation", ctx.Err())
		}
	case <-time.After(time.Second):
		t.Fatal("outgoing send context did not follow parent cancellation")
	}
}

func TestParseScheduledSendWallTimeUsesLocation(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}

	got, err := parseScheduledSendWallTime("2026-05-20", "09", "30", loc)
	if err != nil {
		t.Fatalf("parse scheduled send wall time: %v", err)
	}
	want := time.Date(2026, 5, 20, 4, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("got %s, want %s", got.Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

func TestParseScheduledSendWallTimeRejectsInvalidDate(t *testing.T) {
	_, err := parseScheduledSendWallTime("2026-13-20", "09", "30", time.UTC)
	if err == nil {
		t.Fatal("expected invalid date error")
	}
}

func TestParseScheduledSendWallTimeRejectsNonDropdownMinute(t *testing.T) {
	_, err := parseScheduledSendWallTime("2026-05-20", "09", "31", time.UTC)
	if err == nil {
		t.Fatal("expected invalid minute error")
	}
}

// A scheduled message is dated when it goes out, as Gmail and Outlook date
// theirs, not when it was written: the recipient sees the time it arrived.
func TestScheduledMailIsDatedWhenItGoesOut(t *testing.T) {
	h, db := newDraftTestHandler(t)
	at := time.Now().UTC().Add(24 * time.Hour).Truncate(5 * time.Minute)
	rec := httptest.NewRecorder()
	h.handleComposeSchedule(rec, composeIdentityRequest(t, "/compose/schedule", url.Values{
		"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"Dated later"}, "body": {"See you tomorrow"},
		"schedule_timezone": {"UTC"}, "schedule_date": {at.Format("2006-01-02")}, "schedule_hour": {strconv.Itoa(at.Hour())}, "schedule_minute": {strconv.Itoa(at.Minute())},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("schedule status = %d body = %q", rec.Code, rec.Body.String())
	}
	var localID int64
	if err := db.Read().QueryRow(`SELECT id FROM messages WHERE account_id = 'victim-account' AND subject = 'Dated later'`).Scan(&localID); err != nil {
		t.Fatalf("draft row: %v", err)
	}
	queued, err := db.OutgoingSendForMessageInternal(t.Context(), localID)
	if err != nil || queued == nil {
		t.Fatalf("queued = %v, %v", queued, err)
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(queued.MIMEData))
	if err != nil {
		t.Fatalf("read queued MIME: %v", err)
	}
	dated, err := parsed.Header.Date()
	if err != nil {
		t.Fatalf("queued Date header: %v", err)
	}
	if !dated.Equal(at) {
		t.Fatalf("queued Date = %v, want the scheduled %v", dated.UTC(), at)
	}
	var snapshot outgoingMessageSnapshot
	if err := json.Unmarshal(queued.MessageJSON, &snapshot); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if !snapshot.Date.Equal(at) {
		t.Fatalf("snapshot Date = %v, want the scheduled %v, which dates the Sent copy", snapshot.Date, at)
	}
}
