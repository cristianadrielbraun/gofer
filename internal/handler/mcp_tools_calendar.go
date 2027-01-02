package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpEventsMostDays bounds one list_events call, so a client pages through a
// long range instead of loading years of events at once.
const mcpEventsMostDays = 366

type mcpListEventsIn struct {
	From       string `json:"from,omitempty" jsonschema:"first day, YYYY-MM-DD, in the user's time zone; today when empty"`
	To         string `json:"to,omitempty" jsonschema:"last day, YYYY-MM-DD, included; a week after from when empty"`
	CalendarID string `json:"calendar_id,omitempty" jsonschema:"only this calendar (list_calendars); every calendar when empty"`
}

type mcpEventIn struct {
	EventID string `json:"event_id"`
}

type mcpAttendee struct {
	Name     string `json:"name,omitempty"`
	Email    string `json:"email,omitempty"`
	Response string `json:"response,omitempty" jsonschema:"accepted, tentative, declined or needsAction"`
	Optional bool   `json:"optional,omitempty"`
}

type mcpEvent struct {
	ID         string `json:"id"`
	CalendarID string `json:"calendar_id"`
	AccountID  string `json:"account_id"`
	Calendar   string `json:"calendar"`
	Summary    string `json:"summary"`
	Location   string `json:"location,omitempty"`
	AllDay     bool   `json:"all_day,omitempty"`
	Start      string `json:"start" jsonschema:"YYYY-MM-DD for an all-day event, otherwise a time with its offset"`
	End        string `json:"end" jsonschema:"the last day, included, for an all-day event; otherwise a time with its offset"`
	TimeZone   string `json:"time_zone,omitempty"`
	Status     string `json:"status,omitempty"`
	MyResponse string `json:"my_response,omitempty" jsonschema:"the user's answer to an invitation: accepted, tentative, declined, needsAction, or organizer"`
	Recurring  bool   `json:"recurring,omitempty" jsonschema:"one date of a repeating series"`
	// Details only read_event fills.
	Description     string        `json:"description,omitempty"`
	Organizer       *mcpAddress   `json:"organizer,omitempty"`
	Attendees       []mcpAttendee `json:"attendees,omitempty"`
	JoinURL         string        `json:"join_url,omitempty"`
	ShowAs          string        `json:"show_as,omitempty"`
	Private         bool          `json:"private,omitempty"`
	ReminderMinutes *int          `json:"reminder_minutes,omitempty"`
	Link            string        `json:"link,omitempty" jsonschema:"the event in its provider's own calendar"`
}

type mcpEventsOut struct {
	From     string     `json:"from"`
	To       string     `json:"to"`
	TimeZone string     `json:"time_zone"`
	Events   []mcpEvent `json:"events"`
}

type mcpRepeatIn struct {
	Frequency string `json:"frequency" jsonschema:"daily, weekly, monthly or yearly"`
	Interval  int    `json:"interval,omitempty" jsonschema:"every how many days, weeks, months or years; 1 when empty"`
	Until     string `json:"until,omitempty" jsonschema:"the last possible date, YYYY-MM-DD"`
	Count     int    `json:"count,omitempty" jsonschema:"how many dates, the first included; without until or count it never ends"`
}

type mcpCreateEventIn struct {
	CalendarID      string       `json:"calendar_id" jsonschema:"a writable calendar from list_calendars"`
	Summary         string       `json:"summary"`
	Start           string       `json:"start" jsonschema:"YYYY-MM-DDTHH:MM in time_zone, or YYYY-MM-DD with all_day"`
	End             string       `json:"end" jsonschema:"YYYY-MM-DDTHH:MM in time_zone, or the last day, YYYY-MM-DD, with all_day"`
	AllDay          bool         `json:"all_day,omitempty"`
	TimeZone        string       `json:"time_zone,omitempty" jsonschema:"an IANA zone such as Europe/Rome; the user's time zone when empty"`
	Location        string       `json:"location,omitempty"`
	Description     string       `json:"description,omitempty"`
	Guests          []string     `json:"guests,omitempty" jsonschema:"addresses to invite, each 'Name <a@b.c>' or 'a@b.c'; Gofer sends them the invitation"`
	From            string       `json:"from,omitempty" jsonschema:"which of the account's addresses invites the guests (list_accounts); its main address when empty, and always on Google and Outlook calendars"`
	ReminderMinutes *int         `json:"reminder_minutes,omitempty" jsonschema:"minutes before the start; the calendar's own reminder when empty"`
	ShowAs          string       `json:"show_as,omitempty" jsonschema:"busy or free; tentative, oof and working_elsewhere on Outlook"`
	Private         *bool        `json:"private,omitempty"`
	Repeat          *mcpRepeatIn `json:"repeat,omitempty"`
	RequestID       string       `json:"request_id,omitempty" jsonschema:"a UUID; repeat it to retry the same event without making a second one"`
}

