package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpCalendarSession serves h's MCP server and connects to it with a token
// of user "one" holding scopes and, when given, limited to mailboxes.
func mcpCalendarSession(t *testing.T, h *Handler, scopes []string, mailboxes ...string) *mcp.ClientSession {
	t.Helper()
	h.auth = auth.NewManager(&auth.Config{Enabled: true, BaseURL: "https://gofer.example"}, h.db)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	h.SetMCPDispatch(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, secret, err := h.db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "one", Scopes: scopes, Mailboxes: mailboxes})
	if err != nil {
		t.Fatal(err)
	}
	return mcpConnect(t, srv, secret)
}

// mcpCalendarFixture is calendarResponseFixture with an event of user "two"
// on the same day, which user "one" must never reach.
func mcpCalendarFixture(t *testing.T) *Handler {
	t.Helper()
	h := calendarResponseFixture(t, false)
	start := time.Date(2026, 10, 2, 7, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	if err := h.db.ReplaceCalendarEvents(t.Context(), "two", "two-source", []storage.CalendarEvent{
		{ID: "two-event", RemoteID: "two-event", Summary: "Not yours", StartAt: &start, EndAt: &end},
	}, start.Add(-time.Hour), end.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestMCPCalendarReadsOnlyReachableEvents(t *testing.T) {
	h := mcpCalendarFixture(t)
	session := mcpCalendarSession(t, h, []string{MCPScopeCalendarRead})

	events, r := mcpCall[mcpEventsOut](t, session, "list_events", map[string]any{"from": "2026-10-01", "to": "2026-10-03"})
	if r.IsError {
		t.Fatalf("list_events: %s", mcpResultText(r))
	}
	ids := map[string]mcpEvent{}
	for _, e := range events.Events {
		ids[e.ID] = e
	}
	if len(ids) != 2 || ids["edit-event"].Summary != "Original" || ids["untouched"].Summary != "Keep me" {
		t.Fatalf("events = %+v", events.Events)
	}
	if got := ids["edit-event"]; got.CalendarID != "one-source" || got.AccountID != "one-account" || got.MyResponse != "needsAction" || got.Start == "" || got.End == "" {
		t.Fatalf("event = %+v", got)
	}
	if empty, _ := mcpCall[mcpEventsOut](t, session, "list_events", map[string]any{"from": "2026-11-01", "to": "2026-11-02"}); len(empty.Events) != 0 {
		t.Fatalf("events outside the days asked = %+v", empty.Events)
	}

	event, r := mcpCall[mcpEvent](t, session, "read_event", map[string]any{"event_id": "edit-event"})
	if r.IsError || event.Description != "Old notes" || event.Organizer == nil || event.Organizer.Email != "host@example.com" || len(event.Attendees) != 1 {
		t.Fatalf("read_event = %+v %s", event, mcpResultText(r))
	}
	if _, r := mcpCall[mcpEvent](t, session, "read_event", map[string]any{"event_id": "two-event"}); !r.IsError {
		t.Fatal("read another user's event")
	}
	if _, r := mcpCall[mcpEventsOut](t, session, "list_events", map[string]any{"calendar_id": "two-source"}); !r.IsError {
		t.Fatal("listed another user's calendar")
	}
	for _, bad := range []map[string]any{{"from": "2 October"}, {"from": "2026-10-03", "to": "2026-10-01"}, {"from": "2026-01-01", "to": "2027-06-01"}} {
		if _, r := mcpCall[mcpEventsOut](t, session, "list_events", bad); !r.IsError {
			t.Fatalf("accepted days %v", bad)
		}
	}
	if _, r := mcpCall[mcpChangeOut](t, session, "delete_event", map[string]any{"event_id": "edit-event", "summary": "Original", "confirm": true}); !r.IsError || !strings.Contains(mcpResultText(r), MCPScopeCalendarManage) {
		t.Fatalf("a read-only token deleted an event: %s", mcpResultText(r))
	}

	// A token limited to another account's mailbox sees none of these calendars.
	limited := mcpCalendarSession(t, h, []string{MCPScopeCalendarRead}, mcpOwnMailboxKey("other-account"))
	if none, r := mcpCall[mcpEventsOut](t, limited, "list_events", map[string]any{"from": "2026-10-01", "to": "2026-10-03"}); r.IsError || len(none.Events) != 0 {
		t.Fatalf("limited token listed %+v %s", none.Events, mcpResultText(r))
	}
	_, none := mcpCall[mcpEvent](t, limited, "read_event", map[string]any{"event_id": "no-such-event"})
	if _, r := mcpCall[mcpEvent](t, limited, "read_event", map[string]any{"event_id": "edit-event"}); !r.IsError || mcpResultText(r) != mcpResultText(none) {
		t.Fatalf("limited token read an event of a mailbox it can't reach: %s, want the answer to an ID of nothing, %s", mcpResultText(r), mcpResultText(none))
	}
}

func TestMCPCalendarCreatesOnceAndDeletesWithConfirm(t *testing.T) {
	h := mcpCalendarFixture(t)
	h.calendarDeleteEvent = func(context.Context, storage.CalendarSource, storage.CalendarEvent) error { return nil }
	writes := 0
	h.calendarCreateEvent = func(_ context.Context, source storage.CalendarSource, draft calendar.EventDraft) (calendar.RemoteEvent, error) {
		writes++
		if source.ID != "one-source" || draft.Summary != "Lunch on Friday?" || draft.TimeZone != "Europe/Rome" || len(draft.Guests) != 1 || draft.Guests[0].Email != "alex@example.com" {
			t.Fatalf("draft = %+v on %s", draft, source.ID)
		}
		return calendarCreatedRemote(draft), nil
	}
	// Events read back in the user's own time zone; a delete needs a version.
	if err := h.db.MergeUISettings(t.Context(), "one", map[string]string{"timezone": "Europe/Rome"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Write().Exec(`UPDATE calendar_events SET etag = '"u1"' WHERE id = 'untouched'`); err != nil {
		t.Fatal(err)
	}
	session := mcpCalendarSession(t, h, []string{MCPScopeCalendarRead, MCPScopeCalendarManage})
	args := map[string]any{"calendar_id": "one-source", "summary": "Lunch on Friday?", "start": "2026-10-09T12:30", "end": "2026-10-09T13:30",
		"time_zone": "Europe/Rome", "guests": []string{"Alex <alex@example.com>"}}

	created, r := mcpCall[mcpCreateEventOut](t, session, "create_event", args)
	if r.IsError || created.RequestID == "" || created.Result["event_id"] == nil {
		t.Fatalf("create_event = %+v %s", created, mcpResultText(r))
	}
	args["request_id"] = created.RequestID
	again, r := mcpCall[mcpCreateEventOut](t, session, "create_event", args)
	if r.IsError || again.Result["event_id"] != created.Result["event_id"] || again.Result["replayed"] != true || writes != 1 {
		t.Fatalf("retry = %+v, provider writes %d: %s", again, writes, mcpResultText(r))
	}
	event, r := mcpCall[mcpEvent](t, session, "read_event", map[string]any{"event_id": created.Result["event_id"]})
	if r.IsError || event.Start != "2026-10-09T12:30:00+02:00" || event.TimeZone != "Europe/Rome" {
		t.Fatalf("created event = %+v %s", event, mcpResultText(r))
	}

	for _, bad := range []map[string]any{
		{"calendar_id": "two-source", "summary": "x", "start": "2026-10-09T12:30", "end": "2026-10-09T13:30", "time_zone": "Europe/Rome"},
		{"calendar_id": "one-source", "summary": "x", "start": "9 October", "end": "2026-10-09T13:30", "time_zone": "Europe/Rome"},
		{"calendar_id": "one-source", "summary": "x", "start": "2026-10-09", "end": "2026-10-09", "all_day": true, "time_zone": "Not/AZone"},
	} {
		if _, r := mcpCall[mcpCreateEventOut](t, session, "create_event", bad); !r.IsError {
			t.Fatalf("created %v", bad)
		}
	}
	// The client chooses the request ID, so it is checked before anything
	// else and the answer says what to do instead.
	notAUUID := map[string]any{"calendar_id": "one-source", "summary": "x", "start": "2026-10-09T12:30", "end": "2026-10-09T13:30",
		"time_zone": "Europe/Rome", "request_id": "lunch-friday"}
	if _, r := mcpCall[mcpCreateEventOut](t, session, "create_event", notAUUID); !r.IsError ||
		!strings.Contains(mcpResultText(r), "request_id must be a UUID; omit it and one is made") {
		t.Fatalf("a request_id that is not a UUID: %s", mcpResultText(r))
	}
	if writes != 1 {
		t.Fatalf("a refused event reached the provider: %d writes", writes)
	}

	if _, r := mcpCall[mcpChangeOut](t, session, "delete_event", map[string]any{"event_id": "untouched", "summary": "Keep me"}); !r.IsError || !strings.Contains(mcpResultText(r), "confirm") {
		t.Fatalf("delete without confirm: %s", mcpResultText(r))
	}
	if _, err := h.db.GetCalendarEvent(t.Context(), "one", "untouched"); err != nil {
		t.Fatal("delete without confirm removed the event")
	}
	// Gofer's own rule reaches the client: a guest can't delete an invitation.
	if _, r := mcpCall[mcpChangeOut](t, session, "delete_event", map[string]any{"event_id": "edit-event", "summary": "Original", "confirm": true}); !r.IsError || !strings.Contains(mcpResultText(r), "organizer") {
		t.Fatalf("a guest deleted an invitation: %s", mcpResultText(r))
	}
	if out, r := mcpCall[mcpChangeOut](t, session, "delete_event", map[string]any{"event_id": "untouched", "summary": "Keep me", "confirm": true}); r.IsError || out.Result["deleted"] != true {
		t.Fatalf("delete_event = %+v %s", out, mcpResultText(r))
	}
	if _, err := h.db.GetCalendarEvent(t.Context(), "one", "untouched"); err == nil {
		t.Fatal("deleted event is still there")
	}
	if _, r := mcpCall[mcpChangeOut](t, session, "delete_event", map[string]any{"event_id": "two-event", "summary": "Not yours", "confirm": true}); !r.IsError || !strings.Contains(mcpResultText(r), errMCPNoEvent.Error()) {
		t.Fatal("deleted another user's event")
	}
}

func TestMCPCalendarAnswersInvitations(t *testing.T) {
	for _, tc := range []struct {
		name      string
		recurring bool
		series    bool
		scope     string
	}{
		{"single event", false, false, "event"},
		{"one date of a series", true, false, "occurrence"},
		{"whole series", true, true, "series"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := calendarResponseFixture(t, tc.recurring)
			sent := ""
			send := h.calendarSendResponse
			h.calendarSendResponse = func(ctx context.Context, source storage.CalendarSource, event storage.CalendarEvent, target calendarResponseTarget, response string) (calendarResponseResult, error) {
				if target.Scope != tc.scope {
					t.Fatalf("answered scope %q, want %q", target.Scope, tc.scope)
				}
				sent = response
				return send(ctx, source, event, target, response)
			}
			session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
			out, r := mcpCall[mcpChangeOut](t, session, "respond_to_event", map[string]any{"event_id": "edit-event", "response": "accepted", "series": tc.series, "recipients": []string{"host@example.com"}})
			if r.IsError || sent != "accepted" {
				t.Fatalf("respond_to_event = %+v, sent %q: %s", out, sent, mcpResultText(r))
			}
			if _, r := mcpCall[mcpChangeOut](t, session, "respond_to_event", map[string]any{"event_id": "edit-event", "response": "maybe"}); !r.IsError {
				t.Fatal("accepted an unknown answer")
			}
		})
	}
}

func TestMCPCreateEventInvitesFromAnAddressTheTokenMaySendAs(t *testing.T) {
	h := mcpCalendarFixture(t)
	if _, err := h.db.Write().Exec(`UPDATE calendar_sources SET provider='caldav' WHERE id='one-source'`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Write().Exec(`INSERT INTO account_identities(id,account_id,name,email) VALUES('team','one-account','Sales team','team@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := h.db.MergeUISettings(t.Context(), "one", map[string]string{sharedmailbox.KeyAutoIdentities: "true"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.db.ApplySharedMailboxDiscovery(t.Context(), "one-account", []string{"support@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	var from []string
	h.calendarCreateEvent = func(_ context.Context, _ storage.CalendarSource, draft calendar.EventDraft) (calendar.RemoteEvent, error) {
		from = append(from, draft.From)
		return calendarCreatedRemote(draft), nil
	}
	args := map[string]any{"calendar_id": "one-source", "summary": "Lunch on Friday?", "start": "2026-10-09T12:30", "end": "2026-10-09T13:30",
		"time_zone": "Europe/Rome", "guests": []string{"alex@example.com"}}
	create := func(session *mcp.ClientSession, address string) *mcp.CallToolResult {
		args["from"] = address
		_, r := mcpCall[mcpCreateEventOut](t, session, "create_event", args)
		return r
	}
	scopes := []string{MCPScopeCalendarRead, MCPScopeCalendarManage}
	whole := mcpCalendarSession(t, h, scopes)
	for _, address := range []string{"Team@example.com", "support@example.com"} {
		if r := create(whole, address); r.IsError {
			t.Fatalf("from %s: %s", address, mcpResultText(r))
		}
	}
	limited := mcpCalendarSession(t, h, scopes, mcpOwnMailboxKey("one-account"))
	if r := create(limited, "team@example.com"); r.IsError {
		t.Fatalf("limited token, own identity: %s", mcpResultText(r))
	}
	if r := create(limited, "support@example.com"); !r.IsError || !strings.Contains(mcpResultText(r), "may not send as") {
		t.Fatalf("limited token invited from a shared mailbox it can't reach: %s", mcpResultText(r))
	}
	if strings.Join(from, " ") != "team@example.com support@example.com team@example.com" {
		t.Fatalf("invited from %v", from)
	}
}

// An answer is emailed from the address that is invited, so a token without
// that shared mailbox can't give it.
func TestMCPRespondToEventNeedsTheInvitedMailbox(t *testing.T) {
	h := calendarResponseFixture(t, false)
	if _, err := h.db.Write().Exec(`UPDATE calendar_sources SET provider='caldav' WHERE id='one-source'`); err != nil {
		t.Fatal(err)
	}
	if err := h.db.MergeUISettings(t.Context(), "one", map[string]string{sharedmailbox.KeyAutoIdentities: "true"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.db.ApplySharedMailboxDiscovery(t.Context(), "one-account", []string{"support@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Write().Exec(`INSERT INTO account_identities(id,account_id,email) VALUES('team','one-account','team@example.com')`); err != nil {
		t.Fatal(err)
	}
	sent := 0
	send := h.calendarSendResponse
	h.calendarSendResponse = func(ctx context.Context, source storage.CalendarSource, event storage.CalendarEvent, target calendarResponseTarget, response string) (calendarResponseResult, error) {
		sent++
		return send(ctx, source, event, target, response)
	}
	limited := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage}, mcpOwnMailboxKey("one-account"))
	args := map[string]any{"event_id": "edit-event", "response": "accepted", "recipients": []string{"host@example.com"}}
	for _, invited := range []string{"support@example.com", "team@example.com"} {
		if _, err := h.db.Write().Exec(`UPDATE calendar_events SET organizer_email='host@example.com',attendees_json=? WHERE id='edit-event'`, `[{"email":"`+invited+`"}]`); err != nil {
			t.Fatal(err)
		}
		_, r := mcpCall[mcpChangeOut](t, limited, "respond_to_event", args)
		if invited == "support@example.com" {
			if !r.IsError || sent != 0 || !strings.Contains(mcpResultText(r), "may not send as support@example.com") {
				t.Fatalf("answered for a mailbox the token can't reach, sent %d: %s", sent, mcpResultText(r))
			}
		} else if r.IsError || sent != 1 {
			t.Fatalf("answer from the account's alias, sent %d: %s", sent, mcpResultText(r))
		}
	}
}
