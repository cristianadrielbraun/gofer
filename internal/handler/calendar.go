package handler

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"net/http"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

func (h *Handler) handleCalendar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	h.renderMailboxView(w, r, &ctx, func(local *Handler) (templ.Component, error) {
		userID := local.userID(ctx)
		uiSettings := local.db.GetUISettings(ctx, userID)
		accounts, _ := local.db.GetAccounts(ctx, userID)
		h.markCalendarFullAccess(ctx, userID, accounts)
		month := calendarDataFromRequest(r, uiSettings)
		sources, sourceErr := local.db.ListSelectedCalendarSources(ctx, userID)
		if sourceErr != nil {
			month.SyncError = true
			month.SyncMessage = i18n.T(r.Context(), "server.msg.could_not_load_configured_calendars")
		} else {
			applyCalendarSyncSummary(r.Context(), &month, sources)
			windowStart, windowEnd := calendarVisibleWindow(month)
			if r.URL.Query().Get("cache") != "1" {
				for _, source := range sources {
					if calendarSourceNeedsRefresh(source, windowStart, windowEnd, time.Now(), local.calendarSyncInterval(ctx, userID)) {
						month.AutoSync = true
						break
					}
				}
			}
		}
		windowStart, windowEnd := calendarVisibleWindow(month)
		if events, eventsErr := local.db.ListCalendarEvents(ctx, userID, windowStart, windowEnd); eventsErr != nil {
			month.SyncError = true
			month.SyncMessage = serverText(r.Context(), "Calendar cache failed: "+eventsErr.Error())
		} else {
			month.Events = calendarViewEvents(r.Context(), events, sources)
		}

		if r.Header.Get("HX-Request") == "true" {
			switch r.Header.Get("HX-Target") {
			case "main-content":
				return views.CalendarPage(month, uiSettings), nil
			case "calendar-main":
				return views.CalendarMainPartial(month), nil
			case "mail-calendar-sidebar-content":
				return views.MailCalendarSidebarContent(month), nil
			case "mail-list":
				return views.CalendarAppPartial(accounts, month, uiSettings), nil
			case "app-shell":
				return views.CalendarShell(accounts, month, uiSettings), nil
			}
		}
		return views.CalendarLayout(accounts, month, uiSettings), nil
	})
}

func (h *Handler) handleCalendarSync(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID := h.userID(ctx)
	uiSettings := h.db.GetUISettings(ctx, userID)
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_calendar_refresh_request"), http.StatusBadRequest)
		return
	}
	values := r.URL.Query()
	for _, field := range []struct{ name, layout string }{{"month", "2006-01"}, {"date", "2006-01-02"}} {
		if value := strings.TrimSpace(r.FormValue(field.name)); value != "" {
			if _, err := time.Parse(field.layout, value); err != nil {
				http.Error(w, i18n.T(r.Context(), "server.error.invalid_calendar_"+field.name), http.StatusBadRequest)
				return
			}
			values.Set(field.name, value)
		}
	}
	if value := strings.TrimSpace(r.FormValue("view")); value != "" {
		if !views.CalendarViewKnown(value) {
			http.Error(w, i18n.T(r.Context(), "server.error.invalid_calendar_view"), http.StatusBadRequest)
			return
		}
		values.Set("view", value)
	}
	r.URL.RawQuery = values.Encode()
	month := calendarDataFromRequest(r, uiSettings)
	windowStart, windowEnd := calendarVisibleWindow(month)
	accountID := strings.TrimSpace(r.FormValue("account_id"))
	h.refreshCalendarLists(ctx, userID, accountID)
	synced, syncErr := h.syncCalendarScopedWindow(ctx, userID, windowStart, windowEnd, "", accountID)
	if errors.Is(syncErr, errCalendarAccountNotConfigured) {
		http.Error(w, serverText(r.Context(), syncErr.Error()), http.StatusNotFound)
		return
	}
	sources, sourceErr := h.db.ListSelectedCalendarSources(ctx, userID)
	applyCalendarSyncSummary(r.Context(), &month, sources)
	if syncErr == nil {
		syncErr = sourceErr
	}
	if syncErr != nil {
		month.SyncError = true
		month.SyncMessage = calendarRefreshFailureText(r.Context(), syncErr)
	} else if month.HasSources {
		month.SyncMessage = i18n.N(r.Context(), "server.calendar.synced", synced, "count", i18n.Number(r.Context(), synced), "time", i18n.Dates(r.Context()).Time(time.Now().In(month.Month.Location())))
	}
	if events, err := h.db.ListCalendarEvents(ctx, userID, windowStart, windowEnd); err != nil {
		month.SyncError = true
		month.SyncMessage = i18n.T(r.Context(), "server.msg.could_not_load_cached_calendar_events")
	} else {
		month.Events = calendarViewEvents(r.Context(), events, sources)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if month.SyncError {
		w.Header().Set("X-Gofer-Status", "error")
	}
	// The calendar sidebar in Mail syncs the month it shows and takes its own
	// view of the result.
	page := views.CalendarPage(month, uiSettings)
	if r.Header.Get("HX-Target") == "mail-calendar-sidebar-content" {
		page = views.MailCalendarSidebarContent(month)
	}
	if err := page.Render(ctx, w); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_calendar_refresh"), http.StatusInternalServerError)
	}
}

