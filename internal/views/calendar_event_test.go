package views

import (
	"bytes"
	"context"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	htmlnode "golang.org/x/net/html"
)

func TestCalendarEventDetailsDateAndTimeZone(t *testing.T) {
	prague, err := time.LoadLocation("Europe/Prague")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.October, 24, 23, 30, 0, 0, time.UTC)
	end := start.Add(3 * time.Hour)
	for _, test := range []struct {
		name, date, zone string
		event            CalendarEvent
	}{
		{"single all-day", "Saturday, October 24, 2026", "", CalendarEvent{AllDay: true, StartDate: "2026-10-24", EndDate: "2026-10-25"}},
		{"all-day exclusive end across DST", "Sat, Oct 24, 2026 – Mon, Oct 26, 2026", "", CalendarEvent{AllDay: true, StartDate: "2026-10-24", EndDate: "2026-10-27"}},
		{"timed across DST", "Sunday, October 25, 2026", "Europe/Prague (CEST → CET)", CalendarEvent{StartAt: &start, EndAt: &end}},
		{"instant", "Sunday, October 25, 2026", "Europe/Prague (CEST)", CalendarEvent{StartAt: &start, EndAt: &start}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := calendarEventDetailsDate(context.Background(), test.event, prague); got != test.date {
				t.Fatalf("date = %q, want %q", got, test.date)
			}
			if got := calendarEventDetailsTimeZone(test.event, prague); got != test.zone {
				t.Fatalf("timezone = %q, want %q", got, test.zone)
			}
		})
	}
	crossDayEnd := start.Add(24 * time.Hour)
	if got := calendarEventDetailsDate(context.Background(), CalendarEvent{StartAt: &start, EndAt: &crossDayEnd}, prague); got != "Sun, Oct 25, 2026 – Mon, Oct 26, 2026" {
		t.Fatalf("cross-day date = %q", got)
	}
}

