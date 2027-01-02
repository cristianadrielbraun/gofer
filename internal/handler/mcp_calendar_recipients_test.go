package handler

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpRefusedRecipients calls tool with args and each of the recipients that
// leave out or add to emailed, and wants every call refused naming emailed.
func mcpRefusedRecipients(t *testing.T, call func(map[string]any) (bool, string), args map[string]any, emailed string) {
	t.Helper()
	for _, recipients := range []any{nil, []string{}, []string{"eve@example.org"}, []string{emailed, "eve@example.org"}} {
		args["recipients"] = recipients
		if recipients == nil {
			delete(args, "recipients")
		}
		if isErr, text := call(args); !isErr || !strings.Contains(text, "recipients must be exactly the addresses this change emails: "+emailed) {
			t.Fatalf("recipients %v: %v %s", recipients, isErr, text)
		}
	}
}

// The providers below email the guests as the real ones do, and see the MCP
// call's own context: the call's recipients reach where the emails are known.
func TestMCPUpdateEventNamesWhoItEmails(t *testing.T) {
	h := calendarUpdateFixture(t)
	writes := 0
	update := h.calendarUpdateEvent
	h.calendarUpdateEvent = func(ctx context.Context, source storage.CalendarSource, existing storage.CalendarEvent, draft calendar.EventDraft) (calendar.RemoteEvent, error) {
		if err := calendarCheckEmailed(ctx, "one@example.com", draft.Guests); err != nil {
			return calendar.RemoteEvent{}, err
		}
		writes++
		return update(ctx, source, existing, draft)
	}
	session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
	call := func(args map[string]any) (bool, string) {
		_, r := mcpCall[mcpChangeOut](t, session, "update_event", args)
		return r.IsError, mcpResultText(r)
	}
	args := map[string]any{"event_id": "edit-event", "guests": []string{"Alex <alex@example.com>"}}
	mcpRefusedRecipients(t, call, args, "alex@example.com")
	if writes != 0 {
		t.Fatalf("a refused change reached the provider %d times", writes)
	}
	args["recipients"] = []string{"ALEX@example.com", "one@example.com"}
	if isErr, text := call(args); isErr || writes != 1 {
		t.Fatalf("update_event naming its guest: %s", text)
	}
}

func TestMCPDeleteEventNamesWhoItEmails(t *testing.T) {
	h := mcpCalendarFixture(t)
	deletes := 0
	h.calendarDeleteEvent = func(ctx context.Context, _ storage.CalendarSource, event storage.CalendarEvent) error {
		if err := calendarCheckEmailedAttendees(ctx, event.OrganizerEmail, json.RawMessage(event.AttendeesJSON), nil); err != nil {
			return err
		}
		deletes++
		return nil
	}
	if _, err := h.db.Write().Exec(`UPDATE calendar_events SET etag = '"u1"' WHERE id = 'untouched'`); err != nil {
		t.Fatal(err)
	}
	session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
	call := func(args map[string]any) (bool, string) {
		_, r := mcpCall[mcpChangeOut](t, session, "delete_event", args)
		return r.IsError, mcpResultText(r)
	}

	// An event without guests emails nobody, so it needs no recipients.
	if isErr, text := call(map[string]any{"event_id": "untouched", "summary": "Keep me", "confirm": true}); isErr || deletes != 1 {
		t.Fatalf("delete an event without guests: %s", text)
	}

	if _, err := h.db.Write().Exec(`UPDATE calendar_events SET etag = '"e1"', response_status = 'organizer', organizer_email = 'one@example.com', attendees_json = '[{"email":"one@example.com","organizer":true},{"email":"alex@example.com"}]' WHERE id = 'edit-event'`); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"event_id": "edit-event", "summary": "Original", "confirm": true}
	mcpRefusedRecipients(t, call, args, "alex@example.com")
	if deletes != 1 {
		t.Fatalf("a refused deletion reached the provider")
	}
	args["recipients"] = []string{"Alex <alex@example.com>"}
	if isErr, text := call(args); isErr || deletes != 2 {
		t.Fatalf("delete naming its guest: %s", text)
	}
}

// mcpRespondSession answers invitations through respond_to_event, for an
// invitation whose provider names organizer, and counts the answers sent.
func mcpRespondSession(t *testing.T, organizer string) (func(map[string]any) (bool, string), *int) {
	t.Helper()
	h := calendarResponseFixture(t, false)
	if _, err := h.db.Write().Exec(`UPDATE calendar_events SET organizer_email = ? WHERE id = 'edit-event'`, organizer); err != nil {
		t.Fatal(err)
	}
	sent := 0
	send := h.calendarSendResponse
	h.calendarSendResponse = func(ctx context.Context, source storage.CalendarSource, event storage.CalendarEvent, target calendarResponseTarget, response string) (calendarResponseResult, error) {
		sent++
		return send(ctx, source, event, target, response)
	}
	session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
	return func(args map[string]any) (bool, string) {
		_, r := mcpCall[mcpChangeOut](t, session, "respond_to_event", args)
		return r.IsError, mcpResultText(r)
	}, &sent
}

func TestMCPRespondToEventNamesTheOrganizer(t *testing.T) {
	call, sent := mcpRespondSession(t, "host@example.com")
	args := map[string]any{"event_id": "edit-event", "response": "accepted"}
	mcpRefusedRecipients(t, call, args, "host@example.com")
	if *sent != 0 {
		t.Fatalf("a refused answer was sent %d times", *sent)
	}
	args["recipients"] = []string{"Host <HOST@example.com>"}
	if isErr, text := call(args); isErr || *sent != 1 {
		t.Fatalf("answer naming the organizer: %s", text)
	}
}

// An answer always goes to the invitation's organizer. When the provider
// does not say who that is, nobody can name them, and the answer is refused
// rather than sent to someone the call did not name.
func TestMCPRespondToEventRefusesAnUnknownOrganizer(t *testing.T) {
	call, sent := mcpRespondSession(t, "")
	for _, recipients := range []any{nil, []string{"host@example.com"}} {
		args := map[string]any{"event_id": "edit-event", "response": "accepted"}
		if recipients != nil {
			args["recipients"] = recipients
		}
		if isErr, text := call(args); !isErr || !strings.Contains(text, "organizer") {
			t.Fatalf("recipients %v: %v %s", recipients, isErr, text)
		}
	}
	if *sent != 0 {
		t.Fatalf("an answer to nobody known was sent %d times", *sent)
	}
}