func calendarVisibleWindow(month views.CalendarMonthData) (time.Time, time.Time) {
	first := month.Weeks[0].Days[0].Date
	lastWeek := month.Weeks[len(month.Weeks)-1]
	last := lastWeek.Days[len(lastWeek.Days)-1].Date
	return first, last.AddDate(0, 0, 1)
}

func calendarSourceNeedsRefresh(source storage.CalendarSource, start, end, now time.Time, interval time.Duration) bool {
	if source.SyncPaused {
		return false
	}
	if source.SyncState == "syncing" {
		// A different period still needs a read after the active window finishes.
		return source.WindowStart == nil || source.WindowEnd == nil || source.WindowStart.After(start) || source.WindowEnd.Before(end)
	}
	if source.SyncState == "failed" && source.NextAttemptAt != nil && source.NextAttemptAt.After(now) {
		return false
	}
	return source.LastSuccessAt == nil || source.WindowStart == nil || source.WindowEnd == nil ||
		source.WindowStart.After(start) || source.WindowEnd.Before(end) || now.Sub(*source.LastSuccessAt) >= interval
}

// applyCalendarSyncSummary sums up how the calendars' sync is doing. Those of
// paused accounts are left out, as their last sync only grows older, unless
// all of them are paused.
func applyCalendarSyncSummary(ctx context.Context, month *views.CalendarMonthData, sources []storage.CalendarSource) {
	month.HasSources = len(sources) > 0
	month.AllSourcesHidden = calendarSourcesAllHidden(sources)
	syncing := make([]storage.CalendarSource, 0, len(sources))
	for _, source := range sources {
		if !source.SyncPaused {
			syncing = append(syncing, source)
		}
	}
	if month.SyncPaused = month.HasSources && len(syncing) == 0; !month.SyncPaused {
		sources = syncing
	}
	failed := 0
	statuses := make([]map[string]any, 0, len(sources))
	for _, source := range sources {
		statuses = append(statuses, calendarSyncPayload(source, false, true))
		if source.SyncState == "syncing" {
			month.Syncing = true
		}
		// A paused sync isn't one that needs attention.
		if source.SyncState == "failed" && !month.SyncPaused {
			failed++
		}
		if source.LastSuccessAt == nil {
			month.PendingSources++
		} else if month.LastSyncedAt == nil || source.LastSuccessAt.Before(*month.LastSyncedAt) {
			month.LastSyncedAt = source.LastSuccessAt
		}
	}
	if encoded, err := json.Marshal(statuses); err == nil {
		month.SyncSourcesJSON = string(encoded)
	}
	if failed > 0 {
		month.SyncError = true
		month.SyncMessage = i18n.N(ctx, "server.calendar.refresh_failed_count", failed, "count", i18n.Number(ctx, failed))
	}
}

func calendarViewEvents(ctx context.Context, events []storage.CalendarEvent, sources []storage.CalendarSource) []views.CalendarEvent {
	byID := make(map[string]storage.CalendarSource, len(sources))
	for _, source := range sources {
		byID[source.ID] = source
	}
	result := make([]views.CalendarEvent, 0, len(events))
	for _, event := range events {
		view := calendarViewEvent(ctx, event)
		if source, ok := byID[event.SourceID]; ok {
			view.Movable, view.Occurrence = calendarEventMovable(event, source), event.SeriesRemoteID != ""
		}
		result = append(result, view)
	}
	return result
}

// calendarEventMovable reports whether the editor would open this event, or
// this date of a series, so it can be dragged to a new time. Write access
// and the provider's own checks are still verified when it is saved.
func calendarEventMovable(event storage.CalendarEvent, source storage.CalendarSource) bool {
	if calendarEventEditRestriction(event) != "" {
		return false
	}
	if event.SeriesRemoteID != "" {
		return calendarEventMutationRestriction(event, source, true) == "" && calendarOccurrenceExistingRestriction(event) == nil
	}
	return !calendarEventIsSeries(event) && calendarEventMutationRestriction(event, source, false) == ""
}

func calendarSourcesAllHidden(sources []storage.CalendarSource) bool {
	if len(sources) == 0 {
		return false
	}
	for _, source := range sources {
		if !source.IsHidden {
			return false
		}
	}
	return true
}

