package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

func jitsiServer(name, address string) calendar.MeetingServer {
	return calendar.MeetingServer{Type: calendar.MeetingJitsi.ID, Name: name, Address: address}
}

// meetingServerRequests sends the signed-in person's requests the way pages
// do, and reads back the servers the next page would offer.
type meetingServerRequests struct {
	t *testing.T
	h *Handler
}

func (m meetingServerRequests) send(r *http.Request, next http.HandlerFunc) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	m.h.LocaleMiddleware(next).ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: "locale-user"})))
	return w
}

func (m meetingServerRequests) post(path string, form url.Values) *httptest.ResponseRecorder {
	routes := http.NewServeMux()
	m.h.registerMeetingServerRoutes(func(pattern string, handler http.HandlerFunc) { routes.HandleFunc(pattern, handler) })
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return m.send(r, routes.ServeHTTP)
}

func (m meetingServerRequests) save(replacing, name, address string) *httptest.ResponseRecorder {
	return m.post(views.MeetingServersPath, url.Values{"server": {replacing}, "type": {calendar.MeetingJitsi.ID}, "name": {name}, "address": {address}})
}

func (m meetingServerRequests) preferences() (got calendar.MeetingPreferences) {
	m.send(httptest.NewRequest(http.MethodGet, "/calendar", nil), func(_ http.ResponseWriter, r *http.Request) { got = calendar.MeetingPreferencesFrom(r.Context()) })
	return got
}

func (m meetingServerRequests) offers(when string, want ...calendar.MeetingServer) {
	m.t.Helper()
	if got := m.preferences().Offered(); !slices.Equal(got, want) {
		m.t.Fatalf("%s: offered %+v, want %+v", when, got, want)
	}
}

func TestPeopleKeepAListOfMeetingServers(t *testing.T) {
	m := meetingServerRequests{t, localeTestHandler(t)}
	work, choir := jitsiServer("Work", "https://meet.example.com"), jitsiServer("Choir", "https://calls.example.org")
	accepted := func(w *httptest.ResponseRecorder, want string) {
		t.Helper()
		if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, "data-meeting-server-error") || !strings.Contains(body, want) {
			t.Fatalf("%d, without %q: %s", w.Code, want, body)
		}
	}
	m.offers("nothing added")
	accepted(m.save("", "Work", "meet.example.com/"), `data-meeting-server="https://meet.example.com"`)
	accepted(m.save("", "Choir", "https://calls.example.org"), `data-meeting-server="https://calls.example.org"`)
	m.offers("two added", work, choir)

	event := storage.CalendarEvent{ID: "event", SourceProvider: "caldav", Location: "https://meet.example.com/lunch-abc"}
	named := func() (name string) {
		m.send(httptest.NewRequest(http.MethodGet, "/calendar", nil), func(_ http.ResponseWriter, r *http.Request) { name = calendarViewEvent(r.Context(), event).Meeting })
		return name
	}
	if got := named(); got != "Work" {
		t.Fatalf("an event on Work shows %q", got)
	}
	accepted(m.save(work.Address, "Office", work.Address), ">Office<")
	work.Name = "Office"
	m.offers("one renamed", work, choir)
	if got := named(); got != "Office" {
		t.Fatalf("after renaming it, the event shows %q", got)
	}

	for _, tc := range []struct{ name, replacing, server, address, want string }{
		{"no name", "", "", "https://new.example.com", "Enter a name of up to 60 characters."},
		{"a name twice", "", "office", "https://new.example.com", "Another server has this name."},
		{"an address twice", "", "New", "https://calls.example.org", "Another server has this address."},
		{"an http address", choir.Address, "Choir", "http://calls.example.org", "Enter the server&#39;s web address"},
		{"a server that's gone", "https://old.example.com", "Old", "https://old.example.com", "This server was removed in the meantime."},
	} {
		if refused := m.save(tc.replacing, tc.server, tc.address); refused.Code != http.StatusOK || !strings.Contains(refused.Body.String(), tc.want) {
			t.Errorf("%s = %d %s", tc.name, refused.Code, refused.Body.String())
		}
	}
	m.offers("after refused ones", work, choir)

	// A page opened before a server was removed sends the old list with the
	// other settings.
	accepted(m.post(views.MeetingServersRemovePath, url.Values{"server": {work.Address}}), `data-meeting-server="https://calls.example.org"`)
	m.offers("one removed", choir)
	if got := named(); got != "" {
		t.Fatalf("after removing its server, the event shows %q", got)
	}
	old, _ := calendar.EncodeMeetingServers([]calendar.MeetingServer{work, choir})
	body, _ := json.Marshal(map[string]string{calendar.MeetingServersSetting: old, "compose_format": "plain"})
	if saved := m.send(httptest.NewRequest(http.MethodPatch, "/api/settings/ui", strings.NewReader(string(body))), m.h.handleSaveUISettings); saved.Code != http.StatusOK {
		t.Fatalf("save the other settings = %d", saved.Code)
	}
	m.offers("after an old page saved", choir)
}

