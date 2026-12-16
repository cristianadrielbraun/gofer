package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	ical "github.com/emersion/go-ical"
)

func calendarProviderDraft(t *testing.T, allDay bool) calendar.EventDraft {
	t.Helper()
	values := calendarCreateForm()
	if allDay {
		values.Set("all_day", "true")
	}
	draft, err := parseCalendarEventDraft(calendarCreateHTTPRequest(values, "one"))
	if err != nil {
		t.Fatal(err)
	}
	return draft
}

func TestGoogleCalendarCreationUsesStableIDAndRecoversConflict(t *testing.T) {
	for _, options := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		allDay, recurring := options[0], options[1]
		t.Run(fmt.Sprint(options), func(t *testing.T) {
			draft := calendarProviderDraft(t, allDay)
			if recurring {
				draft.Recurrence = &calendar.RecurrenceDraft{Frequency: "weekly", Interval: 2, Count: 4}
			}
			var stored map[string]any
			var posts, gets int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-token" {
					t.Error("missing authorization")
				}
				if !strings.HasPrefix(r.URL.Path, "/calendars/work@example.com/events") {
					t.Errorf("wrong source URL %s", r.URL.Path)
				}
				if r.Method == http.MethodGet {
					gets++
					_ = json.NewEncoder(w).Encode(stored)
					return
				}
				posts++
				if stored != nil {
					w.WriteHeader(409)
					return
				}
				if err := json.NewDecoder(r.Body).Decode(&stored); err != nil {
					t.Error(err)
				}
				if stored["id"] != strings.ReplaceAll(draft.RequestID, "-", "") {
					t.Error("event identity is not stable")
				}
				if _, ok := stored["attendees"]; ok {
					t.Error("creation added invitations")
				}
				if _, ok := stored["recurrence"]; ok != recurring {
					t.Error("creation changed recurrence")
				}
				if recurring && stored["recurrence"].([]any)[0] != "RRULE:FREQ=WEEKLY;INTERVAL=2;BYDAY=FR;WKST=MO;COUNT=4" {
					t.Errorf("wrong Google rule: %v", stored["recurrence"])
				}
				start := stored["start"].(map[string]any)
				if allDay {
					if start["date"] != "2026-10-02" {
						t.Error("missing date-only start")
					}
				} else if start["timeZone"] != "Europe/Prague" || start["dateTime"] != "2026-10-02T09:00:00+02:00" {
					t.Error("wrong zoned start")
				}
				w.WriteHeader(201)
				_ = json.NewEncoder(w).Encode(stored)
			}))
			defer server.Close()
			prior := googleCalendarAPIBaseURL
			googleCalendarAPIBaseURL = server.URL
			defer func() { googleCalendarAPIBaseURL = prior }()
			for range 2 {
				remote, err := createGoogleCalendarEvent(davTestContext(t), "test-token", "work@example.com", draft)
				if err != nil || remote.AllDay != allDay || remote.Summary != "Planning" || calendarUpdateHasDetails(remote.Recurrence) != recurring {
					t.Fatalf("created=%#v, err=%v", remote, err)
				}
			}
			if posts != 2 || gets != 1 {
				t.Fatalf("posts=%d gets=%d", posts, gets)
			}
			stored["extendedProperties"] = map[string]any{"private": map[string]string{"goferCreateHash": "foreign"}}
			if _, err := createGoogleCalendarEvent(davTestContext(t), "test-token", "work@example.com", draft); err == nil {
				t.Fatal("foreign conflicting event accepted")
			}
		})
	}
}

func TestOutlookCalendarCreationUsesTransactionIDAndPreservesDates(t *testing.T) {
	for _, options := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		allDay, recurring := options[0], options[1]
		t.Run(fmt.Sprint(options), func(t *testing.T) {
			draft := calendarProviderDraft(t, allDay)
			if recurring {
				draft.Recurrence = &calendar.RecurrenceDraft{Frequency: "weekly", Interval: 2, Count: 4}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/me/calendars/primary/events" || r.Header.Get("Prefer") != `IdType="ImmutableId"` {
					t.Error("incorrect Graph creation request")
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if payload["transactionId"] != draft.RequestID || payload["isAllDay"] != allDay {
					t.Error("missing idempotency or all-day state")
				}
				if _, ok := payload["attendees"]; ok {
					t.Error("creation added attendees")
				}
				if _, ok := payload["recurrence"]; ok != recurring {
					t.Error("creation changed recurrence")
				}
				if recurring {
					rule := payload["recurrence"].(map[string]any)
					pattern, span := rule["pattern"].(map[string]any), rule["range"].(map[string]any)
					if pattern["type"] != "weekly" || pattern["interval"] != float64(2) || pattern["daysOfWeek"].([]any)[0] != "friday" || span["type"] != "numbered" || span["numberOfOccurrences"] != float64(4) {
						t.Errorf("wrong Graph rule: %v", rule)
					}
				}
				start := payload["start"].(map[string]any)
				end := payload["end"].(map[string]any)
				if start["timeZone"] != "Europe/Prague" || end["timeZone"] != "Europe/Prague" {
					t.Error("creation discarded the chosen timezone")
				}
				if allDay && (start["dateTime"] != "2026-10-02T00:00:00" || end["dateTime"] != "2026-10-03T00:00:00") {
					t.Error("invalid exclusive all-day end")
				}
				payload["id"] = "graph-event"
				w.WriteHeader(201)
				_ = json.NewEncoder(w).Encode(payload)
			}))
			defer server.Close()
			prior := outlookGraphBaseURL
			outlookGraphBaseURL = server.URL
			defer func() { outlookGraphBaseURL = prior }()
			remote, err := createOutlookCalendarEvent(davTestContext(t), "test-token", "primary", draft)
			if err != nil || remote.RemoteID != "graph-event" || remote.AllDay != allDay || calendarUpdateHasDetails(remote.Recurrence) != recurring {
				t.Fatalf("created=%#v, err=%v", remote, err)
			}
			if !allDay && (!remote.StartAt.Equal(*draft.StartAt) || !remote.EndAt.Equal(*draft.EndAt)) {
				t.Fatal("Graph creation changed the instants")
			}
		})
	}
}

