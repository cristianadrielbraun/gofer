package handler

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
	ical "github.com/emersion/go-ical"
)

func invitationTestMail(from, method, events string) []byte {
	return []byte("From: Host <" + from + ">\r\nTo: guest@example.com\r\nMIME-Version: 1.0\r\nContent-Type: text/calendar; method=" + method + "; charset=utf-8\r\n\r\n" +
		"BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Test//EN\r\nMETHOD:" + method + "\r\n" + events + "END:VCALENDAR\r\n")
}

func invitationTestEvent(sequence, extra string) string {
	return "BEGIN:VEVENT\r\nUID:invite-uid\r\nSEQUENCE:" + sequence + "\r\nDTSTAMP:20261001T000000Z\r\nDTSTART:20261002T070000Z\r\nDTEND:20261002T080000Z\r\nSUMMARY:Planning\r\n" +
		"ORGANIZER;CN=Host:mailto:host@example.com\r\nATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:guest@example.com\r\n" + extra + "END:VEVENT\r\n"
}

func TestMailInvitationIsFromItsOrganizerToTheAccount(t *testing.T) {
	if _, err := readMailInvitation(invitationTestMail("host@example.com", "REQUEST", invitationTestEvent("0", "")), "invite-uid", []string{"guest@example.com"}, false); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{
		"another sender":  invitationTestMail("someone@example.com", "REQUEST", invitationTestEvent("0", "")),
		"not invited":     invitationTestMail("host@example.com", "REQUEST", strings.Replace(invitationTestEvent("0", ""), "guest@example.com", "other@example.com", 1)),
		"own meeting":     invitationTestMail("guest@example.com", "REQUEST", strings.Replace(invitationTestEvent("0", ""), "ORGANIZER;CN=Host:mailto:host@example.com", "ORGANIZER:mailto:guest@example.com", 1)),
		"a reply":         invitationTestMail("host@example.com", "REPLY", invitationTestEvent("0", "")),
		"another event":   invitationTestMail("host@example.com", "REQUEST", strings.Replace(invitationTestEvent("0", ""), "invite-uid", "other-uid", 1)),
		"date with rule":  invitationTestMail("host@example.com", "REQUEST", invitationTestEvent("0", "RECURRENCE-ID:20261002T070000Z\r\nRRULE:FREQ=DAILY\r\n")),
		"extra dates":     invitationTestMail("host@example.com", "REQUEST", invitationTestEvent("0", "RDATE:20261005T070000Z\r\n")),
		"invalid version": invitationTestMail("host@example.com", "REQUEST", invitationTestEvent("x", "")),
	} {
		if _, err := readMailInvitation(raw, "invite-uid", []string{"guest@example.com"}, false); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// The user is invited at one address in the whole invitation, and it is that
// address whose answer the calendar then keeps.
func TestMailInvitationToAnAlias(t *testing.T) {
	event := func(guest, extra string) string {
		return strings.Replace(invitationTestEvent("0", extra), "guest@example.com", guest, 1)
	}
	series := event("desk@example.com", "RRULE:FREQ=DAILY;COUNT=3\r\n")
	date := "RECURRENCE-ID:20261003T070000Z\r\n"
	for name, test := range map[string]struct{ events, account string }{
		"alias":                      {event("Desk@example.com", ""), "desk@example.com"},
		"account and alias":          {event("desk@example.com", "ATTENDEE:mailto:alex@example.com\r\n"), "alex@example.com"},
		"same alias on a date":       {series + event("desk@example.com", date), "desk@example.com"},
		"another alias on a date":    {series + event("team@example.com", date), ""},
		"nobody":                     {event("other@example.com", ""), ""},
		"organized by the account":   {strings.Replace(event("desk@example.com", ""), "host@example.com", "alex@example.com", 1), ""},
		"organized by another alias": {strings.Replace(event("desk@example.com", ""), "host@example.com", "team@example.com", 1), "desk@example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			invitation, err := readMailInvitation(invitationTestMail("host@example.com", "REQUEST", test.events), "invite-uid", []string{"alex@example.com", "team@example.com", "desk@example.com"}, true)
			if (err == nil) != (test.account != "") || err == nil && invitation.account != test.account {
				t.Fatalf("invited as %q, want %q, %v", invitation.account, test.account, err)
			}
		})
	}

	source, credentials, body := invitationTestCalendar(t)
	invitation, err := readMailInvitation(invitationTestMail("host@example.com", "REQUEST", strings.Replace(event("desk@example.com", ""), "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1)), "invite-uid", []string{"alex@example.com", "desk@example.com"}, false)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := applyCalDAVInvitation(davTestContext(t), source, credentials, invitation, storage.CalendarEvent{})
	if err != nil || !strings.Contains(body(endpoint), "desk@example.com") || strings.Contains(body(endpoint), "PARTSTAT=ACCEPTED") {
		t.Fatalf("added with the sender's answer: %v %s", err, body(endpoint))
	}
}

func TestCalDAVInvitationAddUpdateAndCancel(t *testing.T) {
	var mu sync.Mutex
	resources := map[string]string{}
	versions := map[string]int{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		path := r.URL.Path
		etag := func() string { return `"v` + strings.Repeat("1", versions[path]+1) + `"` }
		switch r.Method {
		case "PUT":
			_, exists := resources[path]
			if (r.Header.Get("If-None-Match") == "*" && exists) || (r.Header.Get("If-Match") != "" && r.Header.Get("If-Match") != etag()) {
				w.WriteHeader(412)
				return
			}
			data, _ := io.ReadAll(r.Body)
			resources[path] = string(data)
			if exists {
				versions[path]++
			}
			w.WriteHeader(201)
		case "GET":
			body, ok := resources[path]
			if !ok {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("ETag", etag())
			io.WriteString(w, body)
		case "DELETE":
			if r.Header.Get("If-Match") != etag() {
				w.WriteHeader(412)
				return
			}
			delete(resources, path)
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	prior := davHTTPTransport
	davHTTPTransport = server.Client().Transport
	defer func() { davHTTPTransport = prior }()
	source := storage.CalendarSource{ID: "source", AccountID: "account", Provider: "caldav", RemoteID: server.URL + "/cal/", AccessRole: "owner"}
	credentials := calendarCredentials{username: "user", password: "pass", baseURL: source.RemoteID}
	invitation := func(method, events string) mailInvitation {
		t.Helper()
		result, err := readMailInvitation(invitationTestMail("host@example.com", method, events), "invite-uid", []string{"guest@example.com"}, false)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	cached := func(endpoint string) storage.CalendarEvent {
		mu.Lock()
		defer mu.Unlock()
		path := strings.TrimPrefix(endpoint, server.URL)
		return storage.CalendarEvent{ID: "cached", SourceID: "source", SourceProvider: "caldav", RemoteID: endpoint, ETag: `"v` + strings.Repeat("1", versions[path]+1) + `"`}
	}
	body := func(endpoint string) string {
		mu.Lock()
		defer mu.Unlock()
		return resources[strings.TrimPrefix(endpoint, server.URL)]
	}

	// Adding: the invitation becomes a calendar event, without its METHOD.
	weekly := invitationTestEvent("0", "RRULE:FREQ=WEEKLY;COUNT=4\r\n")
	endpoint, err := applyCalDAVInvitation(davTestContext(t), source, credentials, invitation("REQUEST", weekly), storage.CalendarEvent{})
	if err != nil || !strings.Contains(body(endpoint), "RRULE:FREQ=WEEKLY") || strings.Contains(body(endpoint), "METHOD") {
		t.Fatalf("add: %v %s", err, body(endpoint))
	}
	// A newer version replaces it; an older one is refused.
	moved := strings.Replace(strings.Replace(weekly, "SEQUENCE:0", "SEQUENCE:1", 1), "SUMMARY:Planning", "SUMMARY:Moved planning", 1)
	if _, err := applyCalDAVInvitation(davTestContext(t), source, credentials, invitation("REQUEST", moved), cached(endpoint)); err != nil || !strings.Contains(body(endpoint), "Moved planning") {
		t.Fatalf("update: %v %s", err, body(endpoint))
	}
	var refusal calendarInvitationRefusal
	if _, err := applyCalDAVInvitation(davTestContext(t), source, credentials, invitation("REQUEST", weekly), cached(endpoint)); !errors.As(err, &refusal) {
		t.Fatalf("older version accepted: %v", err)
	}
	// Cancelling one date removes just that date.
	date := "BEGIN:VEVENT\r\nUID:invite-uid\r\nSEQUENCE:2\r\nDTSTAMP:20261001T000000Z\r\nRECURRENCE-ID:20261009T070000Z\r\nDTSTART:20261009T070000Z\r\nDTEND:20261009T080000Z\r\nSUMMARY:Moved planning\r\nORGANIZER:mailto:host@example.com\r\nATTENDEE:mailto:guest@example.com\r\nSTATUS:CANCELLED\r\nEND:VEVENT\r\n"
	if _, err := applyCalDAVInvitation(davTestContext(t), source, credentials, invitation("CANCEL", date), cached(endpoint)); err != nil || !strings.Contains(body(endpoint), "EXDATE:20261009T070000Z") {
		t.Fatalf("date cancel: %v %s", err, body(endpoint))
	}
	// Someone else's event with the same UID is never changed.
	other := cached(endpoint)
	mu.Lock()
	resources[strings.TrimPrefix(endpoint, server.URL)] = strings.ReplaceAll(resources[strings.TrimPrefix(endpoint, server.URL)], "mailto:host@example.com", "mailto:intruder@example.com")
	mu.Unlock()
	if _, err := applyCalDAVInvitation(davTestContext(t), source, credentials, invitation("CANCEL", invitationTestEvent("3", "STATUS:CANCELLED\r\n")), other); !errors.As(err, &refusal) {
		t.Fatalf("another organizer's event changed: %v", err)
	}
	mu.Lock()
	resources[strings.TrimPrefix(endpoint, server.URL)] = strings.ReplaceAll(resources[strings.TrimPrefix(endpoint, server.URL)], "mailto:intruder@example.com", "mailto:host@example.com")
	mu.Unlock()
	// Cancelling the whole event removes it.
	if _, err := applyCalDAVInvitation(davTestContext(t), source, credentials, invitation("CANCEL", invitationTestEvent("3", "STATUS:CANCELLED\r\n")), cached(endpoint)); err != nil || body(endpoint) != "" {
		t.Fatalf("cancel: %v %s", err, body(endpoint))
	}
	// A cancellation can't add an event.
	if _, err := applyCalDAVInvitation(davTestContext(t), source, credentials, invitation("CANCEL", invitationTestEvent("4", "")), storage.CalendarEvent{}); !errors.As(err, &refusal) {
		t.Fatalf("cancellation added an event: %v", err)
	}
}

// invitationTestCalendar is a calendar server that keeps what is written to
// it. With scheduling it answers the organizers of its people's invitations
// and invites the guests of their events by itself, for the addresses given.
func invitationTestCalendar(t *testing.T, addresses ...string) (source storage.CalendarSource, credentials calendarCredentials, body func(endpoint string) string) {
	t.Helper()
	var mu sync.Mutex
	resources := map[string]string{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case "OPTIONS":
			if len(addresses) > 0 {
				w.Header().Set("DAV", "1, calendar-access, calendar-auto-schedule")
			}
		case "PROPFIND":
			prop := "<d:current-user-principal><d:href>/principal/</d:href></d:current-user-principal>"
			if r.URL.Path == "/principal/" {
				prop = "<c:calendar-user-address-set><d:href>mailto:" + strings.Join(addresses, "</d:href><d:href>mailto:") + "</d:href></c:calendar-user-address-set>"
			}
			w.WriteHeader(207)
			io.WriteString(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:response><d:href>`+r.URL.Path+`</d:href><d:propstat><d:prop>`+prop+`</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`)
		case "PUT":
			data, _ := io.ReadAll(r.Body)
			resources[r.URL.Path] = string(data)
			w.WriteHeader(201)
		case "GET":
			w.Header().Set("ETag", `"v1"`)
			io.WriteString(w, resources[r.URL.Path])
		}
	}))
	t.Cleanup(server.Close)
	prior := davHTTPTransport
	davHTTPTransport = server.Client().Transport
	t.Cleanup(func() { davHTTPTransport = prior })
	source = storage.CalendarSource{ID: "source", AccountID: "account", Provider: "caldav", RemoteID: server.URL + "/cal/", AccessRole: "owner"}
	return source, calendarCredentials{username: "user", password: "pass", baseURL: source.RemoteID}, func(endpoint string) string {
		mu.Lock()
		defer mu.Unlock()
		if endpoint == "" {
			return strings.Join(slices.Collect(maps.Values(resources)), "\n")
		}
		// Long lines are folded.
		return strings.ReplaceAll(resources[strings.TrimPrefix(endpoint, server.URL)], "\r\n ", "")
	}
}

// Whoever sends an invitation doesn't answer it for the reader, or have the
// calendar server email anyone.
func TestInvitationIsAddedUnansweredAndWithoutEmailAlarms(t *testing.T) {
	source, credentials, body := invitationTestCalendar(t, "guest@example.com", "guest.alias@example.com")
	apply := func(events string, existing storage.CalendarEvent) (string, error) {
		t.Helper()
		invitation, err := readMailInvitation(invitationTestMail("host@example.com", "REQUEST", events), "invite-uid", []string{"guest@example.com"}, false)
		if err != nil {
			t.Fatal(err)
		}
		return applyCalDAVInvitation(davTestContext(t), source, credentials, invitation, existing)
	}
	event := func(sequence, answer string) string {
		return strings.Replace(invitationTestEvent(sequence, "ATTENDEE;PARTSTAT="+answer+":mailto:guest.alias@example.com\r\n"+
			"ATTENDEE;PARTSTAT=ACCEPTED:mailto:sam@example.org\r\n"+
			"BEGIN:VALARM\r\nACTION:EMAIL\r\nTRIGGER:-PT5M\r\nSUMMARY:Hello\r\nDESCRIPTION:Hello\r\nATTENDEE:mailto:third@example.net\r\nEND:VALARM\r\n"+
			"BEGIN:VALARM\r\nACTION:AUDIO\r\nTRIGGER:-PT6M\r\nATTACH:https://example.net/sound\r\nEND:VALARM\r\n"+
			"BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT15M\r\nDESCRIPTION:Reminder\r\nATTENDEE:mailto:third@example.net\r\nEND:VALARM\r\n"),
			"PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:guest@", "PARTSTAT="+answer+";RSVP=TRUE:mailto:guest@", 1)
	}
	answers := func(endpoint string) map[string]string {
		t.Helper()
		cal, err := ical.NewDecoder(strings.NewReader(body(endpoint))).Decode()
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]string{}
		for _, person := range cal.Events()[0].Props["ATTENDEE"] {
			found[calendarReplyAddress(person.Value)] = person.Params.Get("PARTSTAT")
		}
		return found
	}

	endpoint, err := apply(event("0", "ACCEPTED"), storage.CalendarEvent{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"guest@example.com": "NEEDS-ACTION", "guest.alias@example.com": "NEEDS-ACTION", "sam@example.org": "ACCEPTED"}
	if got := answers(endpoint); !maps.Equal(got, want) {
		t.Fatalf("answers = %v, want %v", got, want)
	}
	saved := body(endpoint)
	if strings.Contains(saved, "third@example.net") || strings.Contains(saved, "ACTION:EMAIL") || strings.Contains(saved, "ACTION:AUDIO") {
		t.Fatalf("saved with the sender's alarms:\n%s", saved)
	}
	if strings.Count(saved, "BEGIN:VALARM") != 1 || !strings.Contains(saved, "TRIGGER:-PT15M") {
		t.Fatalf("the reminder on the reader's devices is gone:\n%s", saved)
	}

	// A change keeps the answer the reader gave, whatever the sender says it
	// was, unless the sender asks again.
	reader := storage.CalendarEvent{ID: "cached", SourceID: "source", SourceProvider: "caldav", RemoteID: endpoint, ETag: `"v1"`}
	for _, step := range []struct{ saved, sent, want string }{
		{"DECLINED", "ACCEPTED", "DECLINED"},
		{"ACCEPTED", "ACCEPTED", "ACCEPTED"},
		{"NEEDS-ACTION", "TENTATIVE", "NEEDS-ACTION"},
		{"ACCEPTED", "NEEDS-ACTION", "NEEDS-ACTION"},
	} {
		request, _ := http.NewRequest("PUT", endpoint, strings.NewReader("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Test//EN\r\n"+event("0", step.saved)+"END:VCALENDAR\r\n"))
		if response, err := davHTTPTransport.RoundTrip(request); err != nil {
			t.Fatal(err)
		} else {
			response.Body.Close()
		}
		if _, err := apply(event("1", step.sent), reader); err != nil {
			t.Fatal(err)
		}
		if got := answers(endpoint)["guest@example.com"]; got != step.want {
			t.Fatalf("answered %s, sender says %s: saved %s, want %s", step.saved, step.sent, got, step.want)
		}
	}
}

// An event organized by the reader would have the calendar server invite its
// guests, whom the sender chose. Its organizer may be another address of the
// reader's, which only the server knows.
func TestInvitationOrganizedByTheReadersOtherAddressIsRefused(t *testing.T) {
	source, credentials, body := invitationTestCalendar(t, "guest@example.com", "Guest.Alias@example.com")
	event := strings.Replace(invitationTestEvent("0", "ATTENDEE:mailto:third@example.net\r\n"), "mailto:host@example.com", "mailto:guest.alias@example.com", 1)
	for _, from := range []string{"guest.alias@example.com", "someone@example.net"} {
		invitation, err := readMailInvitation(invitationTestMail(from, "REQUEST", event), "invite-uid", []string{"guest@example.com"}, true)
		if err != nil {
			t.Fatal(err)
		}
		var refusal calendarInvitationRefusal
		if _, err := applyCalDAVInvitation(davTestContext(t), source, credentials, invitation, storage.CalendarEvent{}); !errors.As(err, &refusal) || body("") != "" {
			t.Fatalf("from %s: %v, saved %q", from, err, body(""))
		}
	}
}

func TestMailCalendarInvitationOffer(t *testing.T) {
	sources := []storage.CalendarSource{{ID: "caldav", AccountID: "account", Provider: "caldav", Name: "Personal", AccessRole: "owner"}}
	start, end := time.Date(2026, 10, 2, 7, 0, 0, 0, time.UTC), time.Date(2026, 10, 2, 8, 0, 0, 0, time.UTC)
	saved, newer := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	item := mailCalendarEvent{UID: "invite-uid", Method: "REQUEST", Summary: "Planning", Organizer: "host@example.com", Invited: true, Start: &start, End: &end, Modified: &newer}
	cached := storage.CalendarEvent{ID: "event", SourceProvider: "caldav", Summary: "Planning", StartAt: &start, EndAt: &end, OrganizerEmail: "host@example.com", AccountEmail: "guest@example.com", ProviderUpdatedAt: &saved}
	label := func(item mailCalendarEvent, candidates []storage.CalendarEvent, sources []storage.CalendarSource) string {
		if offer := mailCalendarInvitationOffer(context.Background(), item, candidates, sources, "account", "guest@example.com"); offer != nil {
			return offer.Label
		}
		return ""
	}
	if got := label(item, nil, sources); got != "Add to calendar" {
		t.Errorf("new invitation: %q", got)
	}
	if got := label(item, []storage.CalendarEvent{cached}, sources); got != "" {
		t.Errorf("invitation already in the calendar: %q", got)
	}
	changed := item
	changed.Summary = "Moved planning"
	if got := label(changed, []storage.CalendarEvent{cached}, sources); got != "Update in calendar" {
		t.Errorf("changed invitation: %q", got)
	}
	// An older email, or one whose age is unknown, never offers to replace the calendar.
	older := changed
	older.Modified = &saved
	if got := label(older, []storage.CalendarEvent{cached}, sources); got != "" {
		t.Errorf("older invitation: %q", got)
	}
	undated := changed
	undated.Modified = nil
	if got := label(undated, []storage.CalendarEvent{cached}, sources); got != "" {
		t.Errorf("undated invitation: %q", got)
	}
	cancel := item
	cancel.Method, cancel.Cancelled = "CANCEL", true
	if got := label(cancel, []storage.CalendarEvent{cached}, sources); got != "Remove from calendar" {
		t.Errorf("cancellation: %q", got)
	}
	if got := label(cancel, nil, sources); got != "" {
		t.Errorf("cancellation of an event not in the calendar: %q", got)
	}
	google := cached
	google.SourceProvider = "gmail"
	if got := label(changed, []storage.CalendarEvent{google}, sources); got != "" {
		t.Errorf("an event in another kind of calendar: %q", got)
	}
	if got := label(item, nil, []storage.CalendarSource{{ID: "gmail", AccountID: "account", Provider: "gmail", AccessRole: "owner"}}); got != "" {
		t.Errorf("an account without CalDAV calendars: %q", got)
	}
	own := item
	own.Organizer = "guest@example.com"
	if got := label(own, nil, sources); got != "" {
		t.Errorf("the account's own meeting: %q", got)
	}
}

// A card offering to update the calendar shows the invitation's new details.
func TestMailCalendarInvitationCardShowsTheNewDetails(t *testing.T) {
	sources := []storage.CalendarSource{{ID: "caldav", AccountID: "account", Provider: "caldav", Name: "Personal", AccessRole: "owner"}}
	old, oldEnd := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	moved, movedEnd := old.Add(time.Hour), oldEnd.Add(time.Hour)
	saved, newer := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	cached := storage.CalendarEvent{ID: "event", SourceProvider: "caldav", Summary: "Planning", StartAt: &old, EndAt: &oldEnd, OrganizerEmail: "host@example.com", AccountEmail: "guest@example.com", ProviderUpdatedAt: &saved}
	item := mailCalendarEvent{UID: "invite-uid", Method: "REQUEST", Summary: "Planning", Organizer: "host@example.com", Invited: true, Start: &moved, End: &movedEnd, Modified: &newer}
	card := mailCalendarEventCard(context.Background(), item, cached, true, time.UTC, "1", func(storage.CalendarEvent) bool { return true })
	before := card.Time
	mailCalendarInvitationCard(context.Background(), &card, item, []storage.CalendarEvent{cached}, sources, "account", "guest@example.com", time.UTC)
	if card.Invitation == nil || card.Invitation.Label != "Update in calendar" || card.Time == before || card.Time != mailCalendarCard(context.Background(), item, time.UTC).Time {
		t.Fatalf("card shows %q (was %q), offer %+v", card.Time, before, card.Invitation)
	}
}
