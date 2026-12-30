package calendar

import (
	"context"
	"strings"
	"testing"
)

func TestCleanJitsiServer(t *testing.T) {
	for address, want := range map[string]string{
		"":                               "",
		"  meet.example.com ":            "https://meet.example.com",
		"https://Meet.Example.com/":      "https://meet.example.com",
		"HTTPS://meet.example.com":       "https://meet.example.com",
		"https://meet.example.com:8443/": "https://meet.example.com:8443",
		"https://example.com/Jitsi//":    "https://example.com/Jitsi",
	} {
		if got, err := CleanJitsiServer(address); err != nil || got != want {
			t.Errorf("%q is %q, %v; want %q", address, got, err, want)
		}
	}
	for _, address := range []string{
		"http://meet.example.com", "javascript://meet.example.com/", "https://", "https://alex@meet.example.com",
		"https://meet.example.com/?room=1", "https://meet.example.com/#x", "meet example.com", "https://meet.example.com/\"x",
		"https://" + strings.Repeat("a", MaxJitsiServerLength) + ".example.com",
	} {
		if got, err := CleanJitsiServer(address); err == nil {
			t.Errorf("%q is taken as %q", address, got)
		}
	}
}

// withServers is a context for someone who added these servers.
func withServers(t *testing.T, own ...MeetingServer) context.Context {
	return WithMeetingPreferences(t.Context(), func() MeetingPreferences {
		return MeetingPreferences{Own: own, Jitsi: true, AddOwn: true}
	})
}

func TestMeetingServiceOfKnowsJitsiRooms(t *testing.T) {
	own := withServers(t, MeetingServer{Type: MeetingJitsi.ID, Name: "Work", Address: "https://meet.example.com"})
	under := withServers(t, MeetingServer{Type: MeetingJitsi.ID, Name: "Work", Address: "https://example.com/jitsi"})
	for _, link := range []string{
		"https://meet.example.com/lunch-abc", "https://Meet.Example.com/team/lunch", "https://meet.example.com/lunch#config.startWithAudioMuted=true",
		"https://meet.jit.si/lunch",
	} {
		if service, _ := MeetingServiceOf(own, link); service.ID != MeetingJitsi.ID {
			t.Errorf("%q isn't a Jitsi room", link)
		}
	}
	for _, link := range []string{
		"https://meet.example.com/", "https://meet.example.com/static/close.html", "https://meet.example.com/config.js", "https://meet.example.com/a/b/c",
		"https://meet.example.com:8443/lunch", "https://meet.example.com.example.net/lunch", "http://meet.example.com/lunch", "https://meet.jit.si/",
	} {
		if service, ok := MeetingServiceOf(own, link); ok {
			t.Errorf("%q is a %s meeting", link, service.Name)
		}
	}
	if service, _ := MeetingServiceOf(under, "https://example.com/jitsi/lunch"); service.ID != MeetingJitsi.ID {
		t.Error("a server under a path isn't recognized")
	}
	if _, ok := MeetingServiceOf(under, "https://example.com/blog/lunch"); ok {
		t.Error("the rest of a Jitsi server's site is taken for rooms")
	}
	if _, ok := MeetingServiceOf(t.Context(), "https://meet.example.com/lunch"); ok {
		t.Error("someone without that server gets its links recognized")
	}
}

func TestEventMeetingURLFindsJitsiRooms(t *testing.T) {
	ctx := withServers(t, MeetingServer{Type: MeetingJitsi.ID, Name: "Work", Address: "https://meet.example.com"})
	const room, meet = "https://meet.example.com/lunch-abc", "https://meet.google.com/abc-defg-hij"
	for _, tc := range []struct{ name, raw, location, description, want string }{
		{"location", "{}", "Room 4, " + room, "", room},
		{"location with a full stop", "{}", "Join at " + room + ".", "", room},
		{"description", "{}", "Room 4", "Join: " + room, room},
		{"link in an HTML description", "{}", "", `<p><a href="` + room + `">Join</a></p>`, room},
		{"location before description", "{}", room, "https://meet.jit.si/other", room},
		{"Outlook event without Teams", `{"isOnlineMeeting":false}`, room, "", room},
		{"the calendar's own meeting wins", `{"joinUrl":"` + meet + `"}`, room, "", meet},
		{"a Meet link in the description wins", "{}", room, meet, meet},
		{"none", "{}", "Room 4", "Bring lunch", ""},
	} {
		if got := EventMeetingURL(ctx, tc.raw, tc.location, tc.description); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