type mcpCreateEventOut struct {
	RequestID string         `json:"request_id" jsonschema:"pass it again to retry this event safely"`
	Result    map[string]any `json:"result"`
}

type mcpDeleteEventIn struct {
	EventID    string   `json:"event_id"`
	Series     bool     `json:"series,omitempty" jsonschema:"delete every date of a repeating event instead of this one"`
	Confirm    bool     `json:"confirm,omitempty" jsonschema:"must be true: guests are told it is cancelled, and it cannot be undone"`
	Recipients []string `json:"recipients,omitempty" jsonschema:"everyone told it is cancelled: the guests, of every date of a series; needed when there are guests, and the deletion is refused if they differ from the ones Gofer works out"`
}

type mcpRespondEventIn struct {
	EventID    string   `json:"event_id"`
	Response   string   `json:"response" jsonschema:"accepted, tentative or declined"`
	Series     bool     `json:"series,omitempty" jsonschema:"answer for every date of a repeating invitation instead of this one"`
	Recipients []string `json:"recipients,omitempty" jsonschema:"who the answer goes to: the organizer, as read_event shows them; needed when the answer changes, and refused if it differs from the organizer"`
}

// mcpEventSources are the user's selected calendars the token may reach, by
// ID: a calendar belongs to its account's own mailbox.
func (h *Handler) mcpEventSources(ctx context.Context, userID string) (map[string]storage.CalendarSource, error) {
	var sources []storage.CalendarSource
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		sources, err = db.ListSelectedCalendarSources(ctx, userID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("load calendars: %w", err)
	}
	allowed := make(map[string]storage.CalendarSource, len(sources))
	for _, source := range sources {
		if mcpPolicy(ctx).Allows(mcpOwnMailboxKey(source.AccountID)) {
			allowed[source.ID] = source
		}
	}
	return allowed, nil
}

var errMCPNoEvent = errors.New("no such event: find its ID with list_events")

// mcpCalendarEvent is one event the token may reach. Another user's event,
// or one on a calendar the token can't reach, reads as not found.
func (h *Handler) mcpCalendarEvent(ctx context.Context, userID, eventID string) (storage.CalendarEvent, storage.CalendarSource, error) {
	var event storage.CalendarEvent
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		event, err = db.GetCalendarEvent(ctx, userID, strings.TrimSpace(eventID))
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return event, storage.CalendarSource{}, errMCPNoEvent
	}
	if err != nil {
		return event, storage.CalendarSource{}, fmt.Errorf("load event: %w", err)
	}
	sources, err := h.mcpEventSources(ctx, userID)
	if err != nil {
		return event, storage.CalendarSource{}, err
	}
	source, ok := sources[event.SourceID]
	if !ok {
		return storage.CalendarEvent{}, source, errMCPNoEvent
	}
	return event, source, nil
}

// mcpUserLocation is the time zone the user's calendar shows.
func (h *Handler) mcpUserLocation(ctx context.Context, userID string) (*time.Location, error) {
	var settings map[string]string
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		settings = db.GetUISettings(ctx, userID)
		return nil
	})
	return viewsCalendarLocation(settings), err
}

func mcpEventFrom(event storage.CalendarEvent, source storage.CalendarSource, location *time.Location) mcpEvent {
	out := mcpEvent{ID: event.ID, CalendarID: event.SourceID, AccountID: source.AccountID, Calendar: event.SourceName,
		Summary: event.Summary, Location: event.Location, AllDay: event.AllDay, TimeZone: event.StartTimeZone,
		Status: event.Status, MyResponse: event.ResponseStatus, Recurring: calendarEventIsSeries(event)}
	if out.MyResponse == "" {
		out.MyResponse = calendarCachedCalDAVResponse(event)
	}
	if event.AllDay {
		out.Start, out.End = event.StartDate, event.EndDate
		// Stored all-day ends are exclusive; people say the last day.
		if end, err := time.Parse("2006-01-02", event.EndDate); err == nil {
			out.End = end.AddDate(0, 0, -1).Format("2006-01-02")
		}
		return out
	}
	if event.StartAt != nil {
		out.Start = event.StartAt.In(location).Format(time.RFC3339)
	}
	if event.EndAt != nil {
		out.End = event.EndAt.In(location).Format(time.RFC3339)
	}
	return out
}

