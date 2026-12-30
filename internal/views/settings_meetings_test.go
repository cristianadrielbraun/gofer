package views

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
)

var (
	officeServer = calendar.MeetingServer{Type: calendar.MeetingJitsi.ID, Name: "Office", Address: "https://meet.example.com"}
	choirServer  = calendar.MeetingServer{Type: calendar.MeetingJitsi.ID, Name: "Choir", Address: "https://calls.example.org", EventTitle: true}
)

func contextWithMeetingServers(t *testing.T, meetings calendar.MeetingPreferences) context.Context {
	return calendar.WithMeetingPreferences(t.Context(), func() calendar.MeetingPreferences { return meetings })
}

func TestOnlineMeetingSettingsListTheServers(t *testing.T) {
	both := calendar.MeetingPreferences{Provided: []calendar.MeetingServer{officeServer}, Own: []calendar.MeetingServer{choirServer}, Jitsi: true, AddOwn: true}
	render := func(meetings calendar.MeetingPreferences, refused *MeetingServerForm) string {
		t.Helper()
		var out bytes.Buffer
		if err := OnlineMeetingSettingsCard(refused).Render(contextWithMeetingServers(t, meetings), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	row := func(html, address string) string {
		t.Helper()
		_, rest, found := strings.Cut(html, `data-meeting-server="`+address+`"`)
		if !found {
			return ""
		}
		text, _, _ := strings.Cut(rest, "</li>")
		return text
	}
	html := render(both, nil)
	if office := row(html, officeServer.Address); !strings.Contains(office, ">Office<") || !strings.Contains(office, "data-meeting-server-provided") || strings.Contains(office, "data-meeting-server-edit") {
		t.Errorf("the administrator's server = %q", office)
	}
	if choir := row(html, choirServer.Address); !strings.Contains(choir, ">Choir<") || strings.Contains(choir, "data-meeting-server-provided") || !strings.Contains(choir, "data-meeting-server-edit") || !strings.Contains(choir, "data-meeting-server-remove") {
		t.Errorf("their own server = %q", choir)
	}
	if strings.Contains(html, "data-templ-default-open") {
		t.Error("a dialog opens by itself")
	}

	both.AddOwn = false
	if html = render(both, nil); row(html, officeServer.Address) == "" || row(html, choirServer.Address) != "" || strings.Contains(html, "data-meeting-server-add") {
		t.Errorf("without servers of their own, the card = %q", html)
	}
	if html = render(calendar.MeetingPreferences{Own: both.Own, Jitsi: true}, nil); strings.TrimSpace(html) != "" {
		t.Errorf("with nothing to show or add, the card = %q", html)
	}
	if html = render(calendar.MeetingPreferences{Own: both.Own, AddOwn: true}, nil); strings.TrimSpace(html) != "" {
		t.Errorf("without Jitsi, the card = %q", html)
	}
	if html = render(calendar.MeetingPreferences{Jitsi: true, AddOwn: true}, nil); !strings.Contains(html, "data-meeting-servers-empty") {
		t.Errorf("without servers, the card = %q", html)
	}
}

// A refused server's dialog comes back open, with what was typed and why.
func TestOnlineMeetingSettingsShowARefusedServer(t *testing.T) {
	ctx := contextWithMeetingServers(t, calendar.MeetingPreferences{Own: []calendar.MeetingServer{choirServer}, Jitsi: true, AddOwn: true})
	typed := calendar.MeetingServer{Type: calendar.MeetingJitsi.ID, Name: "Work", Address: "http://meet.example.com"}
	for _, replacing := range []string{"", choirServer.Address} {
		var out bytes.Buffer
		if err := OnlineMeetingSettingsCard(&MeetingServerForm{Replacing: replacing, Server: typed, Error: "Not this one.", Field: MeetingServerFieldAddress}).Render(ctx, &out); err != nil {
			t.Fatal(err)
		}
		html := out.String()
		if strings.Count(html, "data-templ-default-open") != 1 || strings.Count(html, "Not this one.") != 1 {
			t.Fatalf("changing %q: %d dialogs open, the reason %d times", replacing, strings.Count(html, "data-templ-default-open"), strings.Count(html, "Not this one."))
		}
		form := regexp.MustCompile(`(?s)data-meeting-server-form="` + regexp.QuoteMeta(replacing) + `".*?</form>`).FindString(html)
		if !strings.Contains(form, "Not this one.") || !strings.Contains(form, `value="Work"`) || !strings.Contains(form, `value="http://meet.example.com"`) {
			t.Fatalf("changing %q, the form = %q", replacing, form)
		}
	}
}

func TestEventFormOffersEachMeetingServer(t *testing.T) {
	meetings := calendar.MeetingPreferences{Provided: []calendar.MeetingServer{officeServer}, Own: []calendar.MeetingServer{choirServer}, Jitsi: true, AddOwn: true}
	noOwn, noJitsi := meetings, meetings
	noOwn.AddOwn, noJitsi.Jitsi = false, false
	const officeRoom = "https://meet.example.com/lunch-abc"
	for _, tc := range []struct {
		name, location string
		meetings       calendar.MeetingPreferences
		offered        []calendar.MeetingServer
		link           string
	}{
		{"no server", "https://meet.jit.si/lunch-abc", calendar.MeetingPreferences{Jitsi: true, AddOwn: true}, nil, ""},
		{"Jitsi not allowed", "", noJitsi, nil, ""},
		{"own servers not allowed", "", noOwn, []calendar.MeetingServer{officeServer}, ""},
		{"new event", "", meetings, []calendar.MeetingServer{officeServer, choirServer}, ""},
		{"event with a room", "Room 4, " + officeRoom, meetings, []calendar.MeetingServer{officeServer, choirServer}, officeRoom},
	} {
		var out bytes.Buffer
		data := CalendarCreateData{SourceID: "source", Location: tc.location, Sources: []CalendarCreateSource{{ID: "source", Provider: "caldav", Writable: true, Authorized: true}}}
		if err := calendarMeetingRow(data).Render(contextWithMeetingServers(t, tc.meetings), &out); err != nil {
			t.Fatal(err)
		}
		html := out.String()
		row := regexp.MustCompile(`<div data-calendar-meeting-row[^>]*>`).FindString(html)
		if strings.Contains(row, " hidden") != (len(tc.offered) == 0) {
			t.Errorf("%s: row %q", tc.name, row)
		}
		for _, server := range []calendar.MeetingServer{officeServer, choirServer} {
			want := false
			for _, offered := range tc.offered {
				want = want || offered == server
			}
			if strings.Contains(html, `data-templ-value="`+server.Address+`"`) != want {
				t.Errorf("%s: %s is offered: %v", tc.name, server.Name, !want)
			}
		}
		if tc.link != "" && !strings.Contains(html, `href="`+tc.link+`"`) {
			t.Errorf("%s: the room isn't shown: %s", tc.name, html)
		}
	}
}
