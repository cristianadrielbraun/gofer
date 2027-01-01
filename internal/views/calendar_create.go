package views

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"strconv"
	"strings"
	"time"
)

func calendarTeamsEventParams(data CalendarCreateData) string {
	scope := ""
	if data.EditSeries {
		scope = "series"
	} else if data.EditOccurrence {
		scope = "occurrence"
	}
	raw, _ := json.Marshal(map[string]string{"event_id": data.EventID, "edit_scope": scope})
	return string(raw)
}

func calendarCreatePickerValue(layout, value string) time.Time {
	at, _ := time.Parse(layout, value)
	return at
}

type CalendarCreateSource struct {
	ID          string
	AccountID   string
	Name        string
	AccountName string
	Writable    bool
	Authorized  bool
	Provider    string
}

// CalendarCreateSenders are the addresses an account's events can invite
// guests from, its own first.
type CalendarCreateSenders struct {
	AccountID string
	Addresses []models.Identity
}

// calendarSenderChoices are the choices of an account's From dropdown, by
// address.
func calendarSenderChoices(senders CalendarCreateSenders) []selectChoice {
	choices := make([]selectChoice, len(senders.Addresses))
	for i, address := range senders.Addresses {
		label := address.Email
		if name := strings.TrimSpace(address.Name); name != "" && !strings.EqualFold(name, address.Email) {
			label = name + " · " + address.Email
		}
		choices[i] = selectChoice{Value: strings.ToLower(address.Email), Label: label}
	}
	return choices
}

// sendersOf is the account whose From dropdown source shows, or empty when
// there is nothing to choose.
func (data CalendarCreateData) sendersOf(source CalendarCreateSource) string {
	// Guests can't be added to just one date of a series without any.
	if !storage.CalendarSourceMailServer(source.Provider) || (data.EditOccurrence && data.Organizer == "") {
		return ""
	}
	for _, senders := range data.Senders {
		if senders.AccountID == source.AccountID {
			return senders.AccountID
		}
	}
	return ""
}

type CalendarCreateData struct {
	RequestID       string
	EventID         string
	Version         string
	EditSeries      bool
	EditOccurrence  bool
	FromMail        bool
	Recurrence      *calendar.RecurrenceDraft
	Summary         string
	Description     string
	DescriptionHTML string
	Location        string
	AllDay          bool
	SourceID        string
	TeamsState      string
	MeetingJoinURL  string
	// TeamsReplaceDelete is the delete request that removes this Teams meeting
	// once a copy without Teams is created. Empty when it can't be replaced.
	TeamsReplaceDelete string
	// Reminder is the event's reminder in minutes, "none", or empty for a new
	// event, which keeps the calendar's default.
	Reminder string
	// ShowAs is how the event marks its time; empty means busy.
	ShowAs    string
	Private   bool
	Sources   []CalendarCreateSource
	Date      string
	StartTime string
	// EndDate is inclusive for all-day form values, including edit prefill.
	EndDate  string
	EndTime  string
	TimeZone string
	Guests   string
	// Organizer is who organizes the event already, which can't be changed.
	Organizer string
	Senders   []CalendarCreateSenders
}

type CalendarTeamsData struct {
	State, SourceID, Provider, JoinURL, EventID string
	// Replaceable: an existing Teams meeting that can be replaced by a copy
	// without Teams, since Microsoft can't turn Teams off. Series: that copy
	// is the whole series.
	Replaceable, Series bool
}

// fixedMeeting reports whether the event has a meeting the organizer can't
// choose away: Teams, which Microsoft can't turn off, or one of another
// service that Outlook made.
func (data CalendarTeamsData) fixedMeeting() bool {
	return data.State == "other-online" || (data.State == "existing" && data.Provider != "gmail")
}

// calendarOwnMeetingService is the meeting service a provider's calendars
// make meetings with. ok is false for calendars that have none.
func calendarOwnMeetingService(provider string) (service calendar.MeetingService, ok bool) {
	switch provider {
	case providers.ProviderGmail:
		return calendar.MeetingGoogleMeet, true
	case providers.ProviderOutlook:
		return calendar.MeetingTeams, true
	}
	return calendar.MeetingService{}, false
}

// calendarMeetingServer is a meeting server as the event form's script
// reads it: Offered ones are choices for a new meeting, and the others only
// say whose a link in the location is.
type calendarMeetingServer struct {
	Name       string `json:"name"`
	Address    string `json:"address"`
	EventTitle bool   `json:"eventTitle"`
	Offered    bool   `json:"offered"`
}

// calendarMeetingServers are the servers the event form knows: those it
// offers, in the order Settings lists them, and then the others whose links
// it recognizes.
func calendarMeetingServers(ctx context.Context) (known []calendarMeetingServer, offered []calendar.MeetingServer) {
	offered = calendar.MeetingPreferencesFrom(ctx).Offered()
	add := func(server calendar.MeetingServer, isOffered bool) {
		known = append(known, calendarMeetingServer{Name: server.Name, Address: server.Address, EventTitle: server.EventTitle, Offered: isOffered})
	}
	for _, server := range offered {
		add(server, true)
	}
	for _, server := range calendar.KnownMeetingServers(ctx) {
		if !slices.Contains(offered, server) {
			add(server, false)
		}
	}
	return known, offered
}