func mcpEventDetails(ctx context.Context, event storage.CalendarEvent, source storage.CalendarSource, location *time.Location) mcpEvent {
	out := mcpEventFrom(event, source, location)
	details := calendarEventDetails(ctx, event)
	out.Description, out.JoinURL, out.ShowAs, out.Private = details.Description, details.JoinURL, event.ShowAs, event.Private
	out.ReminderMinutes, out.Link = event.ReminderMinutes, event.HTMLLink
	if details.Organizer.Email != "" || details.Organizer.Name != "" {
		out.Organizer = &mcpAddress{Name: details.Organizer.Name, Email: details.Organizer.Email}
	}
	for _, a := range details.Attendees {
		out.Attendees = append(out.Attendees, mcpAttendee{Name: a.Name, Email: a.Email, Response: a.ResponseStatus, Optional: a.Optional})
	}
	return out
}

// mcpEventWindow turns a from/to pair of days into the instants they cover
// in location: from's midnight to the midnight after to.
func mcpEventWindow(from, to string, location *time.Location) (time.Time, time.Time, error) {
	start := time.Now().In(location)
	start = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, location)
	if from != "" {
		day, err := time.ParseInLocation("2006-01-02", from, location)
		if err != nil {
			return start, start, errors.New("from must be a day, YYYY-MM-DD")
		}
		start = day
	}
	last := start.AddDate(0, 0, 6)
	if to != "" {
		day, err := time.ParseInLocation("2006-01-02", to, location)
		if err != nil {
			return start, start, errors.New("to must be a day, YYYY-MM-DD")
		}
		last = day
	}
	end := last.AddDate(0, 0, 1)
	if !end.After(start) {
		return start, end, errors.New("to must be on or after from")
	}
	if end.After(start.AddDate(0, 0, mcpEventsMostDays)) {
		return start, end, fmt.Errorf("ask for at most %d days at once", mcpEventsMostDays)
	}
	return start, end, nil
}

// mcpSplitWhen splits a start or end into the form's date and time fields.
func mcpSplitWhen(value string, allDay bool) (string, string, error) {
	value = strings.TrimSpace(value)
	if allDay {
		if _, err := time.Parse("2006-01-02", value); err != nil {
			return "", "", fmt.Errorf("%q is not a day, YYYY-MM-DD", value)
		}
		return value, "", nil
	}
	at, err := time.Parse("2006-01-02T15:04", value)
	if err != nil {
		return "", "", fmt.Errorf("%q is not a time, YYYY-MM-DDTHH:MM", value)
	}
	return at.Format("2006-01-02"), at.Format("15:04"), nil
}