func TestPoliciesDecideOverPeoplesMeetingServers(t *testing.T) {
	m := meetingServerRequests{t, localeTestHandler(t)}
	office, choir := jitsiServer("Office", "https://meet.example.com"), jitsiServer("Choir", "https://calls.example.org")
	m.save("", "Choir", choir.Address)
	setDefaultPreference(t, m.h.db, policy.MeetingServers.Key, `[{"type":"jitsi","name":"Office","address":"https://meet.example.com"}]`, false)
	m.offers("one from the administrator", office, choir)
	if twice := m.save("", "Mine", office.Address); !strings.Contains(twice.Body.String(), "Your administrator already gives you this server.") {
		t.Fatalf("adding the administrator's server = %s", twice.Body.String())
	}
	m.post(views.MeetingServersRemovePath, url.Values{"server": {office.Address}})
	m.offers("after trying to remove it", office, choir)

	setDefaultPreference(t, m.h.db, policy.OwnMeetingServers.Key, `false`, false)
	m.offers("own servers not allowed", office)
	for _, refused := range []*httptest.ResponseRecorder{m.save("", "New", "https://new.example.com"), m.post(views.MeetingServersRemovePath, url.Values{"server": {choir.Address}})} {
		if refused.Code != http.StatusForbidden {
			t.Fatalf("changing the list when it isn't allowed = %d", refused.Code)
		}
	}
	setDefaultPreference(t, m.h.db, policy.OwnMeetingServers.Key, `true`, false)
	m.offers("allowed again", office, choir)

	setDefaultPreference(t, m.h.db, policy.Jitsi.Key, `false`, false)
	m.offers("Jitsi not allowed")
	if refused := m.save("", "New", "https://new.example.com"); refused.Code != http.StatusForbidden {
		t.Fatalf("adding a server without Jitsi = %d", refused.Code)
	}
	if known := m.preferences().Known(); !slices.Equal(known, []calendar.MeetingServer{office, choir}) {
		t.Fatalf("links in events are recognized for %+v", known)
	}
}

// A server saved some other way than from Settings is checked before pages
// link to it.
func TestPagesIgnoreASavedMeetingServerThatIsNotOne(t *testing.T) {
	m := meetingServerRequests{t, localeTestHandler(t)}
	if err := m.h.db.MergeUISettings(t.Context(), "locale-user", map[string]string{calendar.MeetingServersSetting: `[{"type":"jitsi","name":"Work","address":"javascript:alert(1)"}]`}); err != nil {
		t.Fatal(err)
	}
	m.offers("an address that isn't one")
}

