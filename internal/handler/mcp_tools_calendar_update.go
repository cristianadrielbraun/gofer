package handler

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// mcpUpdateEventIn names only what changes: a field left out keeps the
// event's own value.
type mcpUpdateEventIn struct {
	EventID         string       `json:"event_id"`
	Series          bool         `json:"series,omitempty" jsonschema:"change every date of a repeating event instead of this one"`
	Summary         *string      `json:"summary,omitempty"`
	Start           *string      `json:"start,omitempty" jsonschema:"YYYY-MM-DDTHH:MM in time_zone, or YYYY-MM-DD for an all-day event"`
	End             *string      `json:"end,omitempty" jsonschema:"YYYY-MM-DDTHH:MM in time_zone, or the last day, YYYY-MM-DD, for an all-day event"`
	AllDay          *bool        `json:"all_day,omitempty" jsonschema:"changing it needs start and end too"`
	TimeZone        *string      `json:"time_zone,omitempty" jsonschema:"an IANA zone such as Europe/Rome; start and end are read in it"`
	Location        *string      `json:"location,omitempty"`
	Description     *string      `json:"description,omitempty" jsonschema:"plain text; it replaces any formatting the description had"`
	Guests          *[]string    `json:"guests,omitempty" jsonschema:"the whole guest list, each 'Name <a@b.c>' or 'a@b.c'; new guests are invited, removed ones are told"`
	ReminderMinutes *int         `json:"reminder_minutes,omitempty" jsonschema:"minutes before the start"`
	NoReminder      bool         `json:"no_reminder,omitempty" jsonschema:"remove the reminder"`
	ShowAs          *string      `json:"show_as,omitempty" jsonschema:"busy or free; tentative, oof and working_elsewhere on Outlook"`
	Private         *bool        `json:"private,omitempty"`
	Repeat          *mcpRepeatIn `json:"repeat,omitempty" jsonschema:"new repeat settings; only with series"`
	Recipients      []string     `json:"recipients,omitempty" jsonschema:"everyone the change emails: the guests after it, of every date of a series, and the guests it removes; needed when there are guests, and the change is refused if they differ from the ones Gofer works out"`
}

// mcpEditForm is the event editor's form as the web app fills it in for
// data, before the user changes anything.
func mcpEditForm(data views.CalendarCreateData) url.Values {
	form := url.Values{"request_id": {data.RequestID}, "version": {data.Version}, "source_id": {data.SourceID},
		"summary": {data.Summary}, "description": {data.Description}, "location": {data.Location}, "timezone": {data.TimeZone},
		"start_date": {data.Date}, "end_date": {data.EndDate}, "guests": {data.Guests}, "private": {strconv.FormatBool(data.Private)}}
	if data.DescriptionHTML != "" {
		form.Set("description_html", data.DescriptionHTML)
	}
	if data.AllDay {
		form.Set("all_day", "true")
	} else {
		form.Set("start_time", data.StartTime)
		form.Set("end_time", data.EndTime)
	}
	if data.Reminder != "" {
		form.Set("reminder", data.Reminder)
	}
	if data.ShowAs != "" {
		form.Set("show_as", data.ShowAs)
	}
	switch {
	case data.EditSeries:
		form.Set("edit_scope", "series")
	case data.EditOccurrence:
		form.Set("edit_scope", "occurrence")
	}
	if r := data.Recurrence; r != nil {
		mcpSetRepeat(form, mcpRepeatIn{Frequency: r.Frequency, Interval: r.Interval, Until: r.Until, Count: r.Count})
	}
	return form
}

// mcpSetRepeat fills the form's repeat fields for r.
func mcpSetRepeat(form url.Values, r mcpRepeatIn) {
	interval := r.Interval
	if interval == 0 {
		interval = 1
	}
	for _, name := range []string{"repeat_until", "repeat_count"} {
		form.Del(name)
	}
	form.Set("repeat_frequency", r.Frequency)
	form.Set("repeat_interval", strconv.Itoa(interval))
	switch {
	case r.Until != "":
		form.Set("repeat_end", "until")
		form.Set("repeat_until", r.Until)
	case r.Count > 0:
		form.Set("repeat_end", "count")
		form.Set("repeat_count", strconv.Itoa(r.Count))
	default:
		form.Set("repeat_end", "never")
	}
}

