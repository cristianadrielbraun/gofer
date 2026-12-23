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

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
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

// "Send now" sends a scheduled message days before its time, dated when it
// goes out, not in the future. One whose time has passed keeps its date,
// since an earlier attempt may have delivered it.
func TestScheduledMailSentNowIsDatedNow(t *testing.T) {
	h, db := newDraftTestHandler(t)
	start := time.Now().UTC().Truncate(time.Second)
	for _, test := range []struct {
		subject string
		at      time.Time
		now     bool
	}{
		{"Before its time", start.Add(72 * time.Hour), true},
		{"Waiting for another attempt", start.Add(-time.Hour), false},
	} {
		msg := &message.OutgoingMessage{
			FromEmail: "victim@example.com", To: []*mail.Address{{Address: "recipient@example.com"}},
			Subject: test.subject, TextBody: "See you on Friday", MessageID: message.NewMessageID(), Date: test.at,
		}
		queued, err := h.queueOutgoingMessage(t.Context(), "victim-account", 0, "", msg, test.at, true)
		if err != nil {
			t.Fatalf("%s: queue: %v", test.subject, err)
		}
		req := composeIdentityRequest(t, "/api/outgoing-sends/"+queued.ID+"/retry-now", url.Values{})
		req.SetPathValue("id", queued.ID)
		rec := httptest.NewRecorder()
		h.handleOutgoingSendRetryNow(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: send now status = %d body = %q", test.subject, rec.Code, rec.Body.String())
		}
		released, err := db.GetOutgoingSend(t.Context(), queued.ID)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := mail.ReadMessage(bytes.NewReader(released.MIMEData))
		if err != nil {
			t.Fatalf("%s: read MIME: %v", test.subject, err)
		}
		dated, err := parsed.Header.Date()
		if err != nil {
			t.Fatalf("%s: Date header: %v", test.subject, err)
		}
		var snapshot outgoingMessageSnapshot
		if err := json.Unmarshal(released.MessageJSON, &snapshot); err != nil {
			t.Fatal(err)
		}
		for name, date := range map[string]time.Time{"Date header": dated, "date of the Sent copy": snapshot.Date} {
			if test.now && (date.Before(start) || date.After(time.Now())) {
				t.Errorf("%s: %s = %v, want now", test.subject, name, date)
			}
			if !test.now && !date.Equal(test.at) {
				t.Errorf("%s: %s = %v, want %v as before", test.subject, name, date, test.at)
			}
		}
		if snapshot.MessageID != msg.MessageID || parsed.Header.Get("Message-ID") != msg.MessageID {
			t.Errorf("%s: Message-ID changed to %q, %q", test.subject, snapshot.MessageID, parsed.Header.Get("Message-ID"))
		}
	}
}