func TestCalendarEventDialogRendersReadOnlyDetails(t *testing.T) {
	start := time.Date(2026, time.October, 3, 9, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	details := CalendarEventDetails{
		Event:       CalendarEvent{ID: "event-id", Summary: "Planning <script>alert(1)</script>", SourceName: "Work", SourceColor: "#4285f4", Location: "Room 2", StartAt: &start, EndAt: &end},
		Description: "First line\n" + strings.Repeat("Complete description. ", 25) + "Last line",
		Organizer:   CalendarEventParticipant{Name: "Organizer", Email: "organizer@example.com"},
		Attendees:   []CalendarEventParticipant{{Name: "Guest", Email: "guest@example.com", ResponseStatus: "accepted", Optional: true}},
	}
	var output bytes.Buffer
	if err := CalendarEventDialog(details, time.UTC).Render(t.Context(), &output); err != nil {
		t.Fatal(err)
	}
	html := output.String()
	for _, expected := range []string{
		`id="calendar-event-details-dialog"`, `aria-labelledby="calendar-event-details-title"`,
		`Planning &lt;script&gt;alert(1)&lt;/script&gt;`, `Saturday, October 3, 2026`, `9:00 AM–10:00 AM`,
		`Work`, `Room 2`, `organizer@example.com`, `guest@example.com`, `Accepted`, `Optional`, `Last line`,
		`overflow-y-auto`, `w-[calc(100vw_-_2rem)]`, `Read-only.`, `data-templ-dialog-close`,
		// The dialog lays out v2's panel: header, scrolling body, footer.
		`[&amp;_[data-slot=dialog-panel]]:flex`, `[&amp;_[data-slot=dialog-panel]]:flex-col`,
	} {
		if !strings.Contains(html, expected) {
			t.Errorf("dialog missing %q", expected)
		}
	}
	if strings.Contains(html, "<script>") || strings.Contains(html, "Save") || strings.Contains(html, "border-l-2") {
		t.Fatal("dialog includes unsafe HTML, editing actions, or a colored left border")
	}

	output.Reset()
	if err := CalendarEventDialog(CalendarEventDetails{Event: CalendarEvent{AllDay: true, StartDate: "2026-10-03", EndDate: "2026-10-04"}}, time.UTC).Render(t.Context(), &output); err != nil {
		t.Fatal(err)
	}
	for _, unexpected := range []string{"Location", "Organizer", "Description", "calendar-event-guests-heading", "UTC"} {
		if strings.Contains(output.String(), unexpected) {
			t.Errorf("empty detail still shows %q", unexpected)
		}
	}
	if !strings.Contains(output.String(), "Untitled event") || !strings.Contains(output.String(), "All day") {
		t.Fatal("missing untitled or all-day fallback")
	}
}

func TestCalendarEventDialogScrollsOneColumn(t *testing.T) {
	for _, test := range []struct {
		name                string
		description, guests bool
	}{
		{"invitation with long notes", true, true},
		{"description only", true, false},
		{"guests without description", false, true},
		{"compact event", false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			details := CalendarEventDetails{Event: CalendarEvent{ID: "event"}, Response: &CalendarResponseData{EventID: "event", Ready: true}}
			if test.description {
				details.Description = strings.Repeat("Full meeting notes.\n", 100) + "https://example.com/" + strings.Repeat("long-link", 100)
			}
			if test.guests {
				for range 50 {
					details.Attendees = append(details.Attendees, CalendarEventParticipant{Email: "guest@example.com"})
				}
			}
			var output bytes.Buffer
			if err := CalendarEventDialog(details, time.UTC).Render(t.Context(), &output); err != nil {
				t.Fatal(err)
			}
			markup := output.String()
			if !strings.Contains(markup, "sm:max-w-lg") || !strings.Contains(markup, "max-h-[calc(100dvh-2rem)]") {
				t.Error("details must keep one bounded width and height regardless of content")
			}
			doc, err := htmlnode.Parse(strings.NewReader(markup))
			if err != nil {
				t.Fatal(err)
			}
			nodes := map[string]*htmlnode.Node{}
			var inspect func(*htmlnode.Node)
			inspect = func(node *htmlnode.Node) {
				for _, attr := range node.Attr {
					if attr.Key == "id" {
						nodes[attr.Val] = node
					} else if strings.HasPrefix(attr.Key, "data-calendar-event-") {
						nodes[attr.Key] = node
					} else if attr.Key == "data-slot" && attr.Val == "dialog-panel" {
						nodes["dialog-panel"] = node
					}
				}
				for child := node.FirstChild; child != nil; child = child.NextSibling {
					inspect(child)
				}
			}
			inspect(doc)
			body, response, panel := nodes["data-calendar-event-details-body"], nodes["calendar-event-response"], nodes["dialog-panel"]
			if body == nil || response == nil || panel == nil || body.Parent != panel || response.Parent != panel {
				t.Fatal("response controls must stay pinned below the scrolling details body")
			}
			if !strings.Contains(htmlAttr(body, "class"), "overflow-y-auto") {
				t.Error("details body must scroll")
			}
			within := func(node, ancestor *htmlnode.Node) bool {
				for ; node != nil; node = node.Parent {
					if node == ancestor {
						return true
					}
				}
				return false
			}
			if test.description && !strings.Contains(markup, details.Description) {
				t.Error("full description must render without truncation")
			}
			if test.guests {
				heading := nodes["calendar-event-guests-heading"]
				if heading == nil || !within(heading, body) || strings.Count(markup, `id="calendar-event-guests-heading"`) != 1 || strings.Count(markup, "guest@example.com") != 50 {
					t.Error("all guests must render once inside the scrolling body")
				}
			}
		})
	}
}

func htmlAttr(node *htmlnode.Node, key string) string {
	for _, attr := range node.Attr {
		if attr.Key == key {
			return attr.Val
		}
	}
	return ""
}

