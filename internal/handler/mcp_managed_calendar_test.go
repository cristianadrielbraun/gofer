package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// In managed mode the calendar tools change the caller's own calendar,
// through the CalDAV server it lives on, as the managed web app does.

// managedDAVResource is one event file on managedDAV, at version.
type managedDAVResource struct {
	body    string
	version int
	// invitation marks someone else's invitation: once answered, its
	// organizer reads as told, as a server that schedules marks it.
	invitation bool
}

// managedDAV is Alex's CalDAV server: it schedules, it knows Alex as
// alex@example.com, and it keeps what is written to it.
type managedDAV struct {
	mu        sync.Mutex
	server    *httptest.Server
	resources map[string]*managedDAVResource
	puts      []string
}

func newManagedDAV(t *testing.T) *managedDAV {
	t.Helper()
	d := &managedDAV{resources: map[string]*managedDAVResource{}}
	d.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, ok := r.BasicAuth(); !ok || user != "alex-dav" || password != "dav-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		resource := d.resources[r.URL.Path]
		switch r.Method {
		case "OPTIONS":
			w.Header().Set("DAV", "1, calendar-access, calendar-auto-schedule")
			w.WriteHeader(http.StatusOK)
		case "PROPFIND":
			props := `<d:current-user-principal><d:href>/principal/</d:href></d:current-user-principal>`
			if r.URL.Path == "/principal/" {
				props = `<c:calendar-user-address-set><d:href>mailto:alex@example.com</d:href></c:calendar-user-address-set>`
			}
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:response><d:href>%s</d:href><d:propstat><d:prop>%s</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, r.URL.Path, props)
		case "REPORT":
			w.WriteHeader(http.StatusMultiStatus)
			io.WriteString(w, `<d:multistatus xmlns:d="DAV:"/>`)
		case "GET":
			if resource == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			body := resource.body
			if resource.invitation && resource.version > 1 {
				cal, err := calendarUpdateDecodeICS([]byte(body))
				if err != nil {
					t.Error(err)
					return
				}
				for _, event := range cal.Events() {
					event.Props.Get("ORGANIZER").Params.Set("SCHEDULE-STATUS", "1.2")
				}
				body, _ = encodeCalendarReply(cal)
			}
			w.Header().Set("ETag", resource.etag())
			io.WriteString(w, body)
		case "PUT":
			if resource == nil || r.Header.Get("If-Match") != resource.etag() {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			data, _ := io.ReadAll(r.Body)
			resource.body = string(data)
			resource.version++
			d.puts = append(d.puts, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		case "DELETE":
			if resource == nil || r.Header.Get("If-Match") != resource.etag() {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			delete(d.resources, r.URL.Path)
			d.puts = append(d.puts, "DELETE "+r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(d.server.Close)
	previous := davHTTPTransport
	davHTTPTransport = d.server.Client().Transport
	t.Cleanup(func() { davHTTPTransport = previous })
	return d
}

func (r *managedDAVResource) etag() string { return `"v` + strconv.Itoa(r.version) + `"` }

// written returns the paths written to since the last call, those deleted
// after DELETE, and forgets them.
func (d *managedDAV) written() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	puts := d.puts
	d.puts = nil
	return puts
}

func (d *managedDAV) body(path string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.resources[path].body
}

func managedDAVCalendar(events ...string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Fixture//EN\r\n" + strings.Join(events, "") + "END:VCALENDAR\r\n"
}

func managedDAVEvent(lines ...string) string {
	return "BEGIN:VEVENT\r\n" + strings.Join(lines, "\r\n") + "\r\nEND:VEVENT\r\n"
}

// managedDAVSeries is a weekly standup host@example.com invites Alex to,
// with its second date moved; organizer is who that date names.
func managedDAVSeries(uid, organizer string) string {
	return managedDAVCalendar(
		managedDAVEvent("UID:"+uid, "DTSTAMP:20261201T000000Z", "SEQUENCE:2", "DTSTART:20261207T080000Z", "DTEND:20261207T081500Z", "RRULE:FREQ=WEEKLY;COUNT=6",
			"SUMMARY:Standup", "ORGANIZER:mailto:host@example.com", "ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:alex@example.com",
			"ATTENDEE;PARTSTAT=ACCEPTED:mailto:dana@example.com"),
		managedDAVEvent("UID:"+uid, "DTSTAMP:20261201T000000Z", "SEQUENCE:2", "RECURRENCE-ID:20261214T080000Z", "DTSTART:20261214T090000Z", "DTEND:20261214T091500Z",
			"SUMMARY:Standup, later", "ORGANIZER:mailto:"+organizer, "ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:alex@example.com"))
}

// managedCalendar is Alex's CalDAV calendar in a managed Gofer: a meeting
// Alex organizes with Blake as guest, a series Alex is invited to, and one
// whose dates name different organizers. The central database holds, as an
// instance upgraded from personal mode may, a read-only calendar and events
// under the same IDs.
type managedCalendar struct {
	f     *managedMCPFixture
	dav   *managedDAV
	alex  *mcp.ClientSession
	sam   *mcp.ClientSession
	decoy string
}

const managedCalendarSource = "alex-calendar"

func newManagedCalendar(t *testing.T) *managedCalendar {
	t.Helper()
	ctx := t.Context()
	c := &managedCalendar{f: newManagedMCPFixture(t), dav: newManagedDAV(t)}
	c.alex, c.sam = c.f.session(t, managedMCPAlex), c.f.session(t, managedMCPSam)
	for _, session := range []*mcp.ClientSession{c.alex, c.sam} {
		if _, result := mcpCall[mcpListAccountsOut](t, session, "list_accounts", nil); result.IsError {
			t.Fatal(mcpResultText(result))
		}
	}
	account, err := c.f.accounts.CreateAccount(ctx, managedMCPAlex, &models.CreateAccountRequest{Provider: "imap", EmailAddress: "alex@example.com", DisplayName: "Alex",
		IMAPHost: "imap.example.invalid", SMTPHost: "smtp.example.invalid", Username: "alex@example.com", Password: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*managedDAVResource{
		"/cal/meeting.ics": {version: 1, body: managedDAVCalendar(managedDAVEvent("UID:meeting-uid", "DTSTAMP:20261201T000000Z", "SEQUENCE:0",
			"DTSTART:20261210T090000Z", "DTEND:20261210T100000Z", "SUMMARY:Planning", "ORGANIZER;CN=Alex:mailto:alex@example.com",
			"ATTENDEE;CN=Alex;PARTSTAT=ACCEPTED:mailto:alex@example.com", "ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:blake@example.com"))},
		"/cal/standup.ics": {version: 1, invitation: true, body: managedDAVSeries("standup-uid", "host@example.com")},
		"/cal/mixed.ics":   {version: 1, invitation: true, body: managedDAVSeries("mixed-uid", "other-host@example.com")},
	}
	var events []storage.CalendarEvent
	for path, file := range files {
		c.dav.resources[path] = file
		cal, err := calendarUpdateDecodeICS([]byte(file.body))
		if err != nil {
			t.Fatal(err)
		}
		remote, err := calDAVResponseEvent(cal.Events()[0].Component, c.dav.server.URL+path, file.etag())
		if err != nil {
			t.Fatal(err)
		}
		event := calendarStorageEvent(managedMCPAlex, managedCalendarSource, remote)
		event.ID = "alex-" + strings.TrimSuffix(strings.TrimPrefix(path, "/cal/"), ".ics")
		events = append(events, event)
	}
	from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	if err := c.f.accounts.WithUser(ctx, managedMCPAlex, func(local *config.AccountStore, db *storage.DB) error {
		if err := local.SaveCalDAVConfig(ctx, managedMCPAlex, account.ID, c.dav.server.URL+"/", "alex-dav", "dav-secret", false); err != nil {
			return err
		}
		if err := db.ReplaceCalendarSources(ctx, managedMCPAlex, account.ID, "caldav", []storage.CalendarSource{{ID: managedCalendarSource, RemoteID: c.dav.server.URL + "/cal/", Name: "Work", AccessRole: "owner", IsSelected: true}}); err != nil {
			return err
		}
		return db.ReplaceCalendarEvents(ctx, managedMCPAlex, managedCalendarSource, events, from, to)
	}); err != nil {
		t.Fatal(err)
	}
	// The central decoy: the same account, calendar and event IDs, read-only
	// and named so a tool that reads them shows it.
	if _, err := c.f.system.Write().Exec(`INSERT INTO accounts (id, user_id, email_address, display_name) VALUES (?, ?, 'alex@example.com', 'CENTRAL-DECOY')`, account.ID, managedMCPAlex); err != nil {
		t.Fatal(err)
	}
	if err := c.f.system.ReplaceCalendarSources(ctx, managedMCPAlex, account.ID, "caldav", []storage.CalendarSource{{ID: managedCalendarSource, RemoteID: c.dav.server.URL + "/decoy/", Name: "CENTRAL-DECOY", AccessRole: "reader", IsSelected: true}}); err != nil {
		t.Fatal(err)
	}
	for i := range events {
		events[i].Summary = "CENTRAL-DECOY"
	}
	if err := c.f.system.ReplaceCalendarEvents(ctx, managedMCPAlex, managedCalendarSource, events, from, to); err != nil {
		t.Fatal(err)
	}
	c.decoy = c.centralRows(t)
	return c
}

// centralRows dumps every calendar row the central database holds.
func (c *managedCalendar) centralRows(t *testing.T) string {
	t.Helper()
	var dump strings.Builder
	for _, table := range []string{"accounts", "calendar_sources", "calendar_events"} {
		rows, err := c.f.system.Read().Query(`SELECT * FROM ` + table + ` ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		columns, _ := rows.Columns()
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&dump, "%s %q\n", table, values)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(dump.String(), "CENTRAL-DECOY") {
		t.Fatal("the central decoy is missing")
	}
	return dump.String()
}

// checkDecoy fails the test if the central rows changed.
func (c *managedCalendar) checkDecoy(t *testing.T) {
	t.Helper()
	if now := c.centralRows(t); now != c.decoy {
		t.Fatalf("the central database changed:\nbefore %s\nafter %s", c.decoy, now)
	}
}

// storedSummary is the summary Alex's own store holds for event.
func (c *managedCalendar) storedSummary(t *testing.T, event string) string {
	t.Helper()
	var summary string
	c.f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		stored, err := db.GetCalendarEvent(t.Context(), managedMCPAlex, event)
		summary = stored.Summary
		return err
	})
	return summary
}

// managedCalendarCall runs tool for session, and returns whether it failed
// and its text.
func managedCalendarCall(t *testing.T, session *mcp.ClientSession, tool string, args map[string]any) (bool, string) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return true, err.Error()
	}
	return result.IsError, mcpResultText(result)
}

// Sam asking for Alex's event gets the answer an event that does not exist
// gets.
func (c *managedCalendar) checkSamFindsNothing(t *testing.T, tool string, args map[string]any) {
	t.Helper()
	failed, text := managedCalendarCall(t, c.sam, tool, args)
	args["event_id"] = "no-such-event"
	_, missing := managedCalendarCall(t, c.sam, tool, args)
	if !failed || text != missing || !strings.Contains(text, "no such event") {
		t.Fatalf("Sam: %q, for an event that does not exist: %q", text, missing)
	}
	if puts := c.dav.written(); len(puts) != 0 {
		t.Fatalf("Sam's call wrote %v", puts)
	}
}

func TestManagedMCPReadsTheOwnersCalendar(t *testing.T) {
	c := newManagedCalendar(t)
	window := map[string]any{"from": "2026-12-01", "to": "2026-12-31"}
	listed, result := mcpCall[mcpEventsOut](t, c.alex, "list_events", window)
	if result.IsError {
		t.Fatal(mcpResultText(result))
	}
	summaries := map[string]string{}
	for _, event := range listed.Events {
		summaries[event.ID] = event.Summary
	}
	if summaries["alex-meeting"] != "Planning" || summaries["alex-standup"] != "Standup" {
		t.Fatalf("Alex's events: %v", summaries)
	}
	read, result := mcpCall[mcpEvent](t, c.alex, "read_event", map[string]any{"event_id": "alex-meeting"})
	if result.IsError || read.Summary != "Planning" || read.Organizer == nil || read.Organizer.Email != "alex@example.com" || len(read.Attendees) != 2 {
		t.Fatalf("Alex's meeting: %+v %s", read, mcpResultText(result))
	}
	listed, result = mcpCall[mcpEventsOut](t, c.sam, "list_events", window)
	if result.IsError || len(listed.Events) != 0 {
		t.Fatalf("Sam lists %+v %s", listed.Events, mcpResultText(result))
	}
	c.checkSamFindsNothing(t, "read_event", map[string]any{"event_id": "alex-meeting"})
	c.checkDecoy(t)
}

func TestManagedMCPUpdateEventChangesTheOwnersEvent(t *testing.T) {
	c := newManagedCalendar(t)
	c.checkSamFindsNothing(t, "update_event", map[string]any{"event_id": "alex-meeting", "summary": "Planning moved", "recipients": []string{"blake@example.com"}})
	refused := []struct {
		args map[string]any
		why  string
	}{
		{map[string]any{"event_id": "alex-meeting", "summary": "Planning moved", "recipients": []string{"carol@example.com"}}, "recipients must be exactly the addresses this change emails: blake@example.com"},
		{map[string]any{"event_id": "alex-meeting", "summary": "Planning moved"}, "recipients must be exactly the addresses this change emails: blake@example.com"},
		// guests is a list: one address as a string is not read as one.
		{map[string]any{"event_id": "alex-meeting", "guests": "blake@example.com", "recipients": []string{"blake@example.com"}}, "guests"},
	}
	for _, refusal := range refused {
		if failed, text := managedCalendarCall(t, c.alex, "update_event", refusal.args); !failed || !strings.Contains(text, refusal.why) {
			t.Fatalf("%v: %s", refusal.args, text)
		}
		if puts := c.dav.written(); len(puts) != 0 {
			t.Fatalf("%v wrote %v", refusal.args, puts)
		}
	}
	// guests left out keeps the guests; given as a list, it sets them.
	for _, args := range []map[string]any{
		{"event_id": "alex-meeting", "summary": "Planning moved", "recipients": []string{"blake@example.com"}},
		{"event_id": "alex-meeting", "summary": "Planning again", "guests": []string{"blake@example.com"}, "recipients": []string{"blake@example.com"}},
	} {
		if failed, text := managedCalendarCall(t, c.alex, "update_event", args); failed {
			t.Fatalf("Alex's update_event %v: %s", args, text)
		}
		body := c.dav.body("/cal/meeting.ics")
		if puts := c.dav.written(); len(puts) != 1 || puts[0] != "/cal/meeting.ics" || !strings.Contains(body, "SUMMARY:"+args["summary"].(string)) || !strings.Contains(body, "mailto:blake@example.com") {
			t.Fatalf("written %v: %s", puts, body)
		}
		if summary := c.storedSummary(t, "alex-meeting"); summary != args["summary"] {
			t.Fatalf("Alex's store holds %q", summary)
		}
	}
	c.checkDecoy(t)
}

func TestManagedMCPRespondToEventAnswersTheOwnersSeries(t *testing.T) {
	c := newManagedCalendar(t)
	answer := func(event string, recipients ...string) map[string]any {
		return map[string]any{"event_id": event, "series": true, "response": "accepted", "recipients": recipients}
	}
	c.checkSamFindsNothing(t, "respond_to_event", answer("alex-standup", "host@example.com"))
	refused := []struct {
		args map[string]any
		why  string
	}{
		{answer("alex-standup", "dana@example.com"), "recipients must be exactly the addresses this change emails: host@example.com"},
		{answer("alex-standup"), "recipients must be exactly the addresses this change emails: host@example.com"},
		// The dates of a series must name one organizer (m5): a server that
		// schedules would tell each date's, and the card names one.
		{answer("alex-mixed", "host@example.com"), errCalendarNotInvitation.Error()},
		{answer("alex-mixed", "host@example.com", "other-host@example.com"), errCalendarNotInvitation.Error()},
	}
	for _, refusal := range refused {
		if failed, text := managedCalendarCall(t, c.alex, "respond_to_event", refusal.args); !failed || !strings.Contains(text, refusal.why) {
			t.Fatalf("%v: %s", refusal.args, text)
		}
		if puts := c.dav.written(); len(puts) != 0 {
			t.Fatalf("%v wrote %v", refusal.args, puts)
		}
	}
	if failed, text := managedCalendarCall(t, c.alex, "respond_to_event", answer("alex-standup", "host@example.com")); failed {
		t.Fatalf("Alex's respond_to_event: %s", text)
	}
	body := c.dav.body("/cal/standup.ics")
	if puts := c.dav.written(); len(puts) != 1 || puts[0] != "/cal/standup.ics" || managedDAVAlexAnswers(t, body) != "ACCEPTED ACCEPTED" {
		t.Fatalf("written %v: %s", puts, body)
	}
	c.checkDecoy(t)
}

// managedDAVAlexAnswers is Alex's answer on each date of body.
func managedDAVAlexAnswers(t *testing.T, body string) string {
	t.Helper()
	cal, err := calendarUpdateDecodeICS([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	var answers []string
	for _, event := range cal.Events() {
		for _, attendee := range event.Props["ATTENDEE"] {
			if strings.EqualFold(attendee.Value, "mailto:alex@example.com") {
				answers = append(answers, attendee.Params.Get("PARTSTAT"))
			}
		}
	}
	return strings.Join(answers, " ")
}