func calendarViewEvent(ctx context.Context, event storage.CalendarEvent) views.CalendarEvent {
	response := event.ResponseStatus
	if response == "" && storage.CalendarSourceMailServer(event.SourceProvider) {
		response = calendarCachedCalDAVResponse(event)
	}
	meeting, meetingLink := calendarMeetingLabel(ctx, event)
	return views.CalendarEvent{
		ID:             event.ID,
		SourceID:       event.SourceID,
		SourceHidden:   event.SourceHidden,
		SourceName:     event.SourceName,
		SourceColor:    event.SourceColor,
		Summary:        event.Summary,
		Location:       event.Location,
		Meeting:        meeting,
		MeetingLink:    meetingLink,
		Status:         event.Status,
		ResponseStatus: response,
		AllDay:         event.AllDay,
		StartDate:      event.StartDate,
		EndDate:        event.EndDate,
		StartAt:        event.StartAt,
		EndAt:          event.EndAt,
	}
}

// CalDAV sync retains per-attendee PARTSTAT, rather than a provider "self"
// flag. For display only, match the linked mailbox or its invited identity
// exactly; never use another guest's reply or guess based on the number of
// attendees. Response actions continue to verify identity and version with the
// server independently.
func calendarCachedCalDAVResponse(event storage.CalendarEvent) string {
	address := func(value string) string {
		value = strings.TrimSpace(value)
		if !strings.HasPrefix(strings.ToLower(value), "mailto:") {
			value = "mailto:" + value
		}
		return calendarReplyAddress(value)
	}
	self, organizer := address(cmp.Or(event.InvitedIdentity, event.AccountEmail)), address(event.OrganizerEmail)
	if self == "" || organizer == "" {
		return ""
	}
	if event.OrganizerIsIdentity || strings.EqualFold(self, organizer) {
		return "organizer"
	}
	var attendees []struct{ Email, Status string }
	if json.Unmarshal([]byte(event.AttendeesJSON), &attendees) != nil {
		return ""
	}
	count, response := 0, ""
	for _, attendee := range attendees {
		if !strings.EqualFold(address(attendee.Email), self) {
			continue
		}
		count++
		switch strings.ToUpper(strings.TrimSpace(attendee.Status)) {
		case "", "NEEDS-ACTION":
			response = "needsAction"
		case "ACCEPTED", "TENTATIVE", "DECLINED":
			response = strings.ToLower(strings.TrimSpace(attendee.Status))
		}
	}
	if count != 1 {
		return ""
	}
	return response
}

func calendarMonthFromRequest(r *http.Request, uiSettings map[string]string) time.Time {
	location := viewsCalendarLocation(uiSettings)
	if value := strings.TrimSpace(r.URL.Query().Get("date")); value != "" {
		if date, err := time.ParseInLocation("2006-01-02", value, location); err == nil {
			return date
		}
	}
	if value := strings.TrimSpace(r.URL.Query().Get("month")); value != "" {
		if month, err := time.ParseInLocation("2006-01", value, location); err == nil {
			return month
		}
	}
	return time.Now().In(location)
}

func calendarDataFromRequest(r *http.Request, uiSettings map[string]string) views.CalendarMonthData {
	at := calendarMonthFromRequest(r, uiSettings)
	return views.NewCalendarData(calendarViewFromRequest(r, uiSettings), at, i18n.ParseWeekStart(uiSettings[i18n.WeekStartSettingKey]))
}

// A link to a month or date names its view. Plain /calendar opens the view
// last chosen.
func calendarViewFromRequest(r *http.Request, uiSettings map[string]string) string {
	query := r.URL.Query()
	if query.Has("view") || query.Has("month") || query.Has("date") {
		return query.Get("view")
	}
	return uiSettings["calendar_view"]
}

func viewsCalendarLocation(uiSettings map[string]string) *time.Location {
	timezone := strings.TrimSpace(uiSettings["timezone"])
	if timezone != "" && timezone != "local" {
		if location, err := time.LoadLocation(timezone); err == nil {
			return location
		}
	}
	return time.Local
}

// calendarMeetingLabel names the online meeting service or server an event
// uses, or is "" without one Gofer knows. link is the meeting's link when
// the event's location holds it, as it's written there, and "" otherwise.
func calendarMeetingLabel(ctx context.Context, event storage.CalendarEvent) (name, link string) {
	if service, ok := calendar.MeetingServiceOf(ctx, calendar.MeetingJoinURL(string(calendarOutlookCachedMeetingJSON(event)))); ok {
		return service.Name, ""
	}
	link = calendar.JitsiLinkIn(ctx, event.Location)
	service, _ := calendar.MeetingServiceOf(ctx, link)
	return service.Name, link
}
