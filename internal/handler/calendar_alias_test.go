package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// aliasMeeting is a meeting on a CalDAV server, organized from the account's
// identity team@example.com, as another calendar app writes it.
type aliasMeeting struct {
	h           *Handler
	source      storage.CalendarSource
	credentials calendarCredentials
	body, etag  string
	// addresses are what the server lists as the user's own. With any it
	// sends the invitations itself.
	addresses []string
	writes    int
	deleted   bool
}

func newAliasMeeting(t *testing.T, addresses ...string) *aliasMeeting {
	t.Helper()
	m := &aliasMeeting{h: calendarCreateFixture(t), etag: `"v0"`, addresses: addresses}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "OPTIONS":
			if len(m.addresses) > 0 {
				w.Header().Set("DAV", "calendar-access, calendar-auto-schedule")
			}
		case "PROPFIND":
			props := `<d:current-user-principal><d:href>/principal/</d:href></d:current-user-principal>`
			if r.URL.Path == "/principal/" {
				props = `<c:calendar-user-address-set>`
				for _, address := range m.addresses {
					props += `<d:href>mailto:` + address + `</d:href>`
				}
				props += `</c:calendar-user-address-set>`
			}
			w.WriteHeader(207)
			fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:response><d:href>%s</d:href><d:propstat><d:prop>%s</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, r.URL.Path, props)
		case "GET":
			if m.deleted || m.body == "" {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("ETag", m.etag)
			io.WriteString(w, m.body)
		case "PUT", "DELETE":
			if r.Header.Get("If-Match") != m.etag && (m.body != "" || r.Header.Get("If-None-Match") != "*") {
				t.Error("unsafe meeting write")
			}
			m.writes++
			m.deleted = r.Method == "DELETE"
			if !m.deleted {
				body, _ := io.ReadAll(r.Body)
				m.body, m.etag = string(body), fmt.Sprintf(`"v%d"`, m.writes)
				w.Header().Set("ETag", m.etag)
			}
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
	t.Cleanup(server.Close)
	prior := davHTTPTransport
	davHTTPTransport = server.Client().Transport
	t.Cleanup(func() { davHTTPTransport = prior })
	m.source = storage.CalendarSource{ID: "one-source", UserID: "one", AccountID: "one-account", Provider: "caldav", RemoteID: server.URL + "/cal/", AccessRole: "owner", IsSelected: true}
	m.credentials = calendarCredentials{username: "user", password: "pass", baseURL: m.source.RemoteID}
	m.exec(t, `UPDATE accounts SET provider='imap',smtp_host='smtp.example.com',smtp_port=587 WHERE id='one-account'`)
	m.exec(t, `UPDATE calendar_sources SET provider='caldav',access_role='owner',remote_id=? WHERE id='one-source'`, m.source.RemoteID)
	m.exec(t, `INSERT INTO account_identities(id,account_id,name,email,reply_to) VALUES('team','one-account','Sales team','team@example.com','desk@example.com')`)
	var err error
	if m.h.accountStore, err = config.NewAccountStore(m.h.db, []byte("0123456789abcdef0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	if err := m.h.accountStore.SaveCalDAVConfig(t.Context(), "one", "one-account", m.source.RemoteID, "user", "pass", false); err != nil {
		t.Fatal(err)
	}
	draft := m.draft(t, "guest@example.com")
	draft.OrganizerEmail, draft.OrganizerName, draft.ScheduleAgent = "team@example.com", "Sales team", "CLIENT"
	if len(addresses) > 0 {
		draft.ScheduleAgent = "SERVER"
	}
	if m.body, err = calendarCreateICS(draft); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *aliasMeeting) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := m.h.db.Write().Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func (m *aliasMeeting) draft(t *testing.T, guests ...string) calendar.EventDraft {
	t.Helper()
	draft := calendarProviderDraft(t, false)
	draft.GuestsSet = true
	for _, guest := range guests {
		draft.Guests = append(draft.Guests, calendar.GuestDraft{Email: guest})
	}
	return draft
}

// event is the meeting as a sync stores it and the calendar then shows it.
func (m *aliasMeeting) event(t *testing.T) storage.CalendarEvent {
	t.Helper()
	cal, err := calendarUpdateDecodeICS([]byte(m.body))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := normalizeCalDAVEvent(cal.Events()[0], m.source.RemoteID+"event.ics", m.etag, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	event := calendarStorageEvent("one", "one-source", remote)
	event.ID = "alias-meeting"
	if err := m.h.db.ReplaceCalendarEvents(t.Context(), "one", "one-source", []storage.CalendarEvent{event}, event.StartAt.Add(-time.Hour), event.EndAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	stored, err := m.h.db.GetCalendarEvent(t.Context(), "one", "alias-meeting")
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func (m *aliasMeeting) sends(t *testing.T) []storage.OutgoingSend {
	t.Helper()
	rows, err := m.h.db.Read().Query(`SELECT id FROM outgoing_sends ORDER BY rowid`)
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
	var sends []storage.OutgoingSend
	for _, id := range ids {
		send, err := m.h.db.GetOutgoingSend(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		sends = append(sends, send)
	}
	return sends
}

func (m *aliasMeeting) beforeSend(t *testing.T, send storage.OutgoingSend) error {
	t.Helper()
	var snapshot outgoingMessageSnapshot
	if err := json.Unmarshal(send.MessageJSON, &snapshot); err != nil {
		t.Fatal(err)
	}
	unlock, err := m.h.beforeCalendarNotificationSend(davTestContext(t), send, snapshot.outgoingMessage())
	unlock()
	return err
}

// create sends the New event form with guests and the From address.
func (m *aliasMeeting) create(t *testing.T, guests, from string) *httptest.ResponseRecorder {
	t.Helper()
	m.body = ""
	values := calendarCreateForm()
	values.Set("guests", guests)
	if from != "" {
		values.Set("from", from)
	}
	r, w := calendarCreateHTTPRequest(values, "one"), httptest.NewRecorder()
	m.h.handleCreateCalendarEvent(w, r.WithContext(netguard.WithProxy(r.Context(), nil)))
	return w
}

// edit sends the event's form with guests and the From address.
func (m *aliasMeeting) edit(t *testing.T, guests, from string) *httptest.ResponseRecorder {
	t.Helper()
	event := m.event(t)
	values := calendarCreateForm()
	values.Set("guests", guests)
	values.Set("version", event.ETag)
	if from != "" {
		values.Set("from", from)
	}
	r, w := calendarCreateHTTPRequest(values, "one"), httptest.NewRecorder()
	r.SetPathValue("id", event.ID)
	m.h.handleUpdateCalendarEvent(w, r.WithContext(netguard.WithProxy(r.Context(), nil)))
	return w
}

func TestCalendarInvitesGuestsFromTheChosenAddress(t *testing.T) {
	for name, test := range map[string]struct {
		addresses         []string
		guests, from      string
		organizer, reason string
		emails            int
	}{
		"alias":                {nil, "guest@example.com", " Team@example.com ", "team@example.com", "", 1},
		"account":              {nil, "guest@example.com", "One@example.com", "one@example.com", "", 1},
		"default":              {nil, "guest@example.com", "", "one@example.com", "", 1},
		"no guests":            {nil, "", "team@example.com", "", "", 0},
		"another account's":    {nil, "guest@example.com", "two@example.com", "", "This account doesn't have that address", 0},
		"invites the account":  {nil, "one@example.com", "team@example.com", "", "another address of this account", 0},
		"invites the alias":    {nil, "team@example.com", "team@example.com", "", "You are already the organizer", 0},
		"server knows it":      {[]string{"one@example.com", "team@example.com"}, "guest@example.com", "team@example.com", "team@example.com", "", 0},
		"server doesn't":       {[]string{"one@example.com"}, "guest@example.com", "team@example.com", "", "doesn't know the organizer's address", 0},
		"server, own address":  {[]string{"one@example.com"}, "guest@example.com", "one@example.com", "one@example.com", "", 0},
		"identity from two":    {nil, "guest@example.com", "sales@example.com", "", "This account doesn't have that address", 0},
		"not an address":       {nil, "guest@example.com", "team", "", "This account doesn't have that address", 0},
		"injected header line": {nil, "guest@example.com", "team@example.com\r\nX: y", "", "This account doesn't have that address", 0},
	} {
		t.Run(name, func(t *testing.T) {
			m := newAliasMeeting(t, test.addresses...)
			m.exec(t, `INSERT INTO account_identities(id,account_id,name,email) VALUES('sales','two-account','Sales','sales@example.com')`)
			w := m.create(t, test.guests, test.from)
			if test.reason != "" {
				if w.Code < 400 || !strings.Contains(w.Body.String(), test.reason) || !strings.Contains(w.Body.String(), `"uncertain":false`) || strings.Contains(w.Body.String(), "cannot be edited") || m.writes != 0 || len(m.sends(t)) != 0 {
					t.Fatalf("%d %s, %d writes", w.Code, w.Body.String(), m.writes)
				}
				return
			}
			if w.Code != 201 || m.writes != 1 {
				t.Fatalf("%d %s, %d writes", w.Code, w.Body.String(), m.writes)
			}
			if test.organizer == "" {
				if strings.Contains(m.body, "ORGANIZER") {
					t.Fatalf("an event without guests has an organizer: %s", m.body)
				}
			} else if !strings.Contains(m.body, "mailto:"+test.organizer) {
				t.Fatalf("not organized from %s: %s", test.organizer, m.body)
			}
			sends := m.sends(t)
			if len(sends) != test.emails {
				t.Fatalf("%d emails, want %d", len(sends), test.emails)
			}
			for _, send := range sends {
				if send.EnvelopeFrom != test.organizer {
					t.Fatalf("sent from %s", send.EnvelopeFrom)
				}
				if err := m.beforeSend(t, send); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestCalendarFirstGuestsChooseTheAddressAndLaterOnesKeepIt(t *testing.T) {
	m := newAliasMeeting(t)
	if w := m.create(t, "", ""); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := m.edit(t, "guest@example.com", "team@example.com"); w.Code != 200 || !strings.Contains(m.body, "mailto:team@example.com") {
		t.Fatalf("first guests: %d %s %s", w.Code, w.Body.String(), m.body)
	}
	writes := m.writes
	if w := m.edit(t, "guest@example.com, new@example.com", "one@example.com"); w.Code != 400 || !strings.Contains(w.Body.String(), "organizer of an event") || m.writes != writes {
		t.Fatalf("the organizer changed: %d %s", w.Code, w.Body.String())
	}
	for guest, from := range map[string]string{"new@example.com": "", "other@example.com": "team@example.com"} {
		if w := m.edit(t, "guest@example.com, "+guest, from); w.Code != 200 {
			t.Fatalf("later guests: %d %s", w.Code, w.Body.String())
		}
	}
	if !strings.Contains(m.body, "mailto:team@example.com") || strings.Contains(m.body, "one@example.com") {
		t.Fatalf("later guests moved the event: %s", m.body)
	}
}

func TestCalendarFromIsOnlyForMailServerCalendars(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		draft := calendar.EventDraft{From: "team@example.com", Guests: []calendar.GuestDraft{{Email: "guest@example.com"}}}
		if err := calendarSettleFrom(&draft, storage.CalendarSource{Provider: provider}, ""); err == nil {
			t.Fatalf("%s would invite from another address than the one chosen", provider)
		}
	}
}

// A request that was sent before the update has to be recognised after it.
func TestCalendarDraftHashIsTheSameWithoutFrom(t *testing.T) {
	draft := calendarProviderDraft(t, false)
	raw, err := json.Marshal(draft)
	if err != nil || strings.Contains(string(raw), "From") {
		t.Fatalf("%s %v", raw, err)
	}
	other := draft
	other.From = "team@example.com"
	if calendarDraftHash(draft) == calendarDraftHash(other) {
		t.Fatal("a retry from another address counts as the same request")
	}
}

func TestCalendarFormOffersTheAccountsAddresses(t *testing.T) {
	m := newAliasMeeting(t)
	show := func(handle http.HandlerFunc, id string) string {
		r := httptest.NewRequest("GET", "/calendar/events/form", nil)
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		handle(w, r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: "one"})))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	form := show(m.h.handleNewCalendarEvent, "")
	for _, want := range []string{`data-calendar-source-from="one-account"`, `data-calendar-from-row="one-account" data-calendar-from-fixed="false" hidden`, `data-templ-value="one@example.com" data-selected`, `Sales team · team@example.com`} {
		if !strings.Contains(form, want) {
			t.Errorf("new event form lacks %s", want)
		}
	}
	form = show(m.h.handleEditCalendarEvent, m.event(t).ID)
	if !strings.Contains(form, `data-calendar-from-row="one-account" data-calendar-from-fixed="true"`) || strings.Contains(form, `data-calendar-from-fixed="true" hidden`) || !strings.Contains(form, `data-templ-value="team@example.com" data-selected`) {
		t.Error("the event's organizer isn't shown")
	}
	for _, change := range []string{`DELETE FROM account_identities`, `UPDATE calendar_sources SET provider='gmail'`} {
		m.exec(t, change)
		if form := show(m.h.handleNewCalendarEvent, ""); strings.Contains(form, "data-calendar-from-row") {
			t.Errorf("a choice of one after %s", change)
		}
		m.exec(t, `INSERT OR IGNORE INTO account_identities(id,account_id,name,email) VALUES('team','one-account','Sales team','team@example.com')`)
	}
}

func TestCalendarAliasMeetingIsChangedAndCancelledFromTheAlias(t *testing.T) {
	m := newAliasMeeting(t)
	event := m.event(t)
	if !event.OrganizerIsIdentity || !calendarCachedOrganizer(event) || calendarCachedCalDAVResponse(event) != "organizer" || !calendarDeliveryAvailable(event) {
		t.Fatalf("not recognised as the user's own meeting: %+v", event)
	}
	draft := m.draft(t, "guest@example.com", "new@example.com")
	draft.Summary = "Updated meeting"
	if _, err := m.h.updateCalDAVMeeting(davTestContext(t), m.source, m.credentials, event, draft); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.body, "mailto:team@example.com") || strings.Contains(m.body, "one@example.com") {
		t.Fatalf("the change moved the meeting to the account's address: %s", m.body)
	}
	if err := m.h.deleteCalDAVMeeting(davTestContext(t), m.source, m.credentials, m.event(t)); err != nil {
		t.Fatal(err)
	}
	sends := m.sends(t)
	if len(sends) != 2 {
		t.Fatalf("%d emails, want the update and the cancellation", len(sends))
	}
	for _, send := range sends {
		raw := string(send.MIMEData)
		if send.EnvelopeFrom != "team@example.com" || !strings.Contains(raw, `"Sales team" <team@example.com>`) || !strings.Contains(raw, "Reply-To: <desk@example.com>") || strings.Contains(raw, "one@example.com") {
			t.Fatalf("sent from %s: %s", send.EnvelopeFrom, raw)
		}
	}
	if err := m.beforeSend(t, sends[1]); err != nil {
		t.Fatalf("cancellation not sent: %v", err)
	}
}

func TestCalendarAliasMeetingFollowsTheServersOwnAddresses(t *testing.T) {
	listed := newAliasMeeting(t, "one@example.com", "team@example.com")
	if _, err := listed.h.updateCalDAVMeeting(davTestContext(t), listed.source, listed.credentials, listed.event(t), listed.draft(t, "guest@example.com", "new@example.com")); err != nil || listed.writes != 1 || !strings.Contains(listed.body, "SCHEDULE-AGENT=SERVER") {
		t.Fatalf("the server knows the alias: %v %s", err, listed.body)
	}
	if len(listed.sends(t)) != 0 {
		t.Fatal("Gofer emailed the guests as well as the server")
	}
	unlisted := newAliasMeeting(t, "one@example.com")
	_, err := unlisted.h.updateCalDAVMeeting(davTestContext(t), unlisted.source, unlisted.credentials, unlisted.event(t), unlisted.draft(t, "guest@example.com", "new@example.com"))
	if !errors.Is(err, errCalendarUpdateUnsupported) || !strings.Contains(err.Error(), "doesn't know the organizer's address") || unlisted.writes != 0 {
		t.Fatalf("the server doesn't know the alias: %v, %d writes", err, unlisted.writes)
	}
}

func TestCalendarAliasMeetingRefusesTheAccountsOwnAddressesAsGuests(t *testing.T) {
	m := newAliasMeeting(t)
	for _, guest := range []string{"team@example.com", "One@example.com"} {
		_, err := m.h.updateCalDAVMeeting(davTestContext(t), m.source, m.credentials, m.event(t), m.draft(t, "guest@example.com", guest))
		if err == nil || m.writes != 0 || len(m.sends(t)) != 0 {
			t.Fatalf("invited %s: %v, %d writes", guest, err, m.writes)
		}
	}
}

// A shared address such as a team's can invite the user too.
func TestCalendarAliasInvitationToTheUserStaysAnInvitation(t *testing.T) {
	m := newAliasMeeting(t)
	m.body = strings.ReplaceAll(m.body, "mailto:guest@example.com", "mailto:one@example.com")
	event := m.event(t)
	if event.OrganizerIsIdentity || calendarCachedOrganizer(event) || calendarCachedCalDAVResponse(event) == "organizer" {
		t.Fatalf("an invitation became the user's own meeting: %+v", event)
	}
	_, err := m.h.updateCalDAVMeeting(davTestContext(t), m.source, m.credentials, event, m.draft(t, "one@example.com"))
	if !errors.Is(err, errCalendarUpdateUnsupported) || m.writes != 0 {
		t.Fatalf("invitation changed: %v, %d writes", err, m.writes)
	}
}

func TestCalendarAliasNotificationNeedsTheSameIdentityWhenItLeaves(t *testing.T) {
	for name, change := range map[string]struct {
		query, reason string
	}{
		"unchanged":  {`UPDATE account_identities SET name='Sales desk'`, ""},
		"removed":    {`DELETE FROM account_identities`, "sending identity changed"},
		"readdress":  {`UPDATE account_identities SET email='desk@example.com'`, "sending identity changed"},
		"own server": {`UPDATE account_identities SET smtp_host='smtp.example.org',smtp_port=587,smtp_tls_mode='starttls'`, "sending identity changed"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newAliasMeeting(t)
			if _, err := m.h.updateCalDAVMeeting(davTestContext(t), m.source, m.credentials, m.event(t), m.draft(t, "guest@example.com", "new@example.com")); err != nil {
				t.Fatal(err)
			}
			m.exec(t, change.query)
			err := m.beforeSend(t, m.sends(t)[0])
			if (err == nil) != (change.reason == "") || err != nil && !strings.Contains(err.Error(), change.reason) {
				t.Fatalf("before sending: %v, want %q", err, change.reason)
			}
		})
	}
}

func TestCalendarAliasReplyIsAppliedToTheMeeting(t *testing.T) {
	h, f := calendarIncomingFixture(t)
	f.organizeFrom(t, h, "team@example.com")
	id := storeIncomingTestMail(t, h, incomingReplyMail(t, h, f, "ACCEPTED", time.Now().Add(-time.Hour), true))
	h.runCalendarIncomingTick(t.Context())
	if f.writes != 1 || incomingOutcome(t, h, id) != "complete" || !strings.Contains(f.body, "PARTSTAT=ACCEPTED") {
		t.Fatalf("reply to the alias not applied: %d writes", f.writes)
	}
	send := queueDeliveryTestNotification(t, h, f, "v1")
	if w := calendarDeliveryRequest(h, "GET", "/api/calendar/events/incoming-meeting/delivery", "one"); w.Code != 200 || !strings.Contains(w.Body.String(), "Invitation/update queued") {
		t.Fatalf("delivery of %s not shown: %d %s", send, w.Code, w.Body.String())
	}
}

func TestUserCalendarAliasReplyIsAppliedToTheMeeting(t *testing.T) {
	f := ownedIncomingCalendarFixture(t)
	f.organizeFrom(t, "team@example.com")
	c := f.seed(t, "ACCEPTED", time.Now().Add(-time.Hour), true)
	if err := f.h.processUserCalendarIncoming(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if f.writes != 1 || f.outcome(t, c.ID) != "complete" || !strings.Contains(f.event(t, "alice").AttendeesJSON, `"status":"ACCEPTED"`) {
		t.Fatalf("reply to the alias not applied: %d writes, %s", f.writes, f.outcome(t, c.ID))
	}
}

func TestUserCalendarAliasNotificationIsSentAsTheAlias(t *testing.T) {
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprintf("own server %t", own), func(t *testing.T) {
			account, team := newRecordingSMTPServer(t), newRecordingSMTPServer(t)
			identity := models.Identity{Name: "Sales team", Email: "team@example.com"}
			used, unused := account, team
			if own {
				identity.SMTPHost, identity.SMTPPort, identity.SMTPTLSMode, identity.SMTPUsername = "127.0.0.1", team.port, "plaintext", "team-login"
				used, unused = team, account
			}
			f, id, _ := ownedNotificationDeliveryFixture(t, "127.0.0.1", account.port, "request", "matching", nil, identity)
			if more, err := ownedReplyDeliveryScope(t, f).send(t.Context()); !more || err != nil {
				t.Fatal("not sent", more, err)
			}
			sent := used.messages()
			if len(sent) != 1 || sent[0].from != "<team@example.com>" || !strings.Contains(sent[0].data, `From: "Sales team" <team@example.com>`) || strings.Contains(sent[0].data, "alice@example.com") {
				t.Fatalf("sent %+v", sent)
			}
			if own && sent[0].login != "team-login:team-secret" {
				t.Fatalf("signed in as %s", sent[0].login)
			}
			if len(unused.messages()) != 0 {
				t.Fatal("sent through the other server too")
			}
			if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
				send, err := db.GetOutgoingSend(t.Context(), id)
				if err == nil && send.Status != storage.OutgoingSendSent {
					t.Fatalf("recorded as %s: %s", send.Status, send.LastError)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Bob's identity with the same address is no reason to send as Alice's.
func TestUserCalendarAliasNotificationNeedsTheOwnersIdentity(t *testing.T) {
	account := newRecordingSMTPServer(t)
	f, id, _ := ownedNotificationDeliveryFixture(t, "127.0.0.1", account.port, "request", "matching", nil, models.Identity{Email: "team@example.com"})
	if err := f.h.userAccounts.WithUser(t.Context(), "bob", func(_ *config.AccountStore, db *storage.DB) error {
		_, err := db.SaveAccountIdentityGuarded(t.Context(), "bob", models.Identity{AccountID: f.accounts["bob"].ID, Email: "team@example.com"}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
		_, err := db.Write().Exec(`DELETE FROM account_identities`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ownedReplyDeliveryScope(t, f).send(t.Context()); err == nil || len(account.messages()) != 0 {
		t.Fatalf("sent %s without the identity: %v", id, err)
	}
}

// aliasReplyFixture is calendarReplyHandlerFixture with the invitation sent
// to an identity of the account, me@example.com.
func aliasReplyFixture(t *testing.T) (*Handler, *replyDAVFixture) {
	t.Helper()
	h, f := calendarReplyHandlerFixture(t)
	for _, statement := range []string{
		`UPDATE accounts SET email_address='one@example.com' WHERE id='one-account'`,
		`INSERT INTO account_identities(id,account_id,name,email,reply_to) VALUES('me','one-account','Sales team','me@example.com','desk@example.com')`,
	} {
		if _, err := h.db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	return h, f
}

func TestCalendarInvitationToAnAliasIsAnsweredFromTheAlias(t *testing.T) {
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprintf("own server %t", own), func(t *testing.T) {
			h, _ := aliasReplyFixture(t)
			if own {
				if _, err := h.db.Write().Exec(`UPDATE account_identities SET smtp_host='smtp.example.org',smtp_port=587,smtp_tls_mode='starttls'`); err != nil {
					t.Fatal(err)
				}
			}
			event, err := h.db.GetCalendarEvent(t.Context(), "one", "edit-event")
			if err != nil || event.InvitedIdentity != "me@example.com" || calendarCachedCalDAVResponse(event) != "needsAction" {
				t.Fatalf("shown as invited %q, answer %q, %v", event.InvitedIdentity, calendarCachedCalDAVResponse(event), err)
			}
			send, err := h.db.GetOutgoingSend(t.Context(), queueReplyThroughHandler(t, h))
			if err != nil {
				t.Fatal(err)
			}
			var snapshot outgoingMessageSnapshot
			if err := json.Unmarshal(send.MessageJSON, &snapshot); err != nil {
				t.Fatal(err)
			}
			mime := string(send.MIMEData)
			if send.EnvelopeFrom != "me@example.com" || !strings.Contains(mime, `From: "Sales team" <me@example.com>`) || !strings.Contains(mime, "desk@example.com") || strings.Contains(mime, "one@example.com") {
				t.Fatalf("answered from %s: %s", send.EnvelopeFrom, mime)
			}
			if snapshot.IdentitySMTP != own || (own && snapshot.IdentityID != "me") {
				t.Fatalf("sent through the wrong server: %+v", snapshot)
			}
		})
	}
}

func TestCalendarAliasAnswerNeedsTheSameIdentityWhenItLeaves(t *testing.T) {
	for name, test := range map[string]struct {
		query, reason string
	}{
		"unchanged":  {`UPDATE account_identities SET name='Sales desk'`, ""},
		"removed":    {`DELETE FROM account_identities`, "sending identity changed"},
		"readdress":  {`UPDATE account_identities SET email='desk@example.com'`, "sending identity changed"},
		"own server": {`UPDATE account_identities SET smtp_host='smtp.example.org',smtp_port=587,smtp_tls_mode='starttls'`, "sending identity changed"},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := aliasReplyFixture(t)
			send, err := h.db.GetOutgoingSend(t.Context(), queueReplyThroughHandler(t, h))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.db.Write().Exec(test.query); err != nil {
				t.Fatal(err)
			}
			var snapshot outgoingMessageSnapshot
			if err := json.Unmarshal(send.MessageJSON, &snapshot); err != nil {
				t.Fatal(err)
			}
			unlock, err := h.beforeCalendarReplySend(t.Context(), send, snapshot.outgoingMessage())
			unlock()
			if (err == nil) != (test.reason == "") || err != nil && !strings.Contains(err.Error(), test.reason) {
				t.Fatalf("before sending: %v, want %q", err, test.reason)
			}
		})
	}
}

// The server of the fixture knows me@example.com as the user's address.
func TestCalendarAliasAnswerFollowsTheServersOwnAddresses(t *testing.T) {
	for name, test := range map[string]struct {
		mode      string
		own       []string
		body      func(string) string
		self      string
		scheduled bool
		reason    string
	}{
		"server knows the alias": {"server", []string{"one@example.com", "me@example.com"}, nil, "me@example.com", true, ""},
		"server doesn't":         {"foreign", []string{"me@example.com", "foreign@example.com"}, nil, "", false, "doesn't know the invited address"},
		"organizer wants emails": {"foreign", []string{"me@example.com", "foreign@example.com"}, func(body string) string {
			return strings.Replace(body, "ORGANIZER:", "ORGANIZER;SCHEDULE-AGENT=CLIENT:", 1)
		}, "foreign@example.com", false, ""},
		"no scheduling":     {"fallback", []string{"one@example.com", "me@example.com"}, nil, "me@example.com", false, ""},
		"both invited":      {"fallback", []string{"other@example.com", "me@example.com"}, nil, "other@example.com", false, ""},
		"nobody is invited": {"foreign", []string{"me@example.com"}, nil, "", false, errCalendarNotInvitation.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReplyDAVFixture(t, test.mode, "event", "timed")
			if test.body != nil {
				f.body = test.body(f.body)
			}
			target, err := readCalDAVResponseTarget(davTestContext(t), f.source, f.event, "event", "user", "pass", test.own)
			if test.reason != "" {
				if err == nil || !strings.Contains(err.Error(), test.reason) || f.writes != 0 {
					t.Fatalf("answer allowed: %v, want %q", err, test.reason)
				}
				return
			}
			if err != nil || target.SelfEmail != test.self || target.CalDAV.ServerScheduling != test.scheduled {
				t.Fatalf("answers as %q, by the server %t, %v", target.SelfEmail, target.CalDAV != nil && target.CalDAV.ServerScheduling, err)
			}
		})
	}
}

// aliasInvitationDAV serves Alice's invitation as one sent to address.
func aliasInvitationDAV(address string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "OPTIONS" {
			w.WriteHeader(204)
			return
		}
		w.Header().Set("Content-Type", "text/calendar")
		w.Header().Set("ETag", `"v1"`)
		fmt.Fprintf(w, "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Gofer//Fixture//EN\r\nBEGIN:VEVENT\r\nUID:private-uid\r\nDTSTART:20261003T100000Z\r\nDTEND:20261003T110000Z\r\nSUMMARY:Private invitation\r\nORGANIZER:mailto:organizer@example.com\r\nATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:%s\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n", address)
	})
}

func addOwnedIdentity(t *testing.T, f *userContactPushFixture, owner string, identity models.Identity) {
	t.Helper()
	identity.AccountID = f.accounts[owner].ID
	if identity.SMTPHost != "" {
		if err := f.system.AddPlaintextTransportException(t.Context(), "smtp", identity.SMTPHost, identity.SMTPPort, "fixture"); err != nil {
			t.Fatal(err)
		}
		if err := f.system.AddPrivateTargetException(t.Context(), "smtp", identity.SMTPHost, identity.SMTPPort, "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.h.userAccounts.WithUser(t.Context(), owner, func(local *config.AccountStore, db *storage.DB) error {
		saved, err := db.SaveAccountIdentityGuarded(t.Context(), owner, identity, nil)
		if err == nil && identity.SMTPHost != "" {
			err = local.SetIdentitySMTPPassword(t.Context(), owner, saved.AccountID, saved.ID, "team-secret", nil)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUserCalendarInvitationToAnAliasIsAnsweredFromTheAlias(t *testing.T) {
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprintf("own server %t", own), func(t *testing.T) {
			account, team := newRecordingSMTPServer(t), newRecordingSMTPServer(t)
			identity := models.Identity{Name: "Sales team", Email: "team@example.com"}
			used, unused := account, team
			if own {
				identity.SMTPHost, identity.SMTPPort, identity.SMTPTLSMode, identity.SMTPUsername = "127.0.0.1", team.port, "plaintext", "team-login"
				used, unused = team, account
			}
			f, _ := ownedReplyInvitationFixture(t, "127.0.0.1", account.port, nil, aliasInvitationDAV("team@example.com"))
			addOwnedIdentity(t, f, "alice", identity)
			id, err := queueOwnedReply(t, f)
			if err != nil {
				t.Fatal(err)
			}
			if more, err := ownedReplyDeliveryScope(t, f).send(t.Context()); !more || err != nil {
				t.Fatal("not sent", more, err)
			}
			sent := used.messages()
			if len(sent) != 1 || sent[0].from != "<team@example.com>" || !strings.Contains(sent[0].data, `From: "Sales team" <team@example.com>`) || strings.Contains(sent[0].data, "alice@example.com") {
				t.Fatalf("sent %+v", sent)
			}
			if own && sent[0].login != "team-login:team-secret" {
				t.Fatalf("signed in as %s", sent[0].login)
			}
			if len(unused.messages()) != 0 {
				t.Fatal("sent through the other server too")
			}
			if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
				send, err := db.GetOutgoingSend(t.Context(), id)
				if err == nil && send.Status != storage.OutgoingSendSent {
					t.Fatalf("recorded as %s: %s", send.Status, send.LastError)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Bob's identity with the same address is no reason to answer as Alice's.
func TestUserCalendarAliasAnswerNeedsTheOwnersIdentity(t *testing.T) {
	account := newRecordingSMTPServer(t)
	f, _ := ownedReplyInvitationFixture(t, "127.0.0.1", account.port, nil, aliasInvitationDAV("team@example.com"))
	addOwnedIdentity(t, f, "bob", models.Identity{Email: "team@example.com"})
	if _, err := queueOwnedReply(t, f); err == nil {
		t.Fatal("answered as an address of someone else")
	}
	addOwnedIdentity(t, f, "alice", models.Identity{Email: "team@example.com"})
	if _, err := queueOwnedReply(t, f); err != nil {
		t.Fatal(err)
	}
	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
		_, err := db.Write().Exec(`DELETE FROM account_identities`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ownedReplyDeliveryScope(t, f).send(t.Context()); err == nil || len(account.messages()) != 0 {
		t.Fatalf("sent without the identity: %v", err)
	}
}
