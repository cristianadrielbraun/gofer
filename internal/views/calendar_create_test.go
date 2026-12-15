package views

import (
	"bytes"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	htmlnode "golang.org/x/net/html"
)

func TestCalendarCreateUsesTemplUIControls(t *testing.T) {
	data := CalendarCreateData{SourceID: "work", Date: "2026-10-02", EndDate: "2026-10-02", StartTime: "09:00", EndTime: "10:00", TimeZone: "Europe/Prague", Sources: []CalendarCreateSource{
		{ID: "work", Name: "Work", AccountName: "Outlook", Writable: true, Authorized: true},
		{ID: "holidays", Name: "Holidays", AccountName: "Google", Writable: false, Authorized: true},
		{ID: "reconnect", Name: "Personal", AccountName: "Google", Writable: true, Authorized: false},
	}}
	var output bytes.Buffer
	if err := CalendarCreateDialog(data).Render(t.Context(), &output); err != nil {
		t.Fatal(err)
	}
	html := output.String()
	for _, want := range []string{
		`action="/api/calendar/events" method="post"`, `data-calendar-event-id=""`, `name="request_id"`, `New event`, `Create event`,
		`data-calendar-create-source-select`, `id="calendar-create-source"`, `data-slot="select-trigger"`,
		`name="source_id" value="work" required`, `role="listbox"`, `role="group"`,
		`data-templ-value="work" data-selected aria-selected="true" class=`,
		`data-templ-value="holidays" aria-selected="false" data-disabled aria-disabled="true"`,
		`data-calendar-source-authorized="false"`, `Read-only`, `Outlook`, `Google`,
		`data-calendar-rich-editor`, `contenteditable="true"`, `name="description_html"`, `data-calendar-description-toolbar`, `data-slot="label"`, `data-calendar-create-submit`,
		`name="start_date" value="2026-10-02" data-templ-calendar-input`,
		`name="end_date" value="2026-10-02" data-templ-calendar-input`,
		`name="start_time" value="09:00" style=`, `data-time-field-input="calendar-create-start-time-times"`, `id="calendar-create-start-time"`,
		`name="end_time" value="10:00" style=`, `data-time-field-input="calendar-create-end-time-times"`, `id="calendar-create-end-time"`,
		`data-calendar-create-timezone-select`, `placeholder="Search time zones…"`,
		`data-calendar-repeat`, `name="repeat_frequency" value="none"`,
		`data-calendar-repeat-row data-repeating="false"`,
		`data-calendar-repeat-interval-group hidden disabled`,
		`data-calendar-repeat-options hidden disabled`, `data-calendar-repeat-until hidden disabled`, `data-calendar-repeat-count hidden disabled`,
		`id="calendar-create-repeat-interval" data-slot="input" type="number" name="repeat_interval"`,
		`id="calendar-create-repeat-count" data-slot="input" type="number" name="repeat_count"`,
		`name="repeat_until" value="" data-templ-calendar-input`,
		`name="repeat_end" value="never"`,
		`data-calendar-repeat-summary role="status" aria-live="polite"`,
		`Does not repeat`, `Daily`, `Weekly`, `Monthly`, `Yearly`, `Never ends`, `Ends on a date`, `Ends after`,
		`data-calendar-create-date-help hidden role="status" aria-live="polite" aria-atomic="true"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("New event is missing select contract %q", want)
		}
	}
	for _, native := range []string{"<select", "<option", "<datalist", `type="date"`, `type="time"`} {
		if strings.Contains(html, native) {
			t.Errorf("New event must not render native picker markup %s", native)
		}
	}
	if strings.Contains(output.String(), `name="version"`) || strings.Contains(output.String(), "Save changes") {
		t.Error("creation must retain its request ID and create labels")
	}
}

func TestCalendarCreateAndEditUseOneScrollingColumn(t *testing.T) {
	repeat := &calendar.RecurrenceDraft{Frequency: "weekly", Interval: 2, Count: 4}
	for _, test := range []struct {
		name string
		data CalendarCreateData
	}{
		{"new", CalendarCreateData{}},
		{"all-day", CalendarCreateData{AllDay: true}},
		{"repeating", CalendarCreateData{Recurrence: repeat}},
		{"edit", CalendarCreateData{EventID: "event"}},
		{"series", CalendarCreateData{EventID: "event", EditSeries: true, Recurrence: repeat}},
		{"occurrence", CalendarCreateData{EventID: "event", EditOccurrence: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := CalendarCreateDialog(test.data).Render(t.Context(), &output); err != nil {
				t.Fatal(err)
			}
			markup := output.String()
			for _, want := range []string{"sm:max-w-xl", "max-h-[calc(100dvh-2rem)]", "overflow-y-auto"} {
				if !strings.Contains(markup, want) {
					t.Errorf("missing bounded dialog constraint %q", want)
				}
			}
			doc, err := htmlnode.Parse(strings.NewReader(markup))
			if err != nil {
				t.Fatal(err)
			}
			nodes := map[string]*htmlnode.Node{}
			fields := map[string]bool{}
			var inspect func(*htmlnode.Node, bool)
			inspect = func(node *htmlnode.Node, inBody bool) {
				for _, attr := range node.Attr {
					if strings.HasPrefix(attr.Key, "data-calendar-create-") {
						nodes[attr.Key] = node
						inBody = inBody || attr.Key == "data-calendar-create-body"
					} else if attr.Key == "name" && attr.Val != "request_id" && attr.Val != "version" && attr.Val != "edit_scope" {
						fields[attr.Val] = inBody
					}
				}
				if node.Data == "footer" {
					nodes["footer"] = node
				}
				for child := node.FirstChild; child != nil; child = child.NextSibling {
					inspect(child, inBody)
				}
			}
			inspect(doc, false)
			for _, name := range []string{"all_day", "start_date", "start_time", "end_date", "end_time", "timezone", "location", "source_id", "description"} {
				if !fields[name] {
					t.Errorf("%s must render inside the scrolling body", name)
				}
			}
			if _, ok := fields["repeat_frequency"]; ok == test.data.EditOccurrence {
				t.Error("recurrence is offered except when editing just one occurrence")
			}
			body, form := nodes["data-calendar-create-body"], nodes["data-calendar-create-form"]
			viewport := nodes["data-calendar-create-viewport"]
			if body == nil || form == nil || viewport == nil || body.Parent != viewport || viewport.Parent != form {
				t.Fatal("the scrolling body and description viewport must belong to the single form")
			}
			if inBody, exists := fields["summary"]; !exists || inBody {
				t.Error("the event title must remain outside the fading body")
			}
			for _, key := range []string{"data-calendar-create-title-field", "data-calendar-create-error", "footer"} {
				if node := nodes[key]; node == nil || node.Parent != form {
					t.Errorf("%s must stay outside the scrolling body", key)
				}
			}
		})
	}
}

func TestCalendarEditReusesFormWithServerPrefill(t *testing.T) {
	for _, test := range []struct {
		name, endDate string
		allDay        bool
	}{
		{"timed", "2026-10-24", false},
		{"single all-day", "2026-10-24", true},
		{"all-day inclusive end across DST", "2026-10-26", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := CalendarCreateData{
				RequestID: "8d29ced2-98b3-4f55-8d83-bddc7470c486",
				EventID:   "event/with space?#", Version: `version-"<&>`, SourceID: "work", AllDay: test.allDay,
				Summary: "Planning <script>alert(1)</script>", Location: "Room <2>", Description: "Line one\n</textarea><script>unsafe</script>",
				Date: "2026-10-24", EndDate: test.endDate, StartTime: "09:15", EndTime: "10:30", TimeZone: "Europe/Prague",
				Sources: []CalendarCreateSource{{ID: "work", Name: "Work", AccountName: "Outlook", Writable: true, Authorized: true}},
			}
			var output bytes.Buffer
			if err := CalendarCreateDialog(data).Render(t.Context(), &output); err != nil {
				t.Fatal(err)
			}
			markup := output.String()
			for _, want := range []string{
				`id="calendar-create-dialog"`, `data-calendar-create-form`, `data-calendar-event-id="event/with space?#"`,
				`action="/api/calendar/events/event%2Fwith%20space%3F%23"`, `Edit event`, `Close edit event`, `Save changes`,
				`name="version" value="` + html.EscapeString(data.Version) + `"`,
				`name="request_id" value="` + data.RequestID + `"`,
				`data-calendar-create-error role="alert" aria-atomic="true" tabindex="-1"`,
				`value="` + html.EscapeString(data.Summary) + `"`, `value="` + html.EscapeString(data.Location) + `"`, html.EscapeString(data.Description),
				`name="start_date" value="2026-10-24" data-templ-calendar-input`,
				`name="end_date" value="` + test.endDate + `" data-templ-calendar-input`,
				`name="start_time" value="09:15" style=`, `name="end_time" value="10:30" style=`,
				`name="timezone" value="Europe/Prague"`, `data-calendar-rich-editor`, `name="description_html"`,
				`name="repeat_frequency" value="none"`, `data-calendar-repeat-options hidden disabled`,
				`name="repeat_until" value="" data-templ-calendar-input`, `name="repeat_count"`,
			} {
				if !strings.Contains(markup, want) {
					t.Errorf("edit form missing %q", want)
				}
			}
			for _, unwanted := range []string{"Create event", "<script>", "<select", `type="date"`, `type="time"`} {
				if strings.Contains(markup, unwanted) {
					t.Errorf("edit form unexpectedly contains %q", unwanted)
				}
			}
			sourceTrigger := regexp.MustCompile(`<button[^>]*id="calendar-create-source"[^>]*>`).FindString(markup)
			if !regexp.MustCompile(`\sdisabled(?:\s|=|>)`).MatchString(sourceTrigger) || !strings.Contains(sourceTrigger, "select-trigger") {
				t.Error("edit must keep the original templUI calendar selector disabled")
			}
			sourceInputs := regexp.MustCompile(`<input[^>]*name="source_id"[^>]*>`).FindAllString(markup, -1)
			if len(sourceInputs) != 1 || strings.Contains(sourceInputs[0], " disabled") || !strings.Contains(sourceInputs[0], `value="work"`) {
				t.Fatalf("edit must submit exactly one enabled original source_id: %v", sourceInputs)
			}
			if strings.Count(markup, `name="version"`) != 1 || strings.Count(markup, `name="request_id"`) != 1 {
				t.Error("edit must submit exactly one version and request_id")
			}
			allDay := regexp.MustCompile(`<input[^>]*name="all_day"[^>]*>`).FindString(markup)
			if regexp.MustCompile(`\schecked(?:\s|=|>)`).MatchString(allDay) != test.allDay {
				t.Error("all-day checkbox must match server prefill")
			}
			if got := strings.Count(markup, "data-calendar-create-time hidden"); (got == 2) != test.allDay {
				t.Errorf("server-prefilled all-day time controls hidden count = %d", got)
			}
			help := regexp.MustCompile(`<p[^>]*data-calendar-create-date-help[^>]*>`).FindString(markup)
			if strings.Contains(help, " hidden") == test.allDay {
				t.Error("inclusive end-date help must be visible for server-prefilled all-day events")
			}
		})
	}
}