func TestCalendarEventsHaveSharedAccessibleDetailsTriggers(t *testing.T) {
	tomorrow := time.Now().UTC().AddDate(0, 0, 1)
	start := time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 9, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	month := NewCalendarMonthData(start, time.Monday)
	month.Events = []CalendarEvent{{ID: "event-id", Summary: "Planning", StartAt: &start, EndAt: &end}}
	var output bytes.Buffer
	if err := CalendarPage(month, nil).Render(t.Context(), &output); err != nil {
		t.Fatal(err)
	}
	for _, attribute := range []string{`hx-get="/api/calendar/events/event-id"`, `hx-target="#app-pane-dialogs"`, `aria-haspopup="dialog"`, `data-calendar-event-trigger`} {
		if got := strings.Count(output.String(), attribute); got != 2 {
			t.Errorf("attribute %q count = %d, want grid and agenda triggers", attribute, got)
		}
	}
}

func TestCalendarEventEditAffordanceFollowsCapability(t *testing.T) {
	for _, test := range []struct {
		name, reason string
		canEdit      bool
	}{
		{"supported", "", true},
		{"recurring read-only", "Recurring events must be edited in your calendar provider.", false},
		{"permissions read-only", "This calendar has read-only access.", false},
		{"escaped reason", "Unsupported <script>reason</script>", false},
		{"unspecified read-only", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			details := CalendarEventDetails{Event: CalendarEvent{ID: "event/with space?#"}, CanEdit: test.canEdit, EditUnavailableReason: test.reason}
			if err := CalendarEventDialog(details, time.UTC).Render(t.Context(), &output); err != nil {
				t.Fatal(err)
			}
			markup := output.String()
			editButton := regexp.MustCompile(`<button[^>]*data-calendar-edit-trigger[^>]*>`).FindString(markup)
			if test.canEdit {
				for _, want := range []string{
					`data-calendar-create-trigger`, `data-calendar-edit-trigger`, `type="button"`,
					`hx-get="/api/calendar/events/event%2Fwith%20space%3F%23/edit"`, `hx-target="#app-pane-dialogs"`,
					`hx-swap="innerHTML"`, `hx-sync="#app-pane-dialogs:replace"`, `hx-disabled-elt="this"`,
					`aria-haspopup="dialog"`, `aria-controls="calendar-create-dialog"`,
				} {
					if !strings.Contains(editButton, want) {
						t.Errorf("edit button missing %q", want)
					}
				}
				if strings.Contains(markup, "Read-only") || strings.Contains(markup, "data-calendar-edit-unavailable") || strings.Contains(editButton, "data-templ-dialog-close") {
					t.Error("supported edit must load through the shared lifecycle without closing details early")
				}
			} else {
				if editButton != "" || strings.Contains(markup, "data-calendar-create-trigger") {
					t.Error("read-only events must not offer editing")
				}
				if !strings.Contains(markup, "data-calendar-edit-unavailable") || !strings.Contains(markup, "Read-only") {
					t.Error("read-only events must explain editing availability")
				}
				if test.reason == "" {
					if !strings.Contains(markup, "Editing is unavailable for this event.") {
						t.Error("missing read-only fallback")
					}
				} else if test.name != "escaped reason" && !strings.Contains(markup, test.reason) {
					t.Error("missing contextual read-only reason")
				}
				if strings.Contains(markup, "<script>") {
					t.Error("read-only reasons must be escaped")
				}
			}
		})
	}
}

