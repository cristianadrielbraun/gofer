package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	ical "github.com/emersion/go-ical"
)

func hostileCalendar(events ...string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Feed//EN\r\n" + strings.Join(events, "") + "END:VCALENDAR\r\n"
}

func hostileEvent(uid string, lines ...string) string {
	return "BEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:20260101T000000Z\r\nSUMMARY:" + uid + "\r\n" + strings.Join(lines, "\r\n") + "\r\nEND:VEVENT\r\n"
}

// One event nobody could read leaves the rest of a feed as it is.
func TestCalendarFeedKeepsItsOtherEventsBesideAHostileOne(t *testing.T) {
	start, end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	for name, lines := range map[string][]string{
		"rule without a start":  {"RRULE:FREQ=DAILY"},
		"dates without a start": {"RDATE:20261201T090000Z"},
		"far from Easter":       {"DTSTART:20261104T090000Z", "RRULE:FREQ=YEARLY;BYEASTER=1000"},
		"the 53rd Monday":       {"DTSTART:20261104T090000Z", "RRULE:FREQ=MONTHLY;BYDAY=53MO"},
		"a huge interval":       {"DTSTART:20261104T090000Z", "RRULE:FREQ=MONTHLY;INTERVAL=9223372036854775807"},
		"an hour it never has":  {"DTSTART:20261104T090000Z", "RRULE:FREQ=HOURLY;INTERVAL=24;BYHOUR=10"},
	} {
		feed, err := decodeCalendarFeed([]byte(hostileCalendar(hostileEvent("bad", lines...), hostileEvent("lunch", "DTSTART:20261104T120000Z", "DTEND:20261104T130000Z", "RRULE:FREQ=WEEKLY;COUNT=2"))))
		if err != nil {
			t.Fatal(err)
		}
		events, err := calendarFeedEvents(t.Context(), feed, start, end, time.UTC)
		if err != nil || len(events) != 2 || events[0].Summary != "lunch" || events[1].Summary != "lunch" {
			t.Errorf("%s: %d events, %v; want the two lunches", name, len(events), err)
		}
	}
}

func TestCalendarSeriesWithOnlyListedDates(t *testing.T) {
	feed, err := decodeCalendarFeed([]byte(hostileCalendar(hostileEvent("walk", "DTSTART:20261104T090000Z", "DTEND:20261104T100000Z", "RDATE:20261110T090000Z", "RDATE:20261201T090000Z"))))
	if err != nil {
		t.Fatal(err)
	}
	events, err := calendarFeedEvents(t.Context(), feed, time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC), time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, event := range events {
		got = append(got, event.StartAt.Format("Jan 2 15:04")+"-"+event.EndAt.Format("15:04"))
	}
	if strings.Join(got, ", ") != "Nov 10 09:00-10:00, Dec 1 09:00-10:00" {
		t.Errorf("dates = %v", got)
	}
}

