package views

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func TestCalendarTransferDialogs(t *testing.T) {
	accounts := []models.Account{
		{ID: "a1", Name: "Robin", Email: "robin@example.com", CalendarSyncEnabled: true, CalendarSources: []models.AccountCalendarSource{
			{ID: "s1", Name: "Garden", Provider: "caldav", AccessRole: "owner"},
			{ID: "s2", Name: "Holidays", Provider: "caldav", AccessRole: "reader"},
		}},
		{ID: "a2", Name: "Sam", Email: "sam@example.com", CalendarSyncEnabled: true, CalendarSources: []models.AccountCalendarSource{
			{ID: "s3", Name: "Work", Provider: "gmail", AccessRole: "owner"},
		}},
		{ID: "a3", Name: "Kim", Email: "kim@example.com", CalendarSyncEnabled: true, CalendarSources: []models.AccountCalendarSource{
			{ID: "s4", Name: "Feed", Provider: "ics", AccessRole: "reader"},
		}},
	}
	var out bytes.Buffer
	if err := CalendarSidebarContent(accounts, false).Render(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	page := out.String()
	for _, want := range []string{`aria-label="Calendar actions"`, `data-calendar-import-open=""`, `data-calendar-export-open=""`, `id="calendar-import-dialog"`, `id="calendar-export-dialog"`, `data-calendar-import-open="s1"`, `href="/api/calendar/sources/s2/export"`} {
		if !strings.Contains(page, want) {
			t.Errorf("sidebar lacks %s", want)
		}
	}
	if strings.Contains(page, `data-calendar-import-open="s2"`) {
		t.Error("a read-only calendar's menu offers Import events")
	}
	importDialog := page[strings.Index(page, `id="calendar-import-dialog"`):strings.Index(page, `id="calendar-export-dialog"`)]
	if !strings.Contains(importDialog, `value="source:s1"`) || strings.Contains(importDialog, "source:s2") || !strings.Contains(importDialog, `value="source:s3"`) || strings.Contains(importDialog, "source:s4") {
		t.Error("import offers the wrong calendars: only writable CalDAV, JMAP, Google and Microsoft ones belong")
	}
	if !strings.Contains(importDialog, `value="account:a1"`) || !strings.Contains(importDialog, `value="account:a2"`) || strings.Contains(importDialog, "account:a3") {
		t.Error("import offers new calendars on the wrong accounts")
	}
	exportDialog := page[strings.Index(page, `id="calendar-export-dialog"`):]
	if !strings.Contains(exportDialog, `value="s1"`) || !strings.Contains(exportDialog, `value="s2"`) || !strings.Contains(exportDialog, `value="s3"`) || strings.Contains(exportDialog, `value="s4"`) {
		t.Error("export offers the wrong calendars: read-only ones belong too, feeds don't")
	}
}

// A new calendar on an account whose sign-in can't make calendars is shown
// but can't be picked, nor is it picked first.
func TestCalendarImportDialogNeedsReconnectForNewCalendar(t *testing.T) {
	option := func(reconnect bool) string {
		t.Helper()
		accounts := []models.Account{{ID: "g1", Name: "Robin", Email: "robin@example.com", Provider: "gmail", CalendarSyncEnabled: true, CalendarCreateNeedsReconnect: reconnect,
			OtherCalendarSources: []models.AccountCalendarSource{{ID: "s1", Name: "Holidays", Provider: "gmail", AccessRole: "reader"}}}}
		var out bytes.Buffer
		if err := CalendarImportDialog(accounts).Render(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		page := out.String()
		end := strings.Index(page, `data-templ-value="account:g1"`)
		if end < 0 {
			t.Fatal("no new calendar offered")
		}
		start := strings.LastIndex(page[:end], "<div")
		tag := page[start:]
		tag = tag[:strings.Index(tag, ">")]
		// Its attributes only: its classes name data-disabled variants.
		if class := strings.Index(tag, ` class="`); class >= 0 {
			tag = tag[:class]
		}
		return tag
	}
	if got := option(true); !strings.Contains(got, ` data-disabled`) || strings.Contains(got, ` data-selected`) {
		t.Errorf("the new calendar on an account that needs a reconnect can be picked: %s", got)
	}
	if got := option(false); strings.Contains(got, ` data-disabled`) || !strings.Contains(got, ` data-selected`) {
		t.Errorf("the new calendar on an account that can make calendars isn't picked: %s", got)
	}
}

func TestCalendarAttachmentImportRequiresDestination(t *testing.T) {
	accounts := []models.Account{{
		ID: "standalone", Name: "DAV", Provider: "dav", CalendarSyncEnabled: true,
		CalendarSources: []models.AccountCalendarSource{
			{ID: "editable", Name: "Work", Provider: "caldav", AccessRole: "writer"},
			{ID: "locked", Name: "Holidays", Provider: "caldav", AccessRole: "reader"},
		},
	}}
	var out bytes.Buffer
	if err := CalendarAttachmentImportDialog(accounts, "52", "events.ics").Render(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	page := out.String()
	for _, want := range []string{"events.ics", "Choose a calendar", "source:editable", "data-calendar-import-submit", "data-calendar-import-attachment=\"52\""} {
		if !strings.Contains(page, want) {
			t.Errorf("attachment dialog lacks %q", want)
		}
	}
	for _, unwanted := range []string{"account:standalone", "source:locked", "data-calendar-import-file", "data-calendar-import-name-field", `aria-selected="true"`} {
		if strings.Contains(page, unwanted) {
			t.Errorf("attachment dialog contains %q", unwanted)
		}
	}
	out.Reset()
	if err := CalendarAttachmentImportDialog(nil, "52", "events.ics").Render(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "data-calendar-import-submit") || !strings.Contains(out.String(), "Select a calendar you can edit in Accounts") {
		t.Error("the dialog must explain how to add a destination and offer no submit")
	}
}