// mcpEventForm is the New event form's fields for in.
func mcpEventForm(in mcpCreateEventIn, defaultZone *time.Location) (url.Values, error) {
	form := url.Values{"request_id": {in.RequestID}, "source_id": {in.CalendarID}, "summary": {in.Summary},
		"description": {in.Description}, "location": {in.Location}}
	zone := strings.TrimSpace(in.TimeZone)
	if zone == "" {
		zone = defaultZone.String()
	}
	if zone == "Local" {
		return nil, errors.New("pass time_zone, for example Europe/Rome: the user has not chosen one")
	}
	form.Set("timezone", zone)
	startDate, startTime, err := mcpSplitWhen(in.Start, in.AllDay)
	if err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}
	endDate, endTime, err := mcpSplitWhen(in.End, in.AllDay)
	if err != nil {
		return nil, fmt.Errorf("end: %w", err)
	}
	form.Set("start_date", startDate)
	form.Set("end_date", endDate)
	if in.AllDay {
		form.Set("all_day", "true")
	} else {
		form.Set("start_time", startTime)
		form.Set("end_time", endTime)
	}
	if len(in.Guests) > 0 {
		form.Set("guests", strings.Join(in.Guests, ", "))
	}
	if in.From != "" {
		form.Set("from", in.From)
	}
	if in.ReminderMinutes != nil {
		form.Set("reminder", strconv.Itoa(*in.ReminderMinutes))
	}
	if in.ShowAs != "" {
		form.Set("show_as", in.ShowAs)
	}
	if in.Private != nil {
		form.Set("private", strconv.FormatBool(*in.Private))
	}
	if r := in.Repeat; r != nil {
		interval := r.Interval
		if interval == 0 {
			interval = 1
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
	return form, nil
}

// mcpSeriesResponseVersion is the version a series is answered at: the one
// its provider holds now. In managed mode the calendar is the user's own, so
// the managed invitation form's read runs.
func (h *Handler) mcpSeriesResponseVersion(ctx context.Context, userID string, event storage.CalendarEvent) (string, error) {
	var target calendarResponseTarget
	var err error
	if h.userStorage != nil {
		target, err = h.userSeriesResponse(ctx, userID, event.ID)
	} else {
		source, accessErr := h.calendarResponseAccess(ctx, event)
		if accessErr != nil {
			return "", errors.New("this calendar can't answer invitations: check the account's calendar access")
		}
		target, err = h.readCalendarResponse(ctx, source, event, "series")
	}
	if err != nil {
		return "", fmt.Errorf("read the series: %w", err)
	}
	return target.Event.ETag, nil
}

// mcpSeriesDeleteVersion is mcpSeriesResponseVersion for deleting a series: a
// date changed on its own has another version than its series. It reads the
// series as the web app's confirmation does.
func (h *Handler) mcpSeriesDeleteVersion(ctx context.Context, userID string, event storage.CalendarEvent) (string, error) {
	var series storage.CalendarEvent
	var err error
	if h.userStorage != nil {
		series, err = h.userSeriesDeletion(ctx, userID, event.ID)
	} else {
		source, reason, accessErr := h.calendarEventDeleteAccess(ctx, event)
		if accessErr != nil {
			return "", errors.New("could not verify the calendar: try again")
		}
		if reason != "" {
			return "", errors.New(reason)
		}
		series, err = h.readCalendarProviderSeries(ctx, source, event, true)
	}
	if err != nil {
		return "", errors.New("read the series: " + calendarDeleteReason(err.Error()))
	}
	return series.ETag, nil
}

// mcpEventScope is how the web app names the dates a change of event reaches:
// none for a single event, occurrence for one date of a series, series for
// all of it. A series' own record has no single date to pick.
func mcpEventScope(event storage.CalendarEvent, series bool) string {
	switch {
	case !calendarEventIsSeries(event):
		return ""
	case series || event.SeriesRemoteID == "":
		return "series"
	default:
		return "occurrence"
	}
}

func (h *Handler) addMCPCalendarTools(server *mcp.Server) {
	reads := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)}
	writes := &mcp.ToolAnnotations{OpenWorldHint: boolPtr(true), DestructiveHint: boolPtr(false)}
	destructive := &mcp.ToolAnnotations{OpenWorldHint: boolPtr(true), DestructiveHint: boolPtr(true)}

	h.addMCPCalendarUpdateTool(server)

	mcp.AddTool(server, &mcp.Tool{Name: "list_events", Title: "List calendar events", Annotations: reads,
		Description: "The events on the user's calendars between two days, as Gofer last synced them."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpListEventsIn) (*mcp.CallToolResult, mcpEventsOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeCalendarRead)
			if err != nil {
				return nil, mcpEventsOut{}, err
			}
			location, err := h.mcpUserLocation(ctx, userID)
			if err != nil {
				return nil, mcpEventsOut{}, err
			}
			start, end, err := mcpEventWindow(in.From, in.To, location)
			if err != nil {
				return nil, mcpEventsOut{}, err
			}
			sources, err := h.mcpEventSources(ctx, userID)
			if err != nil {
				return nil, mcpEventsOut{}, err
			}
			if _, ok := sources[in.CalendarID]; in.CalendarID != "" && !ok {
				return nil, mcpEventsOut{}, errors.New("no such calendar: find its ID with list_calendars")
			}
			var events []storage.CalendarEvent
			err = h.withMCPStore(ctx, func(db *storage.DB) error {
				var err error
				events, err = db.ListCalendarEvents(ctx, userID, start, end)
				return err
			})
			if err != nil {
				return nil, mcpEventsOut{}, fmt.Errorf("load events: %w", err)
			}
			out := mcpEventsOut{From: start.Format("2006-01-02"), To: end.AddDate(0, 0, -1).Format("2006-01-02"), TimeZone: location.String(), Events: []mcpEvent{}}
			for _, event := range events {
				source, ok := sources[event.SourceID]
				if !ok || (in.CalendarID != "" && event.SourceID != in.CalendarID) {
					continue
				}
				out.Events = append(out.Events, mcpEventFrom(event, source, location))
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "read_event", Title: "Read an event", Annotations: reads,
		Description: "One event with its description, organizer, guests and their answers, and its meeting link."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpEventIn) (*mcp.CallToolResult, mcpEvent, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeCalendarRead)
			if err != nil {
				return nil, mcpEvent{}, err
			}
			event, source, err := h.mcpCalendarEvent(ctx, userID, in.EventID)
			if err != nil {
				return nil, mcpEvent{}, err
			}
			location, err := h.mcpUserLocation(ctx, userID)
			if err != nil {
				return nil, mcpEvent{}, err
			}
			return nil, mcpEventDetails(ctx, event, source, location), nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "create_event", Title: "Create an event", Annotations: writes, Meta: mcpRecipientFields("guests"),
		Description: "Add an event to a calendar, once or repeating. Guests get an invitation by email."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpCreateEventIn) (*mcp.CallToolResult, mcpCreateEventOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeCalendarManage)
			if err != nil {
				return nil, mcpCreateEventOut{}, err
			}
			// Only this tool takes a request ID from the client; the route
			// would refuse a malformed one without saying why.
			if in.RequestID == "" {
				in.RequestID = uuid.NewString()
			} else if id, err := uuid.Parse(in.RequestID); err == nil {
				in.RequestID = id.String()
			} else {
				return nil, mcpCreateEventOut{}, errors.New("request_id must be a UUID; omit it and one is made")
			}
			sources, err := h.mcpEventSources(ctx, userID)
			if err != nil {
				return nil, mcpCreateEventOut{}, err
			}
			source, ok := sources[in.CalendarID]
			if !ok {
				return nil, mcpCreateEventOut{}, errors.New("no such calendar: find its ID with list_calendars")
			}
			if in.From = mcpBareAddress(in.From); in.From != "" {
				identities, err := h.mcpAccountIdentities(ctx, userID, source.AccountID)
				if err != nil {
					return nil, mcpCreateEventOut{}, err
				}
				allows, err := h.mcpSenders(ctx, &models.Account{ID: source.AccountID, Identities: identities})
				if err != nil {
					return nil, mcpCreateEventOut{}, err
				}
				if !allows(in.From) {
					return nil, mcpCreateEventOut{}, fmt.Errorf("this token may not send as %s (see list_accounts)", in.From)
				}
			}
			location, err := h.mcpUserLocation(ctx, userID)
			if err != nil {
				return nil, mcpCreateEventOut{}, err
			}
			form, err := mcpEventForm(in, location)
			if err != nil {
				return nil, mcpCreateEventOut{}, err
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/calendar/events", Form: form})
			return nil, mcpCreateEventOut{RequestID: in.RequestID, Result: out}, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "delete_event", Title: "Delete an event", Annotations: destructive, Meta: mcpRecipientFields("recipients"),
		Description: "Delete an event, or every date of a repeating one with series. Guests are told it is cancelled. Needs confirm: true."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpDeleteEventIn) (*mcp.CallToolResult, mcpChangeOut, error) {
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
			if !in.Confirm {
				return nil, mcpChangeOut{}, errors.New("deleting an event cannot be undone and cancels it for its guests: ask the user, then call again with confirm: true")
			}
			query := url.Values{"version": {event.ETag}}
			if scope := mcpEventScope(event, in.Series); scope != "" {
				query.Set("scope", scope)
				if scope == "series" {
					version, err := h.mcpSeriesDeleteVersion(ctx, userID, event)
					if err != nil {
						return nil, mcpChangeOut{}, err
					}
					query.Set("version", version)
					query.Set("series_id", calendarSeriesID(event))
				}
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Method: "DELETE", Path: "/api/calendar/events/{id}?" + query.Encode(), PathValues: map[string]string{"id": event.ID}})
			return nil, mcpChangeOut{Result: out}, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "respond_to_event", Title: "Answer an invitation", Annotations: writes, Meta: mcpRecipientFields("recipients"),
		Description: "Accept, tentatively accept or decline an invitation on the user's calendar; the organizer is told."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpRespondEventIn) (*mcp.CallToolResult, mcpChangeOut, error) {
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
			scope := mcpEventScope(event, in.Series)
			version := event.ETag
			switch scope {
			case "":
				scope = "event"
			case "series":
				if version, err = h.mcpSeriesResponseVersion(ctx, userID, event); err != nil {
					return nil, mcpChangeOut{}, err
				}
			}
			form := url.Values{"scope": {scope}, "response": {in.Response}, "version": {version}}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/calendar/events/{id}/response", PathValues: map[string]string{"id": event.ID}, Form: form})
			return nil, mcpChangeOut{Result: out}, err
		})
}