func TestCalendarEventDeleteConfirmationUsesTemplUIAndHTMX(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		var output bytes.Buffer
		details := CalendarEventDetails{Event: CalendarEvent{ID: "event/with space?#", Summary: "Unsafe <script>title</script>"}, CanDelete: allowed, DeleteVersion: `"v1"`}
		if err := CalendarEventDialog(details, time.UTC).Render(t.Context(), &output); err != nil {
			t.Fatal(err)
		}
		markup := output.String()
		if strings.Contains(markup, "data-calendar-delete-trigger") != allowed || strings.Contains(markup, "data-calendar-delete-form") != allowed {
			t.Fatal("delete action did not follow capability")
		}
		if !allowed {
			continue
		}
		for _, want := range []string{
			`data-slot="popover-trigger"`, `data-slot="popover-content"`, `data-popover-positioner`,
			`role="dialog"`, `aria-labelledby="calendar-event-delete-title"`,
			`hx-delete="/api/calendar/events/event%2Fwith%20space%3F%23"`, `hx-params="version"`, `hx-swap="none"`, `hx-sync="this:drop"`,
			`name="version"`, `data-calendar-delete-cancel`, `data-calendar-delete-submit`, `data-calendar-delete-error`, `data-calendar-delete-spinner`,
			`from your calendar provider, not just Gofer`, `Unsafe &lt;script&gt;title&lt;/script&gt;`,
		} {
			if !strings.Contains(markup, want) {
				t.Errorf("missing %q", want)
			}
		}
		version := regexp.MustCompile(`<input[^>]*name="version"[^>]*value="([^"]*)"`).FindStringSubmatch(markup)
		if len(version) != 2 || html.UnescapeString(version[1]) != details.DeleteVersion {
			t.Fatal("confirmation lost the exact event version")
		}
		if strings.Contains(markup, "confirm(") || strings.Count(markup, `data-slot="dialog-content"`) != 1 {
			t.Fatal("confirmation must not open a native browser prompt or replace the modal backdrop")
		}
	}
}

func TestCalendarEventSeriesDeleteConfirmationIsScopedAndInitiallyDisabled(t *testing.T) {
	for _, ready := range []bool{false, true} {
		details := CalendarEventDetails{Event: CalendarEvent{ID: "instance/with space", Summary: "Series <script>unsafe</script>"}, CanDelete: true, DeleteSeries: true}
		if ready {
			details.DeleteVersion = `"master-v1"`
			details.DeleteSeriesID = "remote-master"
		}
		var output bytes.Buffer
		if err := CalendarEventDialog(details, time.UTC).Render(t.Context(), &output); err != nil {
			t.Fatal(err)
		}
		markup := output.String()
		for _, want := range []string{`Delete series`, `Delete the entire series?`, `all occurrences, including past and future events`, `hx-params="version,scope,series_id"`, `name="scope" value="series"`, `data-calendar-delete-load`, `/delete-series-confirmation`, `hx-target="#calendar-event-delete-confirmation-body"`, `data-slot="popover-content"`} {
			if !strings.Contains(markup, want) {
				t.Errorf("series confirmation missing %q", want)
			}
		}
		button := regexp.MustCompile(`<button[^>]*data-calendar-delete-submit[^>]*>`).FindString(markup)
		if regexp.MustCompile(`\sdisabled(?:\s|=|>)`).MatchString(button) == ready {
			t.Fatal("delete readiness does not follow master version availability")
		}
		if strings.Count(markup, `data-slot="dialog-content"`) != 1 || strings.Contains(markup, "<script>") {
			t.Fatal("series confirmation changed backdrop or rendered unescaped text")
		}
	}
}

func TestCalendarGuestSummaryAndInitials(t *testing.T) {
	guests := []CalendarEventParticipant{
		{Name: "Ana Pérez", Email: "ana@example.com", ResponseStatus: "organizer"},
		{Name: "lee", Email: "lee@example.com", ResponseStatus: "accepted"},
		{Email: "ops.team@example.com", ResponseStatus: "tentativelyAccepted"},
		{Email: "x@example.com", ResponseStatus: "declined"},
		{Email: "y@example.com"},
	}
	if got := calendarGuestSummary(context.Background(), guests); got != "2 yes · 1 maybe · 1 no · 1 awaiting" {
		t.Errorf("summary = %q", got)
	}
	if got := calendarGuestSummary(context.Background(), guests[:1]); got != "1 yes" {
		t.Errorf("organizer-only summary = %q", got)
	}
	for person, want := range map[CalendarEventParticipant]string{guests[0]: "AP", guests[1]: "L", guests[2]: "OT", {}: "?"} {
		if got := calendarParticipantInitials(person); got != want {
			t.Errorf("initials(%+v) = %q, want %q", person, got, want)
		}
	}
	details := CalendarEventDetails{Organizer: CalendarEventParticipant{Email: "ANA@example.com"}, Attendees: guests}
	if !calendarOrganizerListed(details) {
		t.Error("organizer listed among guests should be tagged there, not repeated")
	}
}

