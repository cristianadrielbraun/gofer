package handler

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	ical "github.com/emersion/go-ical"
)

// The test series is weekly, with four dates from 2 October 2026 at 07:00 UTC.
const incomingSeriesDate = "20261009T070000Z"

func incomingSeriesStart(week int) time.Time {
	return time.Date(2026, 10, 2+7*week, 7, 0, 0, 0, time.UTC)
}

func incomingReplyDate(date string) string {
	if date == "" {
		return ""
	}
	return "RECURRENCE-ID:" + date + "\r\n"
}

// incomingSeriesBody makes the meeting in body a weekly one.
func incomingSeriesBody(t *testing.T, body string) string {
	t.Helper()
	cal, err := calendarUpdateDecodeICS([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	rule := ical.NewProp("RRULE")
	rule.Value = "FREQ=WEEKLY;COUNT=4"
	cal.Events()[0].Props.Set(rule)
	if body, err = encodeCalendarReply(cal); err != nil {
		t.Fatal(err)
	}
	return body
}

// writeIncomingSeriesReport answers a REPORT as a server that expands the
// series in body does: each date with its own event's guests, or the series'.
func writeIncomingSeriesReport(t *testing.T, w http.ResponseWriter, body, resource, etag string) {
	cal, err := calendarUpdateDecodeICS([]byte(body))
	if err != nil {
		t.Error(err)
		return
	}
	expanded := &ical.Calendar{Component: cloneCalendarComponent(cal.Component)}
	expanded.Children = nil
	for week := range 4 {
		start := incomingSeriesStart(week)
		component := calendarMeetingComponent(cal, start.Format(time.RFC3339))
		if component == nil {
			component = calendarMeetingMaster(cal)
		}
		date := cloneCalendarComponent(component)
		delete(date.Props, "RRULE")
		date.Props.SetDateTime("RECURRENCE-ID", start)
		date.Props.SetDateTime("DTSTART", start)
		date.Props.SetDateTime("DTEND", start.Add(time.Hour))
		expanded.Children = append(expanded.Children, date)
	}
	ics, err := encodeCalendarReply(expanded)
	if err != nil {
		t.Error(err)
		return
	}
	var data strings.Builder
	_ = xml.EscapeText(&data, []byte(ics))
	w.WriteHeader(207)
	fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:response><d:href>%s</d:href><d:propstat><d:prop><d:getetag>%s</d:getetag><c:calendar-data>%s</c:calendar-data></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, resource, xmlEscapeTest(etag), data.String())
}

func xmlEscapeTest(value string) string {
	var out strings.Builder
	_ = xml.EscapeText(&out, []byte(value))
	return out.String()
}

// incomingSeriesStatuses lists the guest's status on each cached date.
func incomingSeriesStatuses(t *testing.T, db *storage.DB, user, source, etag string) string {
	t.Helper()
	rows, err := db.Read().Query(`SELECT id FROM calendar_events WHERE user_id=? AND source_id=? AND is_deleted=0 AND series_remote_id<>'' ORDER BY start_at`, user, source)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	var statuses []string
	for _, id := range ids {
		event, err := db.GetCalendarEvent(t.Context(), user, id)
		if err != nil {
			t.Fatal(err)
		}
		if event.ETag != etag || strings.Contains(event.Summary, "Malicious") || !event.OrganizerIsOwn() {
			t.Fatalf("cached date %+v, want ETag %s", event, etag)
		}
		status := "none"
		var guests []struct{ Email, Status string }
		if err := json.Unmarshal([]byte(event.AttendeesJSON), &guests); err != nil {
			t.Fatal(err)
		}
		for _, guest := range guests {
			if guest.Email == "guest@example.com" {
				status = guest.Status
			}
		}
		statuses = append(statuses, status)
	}
	return strings.Join(statuses, " ")
}

// repeat makes the fixture's meeting a series, cached as a sync caches it.
func (f *incomingDAVFixture) repeat(t *testing.T, h *Handler) {
	t.Helper()
	f.body, f.series = incomingSeriesBody(t, f.body), true
	event, err := h.db.GetCalendarEvent(t.Context(), "one", "incoming-meeting")
	if err != nil {
		t.Fatal(err)
	}
	f.sync(t, h, event)
}

func (f *incomingDAVFixture) sync(t *testing.T, h *Handler, event storage.CalendarEvent) {
	t.Helper()
	sources, err := h.db.ListSelectedCalendarSources(t.Context(), "one")
	if err != nil || len(sources) != 1 {
		t.Fatal(sources, err)
	}
	if !h.refreshCalendarEditedSeries(t.Context(), sources[0], event) {
		t.Fatal("series not synced")
	}
}

func (f *ownedIncomingFixture) repeat(t *testing.T) {
	t.Helper()
	f.body, f.series = incomingSeriesBody(t, f.body), true
	event, err := f.h.userAccounts.SnapshotCalendarEvent(t.Context(), "alice", "same-event")
	if err != nil {
		t.Fatal(err)
	}
	if !f.h.refreshUserCalendarEditedSeries(t.Context(), event.Source(), event.Event()) {
		t.Fatal("series not synced")
	}
}

func (f *ownedIncomingFixture) statuses(t *testing.T) (statuses string) {
	t.Helper()
	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
		statuses = incomingSeriesStatuses(t, db, "alice", "same-source", f.etag)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return statuses
}

// Replies to a repeating meeting are found among the mail and applied: one for
// the series to all its dates, and one for a date to that date alone.
func TestCalendarIncomingWorkerAppliesRepliesToASeries(t *testing.T) {
	h, f := calendarIncomingFixture(t)
	f.repeat(t, h)
	statuses := func() string { return incomingSeriesStatuses(t, h.db, "one", "one-source", f.etag) }
	if got := statuses(); got != "NEEDS-ACTION NEEDS-ACTION NEEDS-ACTION NEEDS-ACTION" {
		t.Fatal("series before any reply:", got)
	}
	stamp := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	id := storeIncomingTestMail(t, h, incomingReplyMail(t, h, f, "ACCEPTED", stamp, true))
	h.runCalendarIncomingTick(t.Context())
	if f.writes != 1 || incomingOutcome(t, h, id) != "complete" {
		t.Fatalf("series reply: %d writes, %s", f.writes, incomingOutcome(t, h, id))
	}
	if got := statuses(); got != "ACCEPTED ACCEPTED ACCEPTED ACCEPTED" {
		t.Fatal("dates after the series reply:", got)
	}
	f.date = incomingSeriesDate
	id = storeIncomingTestMail(t, h, incomingReplyMail(t, h, f, "DECLINED", stamp.Add(time.Minute), true))
	h.runCalendarIncomingTick(t.Context())
	if f.writes != 2 || incomingOutcome(t, h, id) != "complete" {
		t.Fatalf("date reply: %d writes, %s", f.writes, incomingOutcome(t, h, id))
	}
	if got := statuses(); got != "ACCEPTED DECLINED ACCEPTED ACCEPTED" {
		t.Fatal("dates after the date reply:", got)
	}
	if !strings.Contains(f.body, "RRULE:FREQ=WEEKLY;COUNT=4") || strings.Count(f.body, "BEGIN:VEVENT") != 2 || !strings.Contains(f.body, "keep me") {
		t.Fatal("series damaged:", f.body)
	}
	older := storeIncomingTestMail(t, h, incomingReplyMail(t, h, f, "ACCEPTED", stamp, true))
	h.runCalendarIncomingTick(t.Context())
	if f.writes != 2 || incomingOutcome(t, h, older) != "ignored" {
		t.Fatal("older reply for the date overwrote the newer one")
	}
}

func TestUserCalendarIncomingAppliesRepliesToASeries(t *testing.T) {
	f := ownedIncomingCalendarFixture(t)
	f.repeat(t)
	receive := func() {
		t.Helper()
		if err := f.h.runUserCalendarIncoming(t.Context(), "alice", f.accounts["alice"].ID); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	c := f.seed(t, "ACCEPTED", stamp, true)
	receive()
	if f.writes != 1 || f.outcome(t, c.ID) != "complete" {
		t.Fatalf("series reply: %d writes, %s", f.writes, f.outcome(t, c.ID))
	}
	if got := f.statuses(t); got != "ACCEPTED ACCEPTED ACCEPTED ACCEPTED" {
		t.Fatal("dates after the series reply:", got)
	}
	f.date = incomingSeriesDate
	c = f.seed(t, "DECLINED", stamp.Add(time.Minute), true)
	receive()
	if f.writes != 2 || f.outcome(t, c.ID) != "complete" {
		t.Fatalf("date reply: %d writes, %s", f.writes, f.outcome(t, c.ID))
	}
	if got := f.statuses(t); got != "ACCEPTED DECLINED ACCEPTED ACCEPTED" {
		t.Fatal("dates after the date reply:", got)
	}
	if !strings.Contains(f.body, "RRULE:FREQ=WEEKLY;COUNT=4") || strings.Count(f.body, "BEGIN:VEVENT") != 2 || !strings.Contains(f.body, "keep me") {
		t.Fatal("series damaged:", f.body)
	}
	older := f.seed(t, "ACCEPTED", stamp, true)
	receive()
	if f.writes != 2 || f.outcome(t, older.ID) != "ignored" {
		t.Fatal("older reply for the date overwrote the newer one")
	}
}

// A reply for a date waits while Gofer's copy of the series is out of date or
// the server can't be asked about the date, instead of being left out.
func TestCalendarIncomingDateReplyWaitsForTheSeries(t *testing.T) {
	for _, mode := range []string{"changed on the server", "server unavailable"} {
		t.Run(mode, func(t *testing.T) {
			h, f := calendarIncomingFixture(t)
			event, err := h.db.GetCalendarEvent(t.Context(), "one", "incoming-meeting")
			if err != nil {
				t.Fatal(err)
			}
			f.repeat(t, h)
			f.reportFails = mode == "server unavailable"
			if mode == "changed on the server" {
				f.etag = `"changed"`
			}
			f.date = incomingSeriesDate
			id := storeIncomingTestMail(t, h, incomingReplyMail(t, h, f, "DECLINED", time.Now().Add(-time.Hour), true))
			h.runCalendarIncomingTick(t.Context())
			if f.writes != 0 || incomingOutcome(t, h, id) != "retry" {
				t.Fatalf("%d writes, %s", f.writes, incomingOutcome(t, h, id))
			}
			f.reportFails = false
			f.sync(t, h, event)
			if _, err := h.db.Write().Exec(`UPDATE calendar_incoming_messages SET next_attempt_at=datetime('now','-1 minute')`); err != nil {
				t.Fatal(err)
			}
			h.runCalendarIncomingTick(t.Context())
			if got := incomingSeriesStatuses(t, h.db, "one", "one-source", f.etag); incomingOutcome(t, h, id) != "complete" || got != "NEEDS-ACTION DECLINED NEEDS-ACTION NEEDS-ACTION" {
				t.Fatalf("after the sync: %s, %s", incomingOutcome(t, h, id), got)
			}
		})
	}
}

// An unsigned reply to a series is offered in its email like any other.
func TestCalendarIncomingUnverifiedSeriesResponseIsAppliedWhenAsked(t *testing.T) {
	t.Run("shared", func(t *testing.T) {
		h, f := calendarIncomingFixture(t)
		f.repeat(t, h)
		id := storeIncomingTestMail(t, h, incomingReplyMail(t, h, f, "ACCEPTED", time.Now().Add(-time.Hour), false))
		h.runCalendarIncomingTick(t.Context())
		if f.writes != 0 || !strings.Contains(incomingResponseCard(h, "GET", "one", id).Body.String(), "Apply response") {
			t.Fatal("the email doesn't offer to apply the response")
		}
		incomingResponseCard(h, "POST", "one", id)
		if got := incomingSeriesStatuses(t, h.db, "one", "one-source", f.etag); f.writes != 1 || got != "ACCEPTED ACCEPTED ACCEPTED ACCEPTED" {
			t.Fatal("not applied:", f.writes, got)
		}
	})
	t.Run("per user", func(t *testing.T) {
		f := ownedIncomingCalendarFixture(t)
		f.repeat(t)
		c := f.seed(t, "ACCEPTED", time.Now().Add(-time.Hour), false)
		if err := f.h.runUserCalendarIncoming(t.Context(), "alice", c.AccountID); err != nil {
			t.Fatal(err)
		}
		if f.writes != 0 || !strings.Contains(f.responseCard("GET", "alice", c.ID).Body.String(), "Apply response") {
			t.Fatal("the email doesn't offer to apply the response")
		}
		f.responseCard("POST", "alice", c.ID)
		if got := f.statuses(t); f.writes != 1 || got != "ACCEPTED ACCEPTED ACCEPTED ACCEPTED" {
			t.Fatal("not applied:", f.writes, got)
		}
	})
}