// calendarDialogClass sizes a calendar dialog as a bounded column: header and
// footer stay put while the body scrolls inside the viewport. Let content grow
// naturally up to the screen height instead of imposing a fixed desktop cap.
func calendarDialogClass(width string) string {
	return "calendar-dialog w-[calc(100vw_-_2rem)] max-w-[calc(100vw_-_2rem)] " + width +
		" max-h-[calc(100dvh-2rem)] [&_[data-slot=dialog-panel]]:flex [&_[data-slot=dialog-panel]]:max-h-[calc(100dvh-2rem)]" +
		" [&_[data-slot=dialog-panel]]:min-h-0 [&_[data-slot=dialog-panel]]:flex-col [&_[data-slot=dialog-panel]]:gap-0 [&_[data-slot=dialog-panel]]:p-0"
}

// calendarReminderChoices lists the editor's reminder options, keeping an
// event's own reminder when it isn't one of them.
func calendarReminderChoices(ctx context.Context, data CalendarCreateData) (string, [][2]string) {
	choices := [][2]string{{"none", i18n.T(ctx, "calendar.reminder.none")}}
	for _, minutes := range []int{0, 5, 10, 15, 30, 60, 1440} {
		choices = append(choices, [2]string{strconv.Itoa(minutes), CalendarReminderLabel(ctx, minutes)})
	}
	current := data.Reminder
	if current == "" {
		return "default", append([][2]string{{"default", i18n.T(ctx, "calendar.reminder.default")}}, choices...)
	}
	for _, choice := range choices {
		if choice[0] == current {
			return current, choices
		}
	}
	if minutes, err := strconv.Atoi(current); err == nil {
		return current, append(choices, [2]string{current, CalendarReminderLabel(ctx, minutes)})
	}
	return "none", choices
}

// CalendarReminderLabel describes a reminder, in minutes before the start.
func CalendarReminderLabel(ctx context.Context, minutes int) string {
	if minutes == 0 {
		return i18n.T(ctx, "calendar.reminder.at_start")
	}
	return i18n.T(ctx, "calendar.reminder.before", "span", CalendarReminderSpan(ctx, minutes))
}

// CalendarReminderSpan says how long a reminder is, such as "15 minutes".
func CalendarReminderSpan(ctx context.Context, minutes int) string {
	switch {
	case minutes > 0 && minutes%1440 == 0:
		return i18n.N(ctx, "calendar.duration.days", minutes/1440)
	case minutes > 0 && minutes%60 == 0:
		return i18n.N(ctx, "calendar.duration.hours", minutes/60)
	}
	return i18n.N(ctx, "calendar.duration.minutes", minutes)
}

// calendarShowAsChoices lists busy and free, keeping an Outlook event's other
// state when it has one.
func calendarShowAsChoices(ctx context.Context, data CalendarCreateData) (string, [][2]string) {
	choices := [][2]string{{"busy", CalendarShowAsLabel(ctx, "busy")}, {"free", CalendarShowAsLabel(ctx, "free")}}
	switch data.ShowAs {
	case "", "busy":
		return "busy", choices
	case "free":
		return "free", choices
	}
	return data.ShowAs, append(choices, [2]string{data.ShowAs, CalendarShowAsLabel(ctx, data.ShowAs)})
}

// CalendarShowAsLabel names how an event marks its time.
func CalendarShowAsLabel(ctx context.Context, showAs string) string {
	switch showAs {
	case "free", "tentative", "oof", "working_elsewhere":
		return i18n.T(ctx, "calendar.show_as."+showAs)
	}
	return i18n.T(ctx, "calendar.show_as.busy")
}

func calendarPrivateValue(data CalendarCreateData) string {
	if data.Private {
		return "true"
	}
	return "false"
}

// calendarCreateSourceLabel names the calendar with id as its choice in the
// event dialog: the calendar, its account, and whether it is read-only.
// An id that isn't among sources is empty.
func calendarCreateSourceLabel(ctx context.Context, sources []CalendarCreateSource, id string) string {
	for _, source := range sources {
		if source.ID != id {
			continue
		}
		label := source.Name + " · " + source.AccountName
		if !source.Writable {
			label += " " + i18n.T(ctx, "calendar.create.read_only_suffix")
		}
		return label
	}
	return ""
}

// calendarRepeatFrequencyChoices are how often an event repeats. A series
// being edited stays a series, so "Does not repeat" is not offered.
func calendarRepeatFrequencyChoices(ctx context.Context, editSeries bool) []selectChoice {
	return []selectChoice{
		{Value: "none", Label: i18n.T(ctx, "calendar.repeat.none"), Disabled: editSeries},
		{Value: "daily", Label: i18n.T(ctx, "calendar.repeat.daily")},
		{Value: "weekly", Label: i18n.T(ctx, "calendar.repeat.weekly")},
		{Value: "monthly", Label: i18n.T(ctx, "calendar.repeat.monthly")},
		{Value: "yearly", Label: i18n.T(ctx, "calendar.repeat.yearly")},
	}
}
