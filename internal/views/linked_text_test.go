package views

import (
	"bytes"
	"strings"
	"testing"
)

func TestLinkedTextLinksOnlyWebAddresses(t *testing.T) {
	link := func(address string) string {
		return `<a href="` + address + `" target="_blank" rel="noopener noreferrer" class="break-all underline underline-offset-4">` + address + `</a>`
	}
	for _, tc := range []struct{ name, text, want string }{
		{"no address", "Room 4", "Room 4"},
		{"only an address", "https://meet.example.com/lunch", link("https://meet.example.com/lunch")},
		{"text around it", "Room 4, https://meet.example.com/lunch.\nThird floor", "Room 4, " + link("https://meet.example.com/lunch") + ".\nThird floor"},
		{"in parentheses", "Room 4 (http://maps.example.com/a_(b))", "Room 4 (" + link("http://maps.example.com/a_(b)") + ")"},
		{"two addresses", "https://a.example.com https://b.example.com", link("https://a.example.com") + " " + link("https://b.example.com")},
		{"markup is text", `<b>x</b> https://a.example.com/"onclick="x`, "&lt;b&gt;x&lt;/b&gt; " + link("https://a.example.com/") + "&#34;onclick=&#34;x"},
		{"not a web address", "javascript:alert(1) ftp://a.example.com", "javascript:alert(1) ftp://a.example.com"},
		{"hidden destination", "https://bank.example.com@evil.example.com/", "https://bank.example.com@evil.example.com/"},
	} {
		var out bytes.Buffer
		if err := linkedText(tc.text).Render(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		if out.String() != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, out.String(), tc.want)
		}
	}
}

func TestEventAndInvitationLocationsLink(t *testing.T) {
	const want = `Room 4, <a href="https://meet.example.com/lunch"`
	var dialog, card bytes.Buffer
	event := CalendarEvent{ID: "event", Summary: "Lunch", AllDay: true, StartDate: "2026-10-02", EndDate: "2026-10-03", Location: "Room 4, https://meet.example.com/lunch"}
	if err := CalendarEventDialog(CalendarEventDetails{Event: event}, nil).Render(t.Context(), &dialog); err != nil {
		t.Fatal(err)
	}
	if err := MailCalendarFooter("mail", []MailCalendarEventData{{Summary: "Lunch", Location: event.Location}}).Render(t.Context(), &card); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"event": dialog.String(), "invitation": card.String()} {
		if !strings.Contains(body, want) {
			t.Errorf("the %s's location has no link", name)
		}
	}
}