// A few long events that repeat often would take gigabytes, as each date has
// its own copy of the text.
func TestCalendarFeedWithTooMuchToKeepIsRefused(t *testing.T) {
	start, end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	long := "DESCRIPTION:" + strings.Repeat("a", 200<<10)
	for name, test := range map[string]struct {
		event []string
		count int
		want  string
	}{
		"text":   {[]string{"DTSTART:20261101T000000Z", "RRULE:FREQ=HOURLY", long}, 1, "too much text"},
		"events": {[]string{"DTSTART:20261101T000000Z", "RRULE:FREQ=HOURLY;BYMINUTE=0,10,20,30,40,50"}, 9, "more than 100000 events"},
	} {
		var events []string
		for i := range test.count {
			events = append(events, hostileEvent(strings.Repeat("x", i+1), test.event...))
		}
		feed, err := decodeCalendarFeed([]byte(hostileCalendar(events...)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := calendarFeedEvents(t.Context(), feed, start, end, time.UTC); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
	feed, _ := decodeCalendarFeed([]byte(calendarFeedTestData))
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := calendarFeedEvents(stopped, feed, start, end, time.UTC); !errors.Is(err, context.Canceled) {
		t.Errorf("a stopped read = %v", err)
	}
}

// go-ical panics on a parameter that ends with its line.
func TestTruncatedCalendarParameterIsAnError(t *testing.T) {
	data := hostileCalendar("BEGIN:VEVENT\r\nUID:bad\r\nDTSTART;X=\r\nEND:VEVENT\r\n")
	if _, err := parseCalDAVEvents("https://dav.example.test/cal/bad.ics", `"1"`, data, time.UTC); err == nil {
		t.Error("read as an event")
	}
	if _, err := decodeNextCalendar(ical.NewDecoder(strings.NewReader(data))); err == nil {
		t.Error("read as a calendar")
	}
	if zone := calDAVCalendarTimeZone("BEGIN:VCALENDAR\r\nBEGIN:VTIMEZONE\r\nTZID;X=\r\nEND:VTIMEZONE\r\nEND:VCALENDAR\r\n"); zone != "" {
		t.Errorf("time zone = %q", zone)
	}
}

// Anyone can send an invitation, and Gofer adds some by itself, so one it
// couldn't read back from the calendar stays out.
func TestMailInvitationThatRepeatsTooOftenIsRefused(t *testing.T) {
	for rule, accepted := range map[string]bool{
		"FREQ=WEEKLY":                           true,
		"FREQ=DAILY;COUNT=10":                   true,
		"FREQ=SECONDLY":                         false,
		"FREQ=MINUTELY":                         false,
		"FREQ=YEARLY;BYEASTER=1000":             false,
		"FREQ=HOURLY;INTERVAL=24;BYHOUR=10":     false,
		"FREQ=MONTHLY;INTERVAL=999999999999999": false,
	} {
		_, err := readMailInvitation(invitationTestMail("host@example.com", "REQUEST", invitationTestEvent("0", "RRULE:"+rule+"\r\n")), "invite-uid", []string{"guest@example.com"}, false)
		if (err == nil) != accepted {
			t.Errorf("%s: %v, want accepted %v", rule, err, accepted)
		}
	}
}

// A panic while a calendar is read is that calendar's sync error. The others
// are refreshed, and it can be tried again.
func TestCalendarWorkerSurvivesAPanic(t *testing.T) {
	h := calendarWorkerFixture(t)
	ctx := t.Context()
	h.calendarFetchEvents = func(_ context.Context, source storage.CalendarSource, _ calendar.EventQuery) (calendar.EventPage, error) {
		if source.ID == "one-source" {
			panic("an event nobody thought of")
		}
		return calendar.EventPage{}, nil
	}
	h.runCalendarTicks(ctx, time.Now())
	for user, want := range map[string]string{"one": errCalendarPanicked.Error(), "two": ""} {
		sources, err := h.db.ListSelectedCalendarSources(ctx, user)
		if err != nil || len(sources) != 1 {
			t.Fatalf("sources = %v, %v", sources, err)
		}
		if sources[0].SyncError != want || (want != "") != (sources[0].SyncState == "failed") {
			t.Errorf("%s: state %q, error %q; want error %q", user, sources[0].SyncState, sources[0].SyncError, want)
		}
	}
	if len(h.calendarSyncRunning) != 0 {
		t.Errorf("still marked as running: %v", h.calendarSyncRunning)
	}
	h.calendarCheckChanges = func(context.Context, storage.CalendarSource, calendarChangeMark) (bool, error) { panic("nor this") }
	if err := calendarStep("test", func() error {
		_, err := h.calendarSourceChanged(ctx, storage.CalendarSource{}, calendarChangeMark{}, nil)
		return err
	}); !errors.Is(err, errCalendarPanicked) {
		t.Errorf("a panic outside the download = %v", err)
	}
}

type panickingTransport struct{}

func (panickingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	panic("an answer nobody thought of")
}

// The same with accounts, where one person's calendar must not stop Gofer for
// everyone.
func TestUserCalendarSyncSurvivesAPanic(t *testing.T) {
	f := newUserContactPushFixture(t, "carddav", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/calendar")
		_, _ = w.Write([]byte(calendarFeedTestData))
	}))
	rec := httptest.NewRecorder()
	f.h.handleCalendarSubscriptionAdd(rec, subscriptionTestRequest(http.MethodPost, "/api/calendar/subscriptions", `{"url":"`+f.server.URL+`/feed.ics","name":"Club"}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("add: %d %q", rec.Code, rec.Body.String())
	}
	source := func() (found storage.CalendarSource) {
		t.Helper()
		if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
			sources, err := db.ListSelectedCalendarSources(t.Context(), "alice")
			if err == nil && len(sources) == 1 {
				found = sources[0]
			}
			return err
		}); err != nil || found.ID == "" {
			t.Fatalf("subscription = %+v, %v", found, err)
		}
		return found
	}
	account, client := source().AccountID, calendarFeedClient
	defer func() { calendarFeedClient = client }()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

	calendarFeedClient = &http.Client{Transport: panickingTransport{}}
	_, _ = f.h.syncUserCalendarWindow(ctx, "alice", start, start.AddDate(0, 3, 0), account, false, true)
	if after := source(); after.SyncError != errCalendarPanicked.Error() {
		t.Fatalf("sync error = %q (%s)", after.SyncError, after.SyncState)
	}
	calendarFeedClient = client
	if count, err := f.h.syncUserCalendarWindow(ctx, "alice", start, start.AddDate(0, 3, 0), account, false, true); err != nil || count != 5 {
		t.Fatalf("next sync = %d, %v", count, err)
	}
}