func TestCalendarEventLoadingDialogIsAccessibleAndPassive(t *testing.T) {
	var output bytes.Buffer
	if err := CalendarEventLoadingDialog().Render(t.Context(), &output); err != nil {
		t.Fatal(err)
	}
	markup := output.String()
	for _, want := range []string{`id="calendar-event-details-dialog"`, `aria-labelledby="calendar-event-details-title"`, `aria-busy="true"`, `role="status"`, `aria-live="polite"`, "Loading event details…", `data-templ-dialog-close`, "motion-safe:animate-pulse"} {
		if !strings.Contains(markup, want) {
			t.Errorf("pending dialog missing %s", want)
		}
	}
	// A v2 dialog is one element with the dialog's id: a second id on it
	// would be dropped by the browser.
	if strings.Contains(markup, "calendar-event-details-content") || strings.Count(markup, `id="calendar-event-details-dialog"`) != 1 {
		t.Error("pending dialog must carry only the dialog's own id")
	}
	for _, unwanted := range []string{"hx-get", "hx-post", "hx-delete", "data-calendar-edit-trigger", "animate-spin"} {
		if strings.Contains(markup, unwanted) {
			t.Errorf("pending dialog contains an active action or spinner: %s", unwanted)
		}
	}
	output.Reset()
	if err := CalendarLoadingTemplates(nil, nil).Render(t.Context(), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `<template id="calendar-event-loading">`) {
		t.Fatal("slow-dialog template is not available across application navigation")
	}
}

func TestCalendarEventTriggersHaveNoRequestSpinner(t *testing.T) {
	start := time.Now().UTC().Add(24 * time.Hour)
	end := start.Add(time.Hour)
	for _, data := range []CalendarMonthData{NewCalendarMonthData(start, time.Monday), NewCalendarWeekData(start, time.Monday)} {
		data.Events = []CalendarEvent{{ID: "timed", Summary: "Planning", StartAt: &start, EndAt: &end}, {ID: "all-day", Summary: "Holiday", AllDay: true, StartDate: start.Format("2006-01-02"), EndDate: start.AddDate(0, 0, 1).Format("2006-01-02")}}
		var output bytes.Buffer
		if err := CalendarPage(data, nil).Render(t.Context(), &output); err != nil {
			t.Fatal(err)
		}
		doc, err := htmlnode.Parse(strings.NewReader(output.String()))
		if err != nil {
			t.Fatal(err)
		}
		triggers := 0
		var visit func(*htmlnode.Node)
		visit = func(node *htmlnode.Node) {
			for _, attr := range node.Attr {
				if attr.Key == "data-calendar-event-trigger" {
					triggers++
					var button bytes.Buffer
					if err := htmlnode.Render(&button, node); err != nil {
						t.Fatal(err)
					}
					for _, bad := range []string{"animate-spin", "htmx-request", "cursor-wait", "disabled:opacity"} {
						if strings.Contains(button.String(), bad) {
							t.Errorf("%s event button flashes request feedback: %s", data.View, bad)
						}
					}
				}
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				visit(child)
			}
		}
		visit(doc)
		if triggers < 4 {
			t.Fatalf("%s must exercise timed and all-day grid and Upcoming events", data.View)
		}
	}
}
