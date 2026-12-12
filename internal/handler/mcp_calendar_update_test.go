package handler

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestMCPUpdateEventChangesOnlyWhatIsGiven(t *testing.T) {
	h := calendarUpdateFixture(t)
	if _, err := h.db.Write().Exec(`UPDATE calendar_events SET location = 'Room 2', reminder_minutes = 15 WHERE id = 'edit-event'`); err != nil {
		t.Fatal(err)
	}
	var sent calendar.EventDraft
	update := h.calendarUpdateEvent
	h.calendarUpdateEvent = func(ctx context.Context, source storage.CalendarSource, existing storage.CalendarEvent, draft calendar.EventDraft) (calendar.RemoteEvent, error) {
		sent = draft
		return update(ctx, source, existing, draft)
	}
	start, end := time.Date(2026, 10, 2, 7, 0, 0, 0, time.UTC), time.Date(2026, 10, 2, 8, 0, 0, 0, time.UTC)
	if err := h.db.ReplaceCalendarEvents(t.Context(), "two", "two-source", []storage.CalendarEvent{{ID: "two-event", RemoteID: "two-event", ETag: `"t1"`, Summary: "Not yours", StartAt: &start, EndAt: &end}}, start.Add(-time.Hour), end.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	session := mcpCalendarSession(t, h, []string{MCPScopeCalendarRead, MCPScopeCalendarManage})

	out, r := mcpCall[mcpChangeOut](t, session, "update_event", map[string]any{"event_id": "edit-event", "summary": "Lunch on Friday?", "start": "2026-10-02T12:00", "end": "2026-10-02T13:30"})
	if r.IsError || out.Result["saved"] != true {
		t.Fatalf("update_event = %+v %s", out, mcpResultText(r))
	}
	if sent.Summary != "Lunch on Friday?" || sent.Description != "Old notes" || sent.Location != "Room 2" || sent.TimeZone != "Europe/Prague" ||
		sent.StartAt == nil || sent.StartAt.Format("15:04") != "12:00" || sent.EndAt.Format("15:04") != "13:30" ||
		!sent.ReminderSet || sent.ReminderMinutes == nil || *sent.ReminderMinutes != 15 {
		t.Fatalf("draft = %+v", sent)
	}
	if event, _ := h.db.GetCalendarEvent(t.Context(), "one", "edit-event"); event.Summary != "Lunch on Friday?" {
		t.Fatalf("saved event = %+v", event)
	}

	// The next change starts from the saved version, not the first one.
	if _, r := mcpCall[mcpChangeOut](t, session, "update_event", map[string]any{"event_id": "edit-event", "description": "Bring the notes", "no_reminder": true}); r.IsError {
		t.Fatalf("second update: %s", mcpResultText(r))
	}
	if sent.Description != "Bring the notes" || sent.Summary != "Lunch on Friday?" || sent.ReminderMinutes != nil || !sent.ReminderSet {
		t.Fatalf("second draft = %+v", sent)
	}

	for name, args := range map[string]map[string]any{
		"repeat on one event":       {"event_id": "edit-event", "repeat": map[string]any{"frequency": "weekly"}},
		"all day without the dates": {"event_id": "edit-event", "all_day": true},
		"a time that isn't one":     {"event_id": "edit-event", "start": "noon"},
		"another user's event":      {"event_id": "two-event", "summary": "x"},
		"an event that isn't there": {"event_id": "missing", "summary": "x"},
	} {
		if _, r := mcpCall[mcpChangeOut](t, session, "update_event", args); !r.IsError {
			t.Errorf("%s: changed", name)
		}
	}
}

func TestMCPUpdateEventSeriesKeepsItsRepeat(t *testing.T) {
	// A saved series drops its cached dates until the next refresh, so each
	// case starts from its own series.
	series := func(t *testing.T) (*calendar.EventDraft, *mcp.ClientSession) {
		h, _ := calendarSeriesFixture(t)
		sent := &calendar.EventDraft{}
		h.calendarUpdateEvent = func(_ context.Context, _ storage.CalendarSource, existing storage.CalendarEvent, draft calendar.EventDraft) (calendar.RemoteEvent, error) {
			if existing.RemoteID != "master" || draft.Recurrence == nil {
				t.Fatalf("series write on %+v with %+v", existing, draft)
			}
			*sent = draft
			remote := calendarCreatedRemote(draft)
			remote.RemoteID, remote.ETag = "master", `"master-v2"`
			remote.Recurrence, _ = json.Marshal([]string{"RRULE:" + calendarRecurrenceRule(draft)})
			return remote, nil
		}
		return sent, mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
	}

	sent, session := series(t)
	if _, r := mcpCall[mcpChangeOut](t, session, "update_event", map[string]any{"event_id": "edit-event", "series": true, "summary": "Daily check-in"}); r.IsError {
		t.Fatalf("series update: %s", mcpResultText(r))
	}
	if sent.Summary != "Daily check-in" || sent.Recurrence == nil || sent.Recurrence.Frequency != "daily" {
		t.Fatalf("series draft = %+v recurrence %+v", sent, sent.Recurrence)
	}

	sent, session = series(t)
	if _, r := mcpCall[mcpChangeOut](t, session, "update_event", map[string]any{"event_id": "edit-event", "series": true, "repeat": map[string]any{"frequency": "weekly", "count": 4}}); r.IsError {
		t.Fatalf("repeat change: %s", mcpResultText(r))
	}
	if sent.Summary != "Original series" || sent.Recurrence == nil || sent.Recurrence.Frequency != "weekly" || sent.Recurrence.Count != 4 {
		t.Fatalf("repeat draft = %+v recurrence %+v", sent, sent.Recurrence)
	}

	_, session = series(t)
	if _, r := mcpCall[mcpChangeOut](t, session, "update_event", map[string]any{"event_id": "edit-event", "repeat": map[string]any{"frequency": "weekly"}}); !r.IsError || !strings.Contains(mcpResultText(r), "series") {
		t.Fatalf("repeat changed on one date: %s", mcpResultText(r))
	}
}