func TestProfileImportAddsMeetingServersToTheOnesHere(t *testing.T) {
	h := newProfileTestHandler(t)
	save := func(servers ...calendar.MeetingServer) string {
		t.Helper()
		saved, err := calendar.EncodeMeetingServers(servers)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	work, choir := jitsiServer("Work", "https://meet.example.com"), jitsiServer("Choir", "https://calls.example.org")
	if err := h.db.MergeUISettings(t.Context(), "default", map[string]string{calendar.MeetingServersSetting: save(work)}); err != nil {
		t.Fatal(err)
	}
	imported := profilePreferences{UI: map[string]string{calendar.MeetingServersSetting: save(jitsiServer("Office", work.Address), choir)}}
	if err := importProfilePreferences(t.Context(), h.db, "default", imported, nil); err != nil {
		t.Fatal(err)
	}
	if got := calendar.ParseMeetingServers(h.db.GetUISettings(t.Context(), "default")[calendar.MeetingServersSetting]); !slices.Equal(got, []calendar.MeetingServer{work, choir}) {
		t.Fatalf("after the import = %+v", got)
	}
}

func TestJitsiRoomsJoinFromEventsAndInvitations(t *testing.T) {
	const room = "https://meet.example.com/lunch-abc"
	ctx := calendar.WithMeetingPreferences(context.Background(), func() calendar.MeetingPreferences {
		return calendar.MeetingPreferences{Own: []calendar.MeetingServer{jitsiServer("Work", "https://meet.example.com")}}
	})
	event := storage.CalendarEvent{ID: "event", SourceProvider: "caldav", Location: "Room 4, " + room}
	if got := calendarEventDetails(ctx, event).JoinURL; got != room {
		t.Fatalf("the event joins %q", got)
	}
	if got := calendarViewEvent(ctx, event); got.Meeting != "Work" || got.MeetingLink != room {
		t.Fatalf("the list shows %q with the link %q", got.Meeting, got.MeetingLink)
	}
	if got := calendarEventDetails(context.Background(), event).JoinURL; got != "" {
		t.Fatalf("without the server, the event joins %q", got)
	}
	for _, item := range []mailCalendarEvent{
		{Method: "REQUEST", Location: room}, {Method: "REQUEST", Description: "Join: " + room},
	} {
		if got := mailCalendarCard(ctx, item, time.UTC).JoinURL; got != room {
			t.Fatalf("the invitation %+v joins %q", item, got)
		}
		item.Method = "CANCEL"
		if got := mailCalendarCard(ctx, item, time.UTC).JoinURL; got != "" {
			t.Fatalf("a cancelled meeting joins %q", got)
		}
	}
}

// The servers a policy gives people are added, changed and removed in its
// dialog, on the Default policy and on named ones.
func TestPoliciesGivePeopleMeetingServers(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "ines-moreau")
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	key := policy.MeetingServers.Key
	for _, tc := range []struct {
		policyID, page, action, emptied string
	}{
		{policy.DefaultID, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabAdvanced), views.AdminPolicySettingPath(key), ""},
		{"p-office", views.AdminPolicyPath("p-office", views.AdminPolicyTabAdvanced), views.AdminNamedPolicySettingPath("p-office", key), "[]"},
	} {
		t.Run(tc.policyID, func(t *testing.T) {
			get := func(path string) string {
				t.Helper()
				return getSecuritySettingsPath(t, stack, path, sessionCookie).Body.String()
			}
			send := func(form url.Values) *httptest.ResponseRecorder {
				t.Helper()
				form.Set(auth.CSRFFormFieldName, csrfProofFromForm(t, get(tc.action), tc.action))
				return postSecuritySettings(t, stack, tc.action, form, sessionCookie)
			}
			server := func(replacing, name, address string) url.Values {
				return url.Values{"op": {"add"}, "server": {replacing}, "type": {"jitsi"}, "name": {name}, "address": {address}}
			}
			saved := func(form url.Values, want string) {
				t.Helper()
				if response := send(form); response.Code != http.StatusSeeOther || response.Header().Get("Location") != tc.action {
					t.Fatalf("%v = %d %q", form, response.Code, response.Header().Get("Location"))
				}
				if got := storedPolicyValue(t, db, tc.policyID, key); got != want {
					t.Fatalf("after %v, stored %s; want %s", form, got, want)
				}
			}
			if tc.policyID != policy.DefaultID {
				if dialog := get(tc.action); !strings.Contains(dialog, "data-admin-policy-list-unset") {
					t.Fatal("a named policy's servers aren't left to the others")
				}
				saved(url.Values{"op": {"set"}}, "[]")
			}
			saved(server("", "Office", "meet.example.com/"), `[{"type":"jitsi","name":"Office","address":"https://meet.example.com","event_title":false}]`)
			if row := policyRow(t, get(tc.page), key); !strings.Contains(row, "Office") || strings.Contains(row, "https://") {
				t.Fatalf("the row = %q", row)
			}
			if refused := send(server("", "office", "https://calls.example.org")); refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "Another server has this name.") || !strings.Contains(refused.Body.String(), `value="https://calls.example.org"`) {
				t.Fatalf("a name twice = %d %s", refused.Code, refused.Body.String())
			}
			if edit := get(tc.action + "?server=" + url.QueryEscape("https://meet.example.com")); !strings.Contains(edit, `name="server" value="https://meet.example.com"`) || !strings.Contains(edit, `value="Office"`) || !strings.Contains(edit, "Edit server") {
				t.Fatalf("the form to change it = %q", edit)
			}
			renamed := server("https://meet.example.com", "Head office", "https://meet.example.com")
			renamed.Set("event_title", "1")
			saved(renamed, `[{"type":"jitsi","name":"Head office","address":"https://meet.example.com","event_title":true}]`)
			if tc.policyID == policy.DefaultID {
				if person := get(views.AdminUserPagePath("ines-moreau", views.AdminUserTabPolicy, "")); !strings.Contains(policyRow(t, person, key), "Head office") {
					t.Fatalf("the person's Policy tab = %q", policyRow(t, person, key))
				}
			}
			saved(url.Values{"op": {"remove"}, "server": {"https://meet.example.com"}}, tc.emptied)
			if tc.policyID != policy.DefaultID {
				saved(url.Values{"op": {"clear"}}, "")
			}
		})
	}
}