// mcpApplyEventChanges writes in's changes over the editor's form.
func mcpApplyEventChanges(form url.Values, in mcpUpdateEventIn) error {
	allDay := form.Get("all_day") == "true"
	if in.AllDay != nil && *in.AllDay != allDay {
		if in.Start == nil || in.End == nil {
			return errors.New("changing all_day needs start and end too")
		}
		allDay = *in.AllDay
		form.Del("start_time")
		form.Del("end_time")
		form.Del("all_day")
		if allDay {
			form.Set("all_day", "true")
		}
	}
	for _, when := range []struct {
		value      *string
		date, time string
	}{{in.Start, "start_date", "start_time"}, {in.End, "end_date", "end_time"}} {
		if when.value == nil {
			continue
		}
		date, clock, err := mcpSplitWhen(*when.value, allDay)
		if err != nil {
			return err
		}
		form.Set(when.date, date)
		if !allDay {
			form.Set(when.time, clock)
		}
	}
	set := func(name string, value *string) {
		if value != nil {
			form.Set(name, *value)
		}
	}
	set("summary", in.Summary)
	set("timezone", in.TimeZone)
	set("location", in.Location)
	set("show_as", in.ShowAs)
	if in.Description != nil {
		form.Set("description", *in.Description)
		form.Del("description_html")
	}
	if in.Guests != nil {
		form.Set("guests", strings.Join(*in.Guests, ", "))
	}
	switch {
	case in.NoReminder:
		form.Set("reminder", "none")
	case in.ReminderMinutes != nil:
		form.Set("reminder", strconv.Itoa(*in.ReminderMinutes))
	}
	if in.Private != nil {
		form.Set("private", strconv.FormatBool(*in.Private))
	}
	if in.Repeat != nil {
		if form.Get("edit_scope") != "series" {
			return errors.New("repeat settings change only with series: true")
		}
		mcpSetRepeat(form, *in.Repeat)
	}
	return nil
}

// mcpEditData loads what the event editor shows for event at scope, reading
// a series from its provider as the editor does. In managed mode the
// editor's calendar is the user's own, so the managed editor's read runs.
func (h *Handler) mcpEditData(ctx context.Context, userID string, event storage.CalendarEvent, series bool) (views.CalendarCreateData, error) {
	scope := mcpEventScope(event, series)
	if h.userStorage != nil {
		var scopes []string
		if scope != "" {
			scopes = []string{scope}
		}
		return h.userEventEditData(ctx, userID, event.ID, scopes)
	}
	location, err := h.mcpUserLocation(ctx, userID)
	if err != nil {
		return views.CalendarCreateData{}, err
	}
	source, reason, err := h.calendarEventEditAccess(ctx, event)
	if err != nil {
		return views.CalendarCreateData{}, errors.New("could not verify the calendar: try again")
	}
	if reason != "" {
		return views.CalendarCreateData{}, errors.New(reason)
	}
	var repeat *calendar.RecurrenceDraft
	switch scope {
	case "occurrence":
		if err := calendarOccurrenceExistingRestriction(event); err != nil {
			return views.CalendarCreateData{}, err
		}
		if calendarOccurrenceNeedsSeriesZone(event, source) {
			if master, err := h.readCalendarProviderSeries(ctx, source, event); err == nil {
				calendarOccurrenceUseSeriesZone(&event, master)
			}
		}
	case "series":
		if event, err = h.readCalendarProviderSeries(ctx, source, event); err != nil {
			if errors.Is(err, errCalendarUpdateUnsupported) {
				return views.CalendarCreateData{}, err
			}
			return views.CalendarCreateData{}, errors.New("could not load the series: try again")
		}
		draft, _ := calendarSeriesDraft(calendar.RemoteEvent{AllDay: event.AllDay, StartDate: event.StartDate, EndDate: event.EndDate, StartAt: event.StartAt, EndAt: event.EndAt, StartTimeZone: event.StartTimeZone, Recurrence: []byte(event.RecurrenceJSON)})
		repeat = draft.Recurrence
	}
	return calendarEditData(event, source, "", location, scope == "series", scope == "occurrence", repeat)
}

func (h *Handler) addMCPCalendarUpdateTool(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{Name: "update_event", Title: "Change an event", Annotations: &mcp.ToolAnnotations{OpenWorldHint: boolPtr(true), DestructiveHint: boolPtr(false)}, Meta: mcpRecipientFields("recipients", "guests"),
		Description: "Change an event the user organizes: only the fields given change. Guests are told of the change. A changed series is read again from its calendar, so list_events gives its dates' new IDs."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpUpdateEventIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeCalendarManage)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			event, source, err := h.mcpCalendarEvent(ctx, userID, in.EventID)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if ctx, err = h.mcpCalendarRecipients(ctx, userID, event, source, in.Recipients); err != nil {
				return nil, mcpChangeOut{}, err
			}
			data, err := h.mcpEditData(ctx, userID, event, in.Series)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			form := mcpEditForm(data)
			if err := mcpApplyEventChanges(form, in); err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Method: "PATCH", Path: "/api/calendar/events/{id}", PathValues: map[string]string{"id": data.EventID}, Form: form})
			return nil, mcpChangeOut{Result: out}, err
		})
}