func TestCalendarCreatePickerAssetsLoadOnDirectEntry(t *testing.T) {
	var page, settings bytes.Buffer
	month := NewCalendarMonthData(time.Date(2026, time.October, 2, 12, 0, 0, 0, time.UTC), time.Monday)
	if err := CalendarLayout(nil, month, nil).Render(t.Context(), &page); err != nil {
		t.Fatal(err)
	}
	if err := SettingsComponentScripts().Render(t.Context(), &settings); err != nil {
		t.Fatal(err)
	}
	// The date picker's scripts (components/calendar and datepicker) come
	// with the component bundle; templUI's old ones are gone.
	if !strings.Contains(page.String(), "/assets/js/shadcn-templ-") {
		t.Error("Missing the component bundle with the date picker")
	}
	for _, html := range []string{page.String(), settings.String()} {
		for _, asset := range []string{"datepicker.min.js", "calendar.min.js", "selectbox.min.js"} {
			if strings.Contains(html, asset) {
				t.Errorf("Still loads templUI's %s", asset)
			}
		}
	}
}

func TestCalendarCreateEmptySelectorIsDisabled(t *testing.T) {
	var output bytes.Buffer
	if err := CalendarCreateDialog(CalendarCreateData{}).Render(t.Context(), &output); err != nil {
		t.Fatal(err)
	}
	html := output.String()
	start := strings.LastIndex(html[:max(strings.Index(html, `id="calendar-create-source"`), 0)], `<button`)
	if start < 0 || !strings.Contains(html, `id="calendar-create-source"`) {
		t.Fatal("Missing the calendar trigger")
	}
	end := strings.Index(html[start:], ">")
	if end < 0 || !strings.Contains(html[start:start+end], " disabled") {
		t.Error("No configured calendars must leave the trigger disabled")
	}
	if !strings.Contains(html, "No configured calendars") {
		t.Error("The empty selector needs an explicit placeholder")
	}
}
