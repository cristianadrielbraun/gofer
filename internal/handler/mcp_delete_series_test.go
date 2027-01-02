package handler

import (
	"context"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A date changed on its own has another version than its series. delete_event
// deletes the series at the series' own version, as the web app's page does.
func TestMCPDeleteEventDeletesASeriesAtItsOwnVersion(t *testing.T) {
	fixture := func(t *testing.T) (*Handler, calendar.RemoteEvent, *[]string) {
		h, master := calendarSeriesFixture(t)
		deleted := &[]string{}
		h.calendarDeleteEvent = func(_ context.Context, _ storage.CalendarSource, event storage.CalendarEvent) error {
			*deleted = append(*deleted, event.RemoteID+" "+event.ETag)
			return nil
		}
		if date, err := h.db.GetCalendarEvent(t.Context(), "one", "edit-event"); err != nil || date.ETag == master.ETag {
			t.Fatalf("the date has the version of its series, %s: %v", master.ETag, err)
		}
		return h, master, deleted
	}
	want := `master "master-v1"`

	t.Run("the page", func(t *testing.T) {
		h, master, deleted := fixture(t)
		w := httptest.NewRecorder()
		r := calendarDeleteRequest("one", "")
		r.Method = http.MethodGet
		h.handleCalendarSeriesDeleteConfirmation(w, r)
		if !strings.Contains(w.Body.String(), `name="version" value="`+html.EscapeString(master.ETag)+`"`) {
			t.Fatalf("the confirmation has another version: %d %s", w.Code, w.Body.String())
		}
		w = httptest.NewRecorder()
		h.handleDeleteCalendarEvent(w, calendarDeleteRequest("one", calendarDeleteSeriesQuery(master).Encode()))
		if w.Code != http.StatusOK || len(*deleted) != 1 || (*deleted)[0] != want {
			t.Fatalf("deleted %q: %d %s", *deleted, w.Code, w.Body.String())
		}
	})
	t.Run("the tool", func(t *testing.T) {
		h, _, deleted := fixture(t)
		session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
		args := map[string]any{"event_id": "edit-event", "series": true}
		if failed, text := managedCalendarCall(t, session, "delete_event", args); !failed || !strings.Contains(text, "confirm") || len(*deleted) != 0 {
			t.Fatalf("without confirm, deleted %q: %s", *deleted, text)
		}
		args["confirm"] = true
		if failed, text := managedCalendarCall(t, session, "delete_event", args); failed || len(*deleted) != 1 || (*deleted)[0] != want {
			t.Fatalf("deleted %q: %s", *deleted, text)
		}
	})
	t.Run("a series that can't be read", func(t *testing.T) {
		h, _, deleted := fixture(t)
		h.calendarReadSeries = func(context.Context, storage.CalendarSource, string) (calendar.RemoteEvent, error) {
			return calendar.RemoteEvent{}, context.DeadlineExceeded
		}
		session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
		failed, text := managedCalendarCall(t, session, "delete_event", map[string]any{"event_id": "edit-event", "series": true, "confirm": true})
		if !failed || !strings.Contains(text, "read the series") || len(*deleted) != 0 {
			t.Fatalf("deleted %q: %v %s", *deleted, failed, text)
		}
		if _, err := h.db.GetCalendarEvent(t.Context(), "one", "edit-event"); err != nil {
			t.Fatalf("the date is gone: %v", err)
		}
	})
}

// In managed mode the series is read from the user's own calendar.
func TestManagedMCPDeleteEventDeletesASeriesAtItsOwnVersion(t *testing.T) {
	c := newManagedCalendar(t)
	const path = "/cal/gym.ics"
	c.dav.resources[path] = &managedDAVResource{version: 2, body: managedDAVCalendar(managedDAVEvent("UID:gym-uid", "DTSTAMP:20261201T000000Z",
		"DTSTART:20261208T170000Z", "DTEND:20261208T180000Z", "RRULE:FREQ=WEEKLY;COUNT=6", "SUMMARY:Gym"))}
	start := time.Date(2026, 12, 15, 17, 0, 0, 0, time.UTC)
	end, series := start.Add(time.Hour), c.dav.server.URL+path
	c.f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		return db.ReplaceCalendarEvents(t.Context(), managedMCPAlex, managedCalendarSource, []storage.CalendarEvent{{ID: "alex-gym", RemoteID: series + "#recurrence=20261215T170000Z",
			SeriesRemoteID: series, ICalUID: "gym-uid", ETag: `"v1"`, Summary: "Gym", StartAt: &start, EndAt: &end}}, start.AddDate(0, -1, 0), end.AddDate(0, 1, 0))
	})
	args := map[string]any{"event_id": "alex-gym", "series": true, "confirm": true}
	c.checkSamFindsNothing(t, "delete_event", maps.Clone(args))
	if failed, text := managedCalendarCall(t, c.alex, "delete_event", args); failed {
		t.Fatalf("Alex's delete_event: %s", text)
	}
	if writes := c.dav.written(); len(writes) != 1 || writes[0] != "DELETE "+path {
		t.Fatalf("the server was asked for %v", writes)
	}
	c.checkDecoy(t)
}