func TestCalDAVCreationIsConditionalEscapedAndRetryable(t *testing.T) {
	for _, options := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		allDay, recurring := options[0], options[1]
		t.Run(fmt.Sprint(options), func(t *testing.T) {
			draft := calendarProviderDraft(t, allDay)
			if recurring {
				draft.Recurrence = &calendar.RecurrenceDraft{Frequency: "weekly", Interval: 2, Count: 4}
			}
			draft.Description = "Notes; commas, unicode: Žluťoučký\r\nBEGIN:VEVENT\nSUMMARY:injection"
			var stored string
			var puts, gets int
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, password, ok := r.BasicAuth()
				if !ok || user != "calendar-user" || password != "calendar-password" {
					t.Error("missing calendar credentials")
				}
				if r.URL.Path != "/calendar/"+draft.RequestID+".ics" {
					t.Error("wrong resource URL")
				}
				w.Header().Set("ETag", `"created-v1"`)
				if r.Method == "GET" {
					gets++
					_, _ = io.WriteString(w, stored)
					return
				}
				puts++
				if r.Method != "PUT" || r.Header.Get("If-None-Match") != "*" || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/calendar") {
					t.Error("unsafe CalDAV creation request")
				}
				if stored != "" {
					w.WriteHeader(412)
					return
				}
				raw, _ := io.ReadAll(r.Body)
				stored = string(raw)
				decoded, err := ical.NewDecoder(strings.NewReader(stored)).Decode()
				if err != nil || len(decoded.Events()) != 1 {
					t.Error("iCalendar text injection created extra components")
				}
				if recurring {
					if rule := decoded.Events()[0].Props.Get("RRULE"); rule == nil || rule.Value != "FREQ=WEEKLY;INTERVAL=2;BYDAY=FR;WKST=MO;COUNT=4" {
						t.Errorf("wrong CalDAV recurrence: %v", rule)
					}
					if _, err := parseCalDAVEvents("https://example.com/event.ics", `"v1"`, stored, nil); err == nil {
						t.Error("normal sync must still reject an unexpanded recurring master")
					}
				}
				w.WriteHeader(201)
			}))
			defer server.Close()
			prior := davHTTPTransport
			davHTTPTransport = server.Client().Transport
			defer func() { davHTTPTransport = prior }()
			source := storage.CalendarSource{RemoteID: server.URL + "/calendar/"}
			for range 2 {
				remote, err := createCalDAVCalendarEvent(davTestContext(t), source, "calendar-user", "calendar-password", draft)
				if err != nil || remote.AllDay != allDay || remote.ICalUID != draft.RequestID+"@gofer" || remote.Summary != "Planning" || calendarUpdateHasDetails(remote.Recurrence) != recurring {
					t.Fatalf("created=%#v, err=%v", remote, err)
				}
			}
			// The first creation reads back what was stored; the retry finds the
			// event already there and reads it instead of creating it again.
			if puts != 2 || gets != 2 {
				t.Errorf("puts=%d gets=%d", puts, gets)
			}
		})
	}
}

// Aruba stores a created event in its own form: a UID without "@gofer", no
// Gofer properties, and an ETag only on GET.
func TestCalDAVCreationKeepsTheEventTheServerStored(t *testing.T) {
	draft := calendarProviderDraft(t, false)
	var stored string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("ETag", `"server-v1"`)
			_, _ = io.WriteString(w, stored)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		rewritten := []string{}
		for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
			if strings.HasPrefix(line, "X-GOFER-") {
				continue
			}
			rewritten = append(rewritten, strings.Replace(line, "@gofer", "", 1))
		}
		stored = strings.Join(rewritten, "\n")
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()
	prior := davHTTPTransport
	davHTTPTransport = server.Client().Transport
	defer func() { davHTTPTransport = prior }()
	source := storage.CalendarSource{RemoteID: server.URL + "/calendar/"}
	remote, err := createCalDAVCalendarEvent(davTestContext(t), source, "calendar-user", "calendar-password", draft)
	if err != nil {
		t.Fatal(err)
	}
	if remote.ICalUID != draft.RequestID || remote.ETag != `"server-v1"` || remote.Summary != "Planning" {
		t.Fatalf("created=%#v", remote)
	}
}

func TestCalendarCreationRejectsRedirectsAndMissingProviderIdentity(t *testing.T) {
	var leaked int
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked++; w.WriteHeader(201) }))
	defer foreign.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, foreign.URL, 307) }))
	defer redirect.Close()
	var output map[string]any
	if err := calendarCreateJSON(davTestContext(t), http.MethodPost, redirect.URL, "secret", map[string]string{"title": "Private"}, &output); err == nil || leaked != 0 {
		t.Fatal("provider creation followed a redirect with private data")
	}
	for _, err := range []error{calendarCreateProviderError{400}, calendarCreateProviderError{403}, calendarCreateProviderError{409}, calendarCreateAuthError{context.Canceled}} {
		if calendarCreateUncertain(err) {
			t.Fatalf("known preflight/provider rejection classified as ambiguous: %v", err)
		}
	}
	if !calendarCreateUncertain(context.DeadlineExceeded) || !calendarCreateUncertain(calendarCreateProviderError{503}) {
		t.Fatal("uncertain result must retain the same request ID")
	}
}
