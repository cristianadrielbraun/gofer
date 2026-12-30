package views

import (
	"bytes"
	"strings"
	"testing"

	htmlnode "golang.org/x/net/html"
)

// calendarTestToggle is the checkbox that turns the calendar's own meeting
// service on and off, in body.
func calendarTestToggle(t *testing.T, body string) *htmlnode.Node {
	t.Helper()
	doc, err := htmlnode.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var toggle *htmlnode.Node
	var walk func(*htmlnode.Node)
	walk = func(n *htmlnode.Node) {
		if n.Type == htmlnode.ElementNode && calendarTestHasAttr(n, "data-calendar-teams-toggle") && n.Data == "input" {
			toggle = n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if toggle == nil || calendarTestAttr(toggle, "type") != "checkbox" {
		t.Fatalf("no checkbox for the meeting: %s", body)
	}
	return toggle
}

func calendarTestHasAttr(n *htmlnode.Node, name string) bool {
	for _, a := range n.Attr {
		if a.Key == name {
			return true
		}
	}
	return false
}

func TestCalendarTeamsOptionStates(t *testing.T) {
	for _, state := range []string{"available", "available-default", "existing", "other-online", "unsupported", "checking", "recurring", "error"} {
		t.Run(state, func(t *testing.T) {
			var out bytes.Buffer
			if err := CalendarTeamsOption(CalendarTeamsData{State: state}).Render(t.Context(), &out); err != nil {
				t.Fatal(err)
			}
			toggle := calendarTestToggle(t, out.String())
			available := state == "available" || state == "available-default"
			if calendarTestHasAttr(toggle, "disabled") == available || calendarTestHasAttr(toggle, "checked") != (state == "existing") {
				t.Fatalf("invalid state: %v", toggle.Attr)
			}
			// A meeting Microsoft already made can't be chosen away: it has a
			// switch of its own, which submits nothing. The rest is chosen in
			// the dropdown, so the checkbox isn't shown.
			fixed := state == "existing" || state == "other-online"
			if fixed != strings.Contains(out.String(), "data-calendar-meeting-fixed") || fixed != (calendarTestSwitchRoot(toggle) != nil) || fixed == calendarTestHasAttr(toggle, "hidden") {
				t.Fatalf("switch shown = %v, want %v: %s", !fixed, fixed, out.String())
			}
			if name := calendarTestAttr(toggle, "name"); available && (name != "teams_meeting" || calendarTestAttr(toggle, "value") != "true") || !available && name != "" {
				t.Fatalf("submitted as %q", name)
			}
			if retry := strings.Contains(out.String(), "data-calendar-teams-retry"); retry != (state == "error" || state == "checking") {
				t.Fatalf("retry offered = %v", retry)
			}
		})
	}
}

func TestCalendarExistingGoogleMeetCanBeTurnedOff(t *testing.T) {
	var out bytes.Buffer
	if err := CalendarTeamsOption(CalendarTeamsData{State: "existing", Provider: "gmail", JoinURL: "https://meet.google.com/abc-defg-hij"}).Render(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	toggle := calendarTestToggle(t, out.String())
	if calendarTestAttr(toggle, "name") != "" || !calendarTestHasAttr(toggle, "checked") || calendarTestHasAttr(toggle, "disabled") || calendarTestAttr(toggle, "data-calendar-teams-available") != "true" {
		t.Fatalf("existing Meet can't be chosen away: %v", toggle.Attr)
	}
	for _, want := range []string{`type="hidden" name="google_meet_meeting" value="true" data-calendar-meet-existing`, "data-calendar-meet-removal"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestCalendarMeetingDropdownFollowsTheCalendar(t *testing.T) {
	for _, tc := range []struct {
		name, provider, state string
		row, dropdown         bool
		chosen                string
	}{
		{"Google", "gmail", "", true, true, "none"},
		{"Google with Meet", "gmail", "existing", true, true, "google-meet"},
		{"Outlook", "outlook", "", true, true, "none"},
		{"Outlook with Teams", "outlook", "existing", true, false, "teams"},
		{"Outlook with another service", "outlook", "other-online", true, false, "none"},
		{"no service", "caldav", "", false, true, "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := CalendarCreateData{SourceID: "source", EventID: "event", TeamsState: tc.state, Sources: []CalendarCreateSource{{ID: "source", Provider: tc.provider, Writable: true, Authorized: true}}}
			var out bytes.Buffer
			if err := calendarMeetingRow(data).Render(t.Context(), &out); err != nil {
				t.Fatal(err)
			}
			doc, err := htmlnode.Parse(strings.NewReader(out.String()))
			if err != nil {
				t.Fatal(err)
			}
			found := map[string]*htmlnode.Node{}
			var walk func(*htmlnode.Node)
			walk = func(n *htmlnode.Node) {
				for _, name := range []string{"data-calendar-meeting-row", "data-calendar-meeting-choice", "data-calendar-meeting-input"} {
					if calendarTestHasAttr(n, name) {
						found[name] = n
					}
				}
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					walk(c)
				}
			}
			walk(doc)
			if len(found) != 3 {
				t.Fatalf("the row is incomplete: %s", out.String())
			}
			if shown := !calendarTestHasAttr(found["data-calendar-meeting-row"], "hidden"); shown != tc.row {
				t.Errorf("row shown = %v", shown)
			}
			if shown := !calendarTestHasAttr(found["data-calendar-meeting-choice"], "hidden"); shown != tc.dropdown {
				t.Errorf("dropdown shown = %v", shown)
			}
			input := found["data-calendar-meeting-input"]
			if calendarTestAttr(input, "value") != tc.chosen || calendarTestHasAttr(input, "name") {
				t.Errorf("dropdown holds %q and is sent as %q, want %q unsent", calendarTestAttr(input, "value"), calendarTestAttr(input, "name"), tc.chosen)
			}
		})
	}
}

func TestCalendarTeamsUsesScopedHTMXAndCalendarProvider(t *testing.T) {
	data := CalendarCreateData{SourceID: "source", EventID: "event", TeamsState: "existing", Sources: []CalendarCreateSource{{ID: "source", Provider: "outlook", Writable: true, Authorized: true}}}
	var out bytes.Buffer
	if err := CalendarCreateDialog(data).Render(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`data-calendar-source-provider="outlook"`, `hx-get="/api/calendar/meeting-options"`, `hx-params="source_id,event_id,edit_scope"`, `hx-sync="this:replace"`, `data-calendar-teams-state="existing"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestCalendarGoogleMeetOption(t *testing.T) {
	for _, state := range []string{"available", "existing", "unsupported", "checking", "error", "recurring"} {
		var out bytes.Buffer
		if err := CalendarTeamsOption(CalendarTeamsData{State: state, Provider: "gmail"}).Render(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		body := out.String()
		if strings.Contains(body, "teams_meeting") || strings.Contains(body, "data-calendar-meeting-fixed") {
			t.Fatalf("incorrect Meet control: %s", body)
		}
		if state == "available" && !strings.Contains(body, `name="google_meet_meeting"`) {
			t.Fatal("missing opt-in flag")
		}
		if state == "existing" && (!strings.Contains(body, "checked") || !strings.Contains(body, `type="hidden" name="google_meet_meeting" value="true"`)) {
			t.Fatal("existing Meet must be checked and keep the conference unless turned off")
		}
	}
}

func TestCalendarGoogleMeetReadyLinkPreviewControls(t *testing.T) {
	for _, state := range []string{"available", "existing"} {
		var out bytes.Buffer
		if err := CalendarTeamsOption(CalendarTeamsData{Provider: "gmail", State: state, JoinURL: "https://meet.google.com/abc-defg-hij"}).Render(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		html := out.String()
		if state == "available" {
			for _, want := range []string{"data-calendar-meet-preview", `name="google_meet_draft_id"`, `aria-live="polite"`, "Copy link", "retryCalendarMeetPreview"} {
				if !strings.Contains(html, want) {
					t.Errorf("preview missing %s", want)
				}
			}
		} else if !strings.Contains(html, `href="https://meet.google.com/abc-defg-hij"`) || strings.Contains(html, "data-calendar-meet-preview") {
			t.Fatal("existing Meet must display its link without allocating a preview")
		}
	}
}

// calendarTestSwitchRoot returns the drawn switch beside n when n is a
// switch's hidden input, the one that holds its name and state, else nil.
func calendarTestSwitchRoot(n *htmlnode.Node) *htmlnode.Node {
	if n.Type != htmlnode.ElementNode || n.Data != "input" {
		return nil
	}
	prev := n.PrevSibling
	for prev != nil && prev.Type != htmlnode.ElementNode {
		prev = prev.PrevSibling
	}
	if prev == nil || calendarTestAttr(prev, "role") != "switch" {
		return nil
	}
	return prev
}

func calendarTestAttr(n *htmlnode.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

func TestCalendarTeamsPreviewOnlyReservesNewEvents(t *testing.T) {
	for _, eventID := range []string{"", "existing"} {
		var out bytes.Buffer
		if err := CalendarTeamsOption(CalendarTeamsData{Provider: "outlook", State: "available", EventID: eventID}).Render(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		html := out.String()
		has := strings.Contains(html, `name="teams_draft_id"`)
		if has != (eventID == "") {
			t.Fatal("Teams preview eligibility does not match event scope")
		}
		if has {
			for _, want := range []string{`data-calendar-meeting-provider="teams_meeting"`, `data-calendar-meet-status`, `data-calendar-meet-url`, `Copy link`, `retryCalendarTeamsPreview`} {
				if !strings.Contains(html, want) {
					t.Fatalf("missing preview control %s", want)
				}
			}
		}
	}
}

func TestCalendarTeamsReplacementIsOfferedOnlyWhenReplaceable(t *testing.T) {
	for _, tc := range []struct {
		data              CalendarTeamsData
		replaceable, note bool
	}{
		{CalendarTeamsData{State: "existing", Provider: "outlook", Replaceable: true}, true, false},
		{CalendarTeamsData{State: "existing", Provider: "outlook", Replaceable: true, Series: true}, true, true},
		{CalendarTeamsData{State: "existing", Provider: "outlook"}, false, false},
	} {
		var out bytes.Buffer
		if err := CalendarTeamsOption(tc.data).Render(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		body := out.String()
		if strings.Contains(body, "data-calendar-teams-replace-toggle") != tc.replaceable || strings.Contains(body, "data-calendar-teams-replace-confirm") != tc.replaceable {
			t.Fatalf("replacement offered=%v for %+v", !tc.replaceable, tc.data)
		}
		if strings.Contains(body, `name="teams_meeting"`) {
			t.Fatal("an existing Teams meeting submits a Teams setting", body)
		}
		if strings.Contains(body, "Changes made to single dates") != tc.note {
			t.Fatalf("series note shown=%v for %+v", !tc.note, tc.data)
		}
	}
}
