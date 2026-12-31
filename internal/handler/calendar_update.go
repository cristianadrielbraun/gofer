package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
	"github.com/google/uuid"
)

func calendarStoredEditRestriction(event storage.CalendarEvent) string {
	if reason := calendarEventTypeRestriction(event.EventType); reason != "" {
		return reason
	}
	if calendarStoredEditableOnline(event) {
		event.OnlineMeetingJSON = "{}"
	}
	if reason := calendarUpdateRestriction(calendar.RemoteEvent{
		Status: event.Status, Deleted: event.IsDeleted, SeriesRemoteID: event.SeriesRemoteID,
		Recurrence: json.RawMessage(event.RecurrenceJSON), Attendees: json.RawMessage(event.AttendeesJSON),
		OnlineMeeting:  json.RawMessage(event.OnlineMeetingJSON),
		ResponseStatus: calendarStoredOrganizerStatus(event),
	}); reason != "" {
		return reason
	}
	if strings.TrimSpace(event.ETag) == "" {
		return "Refresh this calendar before editing: the event's version is not available."
	}
	return ""
}

func calendarEventEditRestriction(event storage.CalendarEvent) string {
	if calendarStoredEditableOnline(event) && !calendarCachedOrganizer(event) {
		return "Only the organizer can edit an online meeting."
	}
	return ""
}

func (h *Handler) calendarEventEditAccess(ctx context.Context, event storage.CalendarEvent) (storage.CalendarSource, string, error) {
	if reason := calendarEventEditRestriction(event); reason != "" {
		return storage.CalendarSource{}, reason, nil
	}
	return h.calendarEventMutationAccess(ctx, event, h.calendarUpdateEvent != nil, calendarEventIsSeries(event))
}

func calendarEventMutationRestriction(event storage.CalendarEvent, source storage.CalendarSource, series bool) string {
	if series {
		// Occurrences do not carry the master's version or repeat rule. Both are
		// fetched and verified before opening the editor and before writing.
		event.SeriesRemoteID, event.RecurrenceJSON, event.ETag = "", "[]", `"master-read-required"`
	}
	if !calendarSourceWritable(source) {
		return "This calendar is read-only."
	}
	if reason := calendarStoredEditRestriction(event); reason != "" {
		return reason
	}
	if source.Provider != providers.ProviderOutlook && !calendarUpdateValidETag(event.ETag, false) {
		return "This provider must supply a strong event version before safe editing is available."
	}
	if storage.CalendarSourceMailServer(source.Provider) && (event.OrganizerName != "" || event.OrganizerEmail != "") && !calendarCachedOrganizer(event) {
		return "Invitations cannot be edited in Gofer yet."
	}
	return ""
}

func (h *Handler) calendarEventMutationAccess(ctx context.Context, event storage.CalendarEvent, injectedWriter bool, seriesScope ...bool) (storage.CalendarSource, string, error) {
	series := len(seriesScope) == 1 && seriesScope[0]
	sources, err := h.db.ListSelectedCalendarSources(ctx, event.UserID)
	if err != nil {
		return storage.CalendarSource{}, "", err
	}
	for _, source := range sources {
		if source.ID != event.SourceID {
			continue
		}
		if reason := calendarEventMutationRestriction(event, source, series); reason != "" {
			return source, reason, nil
		}
		if !injectedWriter && !h.calendarWriteAuthorized(ctx, source) {
			return source, i18n.T(ctx, "server.msg.reconnect_this_account_from_accounts_to_grant"), nil
		}
		return source, "", nil
	}
	return storage.CalendarSource{}, "This calendar is no longer configured.", sql.ErrNoRows
}

func (h *Handler) handleEditCalendarEvent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	userID := h.userID(r.Context())
	event, err := h.db.GetCalendarEvent(r.Context(), userID, r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.could_not_load_this_event"), http.StatusInternalServerError)
		return
	}
	source, reason, err := h.calendarEventEditAccess(r.Context(), event)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.could_not_verify_the_calendar"), http.StatusConflict)
		return
	}
	if reason != "" {
		http.Error(w, serverText(r.Context(), reason), http.StatusForbidden)
		return
	}
	scopes := r.URL.Query()["scope"]
	occurrence := len(scopes) == 1 && scopes[0] == "occurrence"
	series := calendarEventIsSeries(event) && len(scopes) == 1 && scopes[0] == "series"
	if (len(scopes) != 0 && !series && !occurrence) || (occurrence && event.SeriesRemoteID == "") || (calendarEventIsSeries(event) && !series && !occurrence) {
		http.Error(w, i18n.T(r.Context(), "server.error.choose_this_event_or_entire_series_to"), http.StatusBadRequest)
		return
	}
	if occurrence {
		if err := calendarOccurrenceExistingRestriction(event); err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusConflict)
			return
		}
		if calendarOccurrenceNeedsSeriesZone(event, source) {
			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			if master, err := h.readCalendarProviderSeries(ctx, source, event); err == nil {
				calendarOccurrenceUseSeriesZone(&event, master)
			}
			cancel()
		}
	}
	var repeat *calendar.RecurrenceDraft
	if series {
		if r.URL.Query().Get("scope") != "series" {
			http.Error(w, i18n.T(r.Context(), "server.error.choose_edit_series_to_change_all_occurrences"), http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		event, err = h.readCalendarProviderSeries(ctx, source, event)
		if err != nil {
			message := "Could not load the series. Refresh the calendar and try again."
			if errors.Is(err, errCalendarUpdateUnsupported) {
				message = err.Error()
			}
			http.Error(w, serverText(r.Context(), message), http.StatusConflict)
			return
		}
		draft, _ := calendarSeriesDraft(calendar.RemoteEvent{AllDay: event.AllDay, StartDate: event.StartDate, EndDate: event.EndDate, StartAt: event.StartAt, EndAt: event.EndAt, StartTimeZone: event.StartTimeZone, Recurrence: json.RawMessage(event.RecurrenceJSON)})
		repeat = draft.Recurrence
	}
	accounts, err := h.db.GetAccounts(r.Context(), userID)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.could_not_load_the_calendar_account"), http.StatusInternalServerError)
		return
	}
	accountName := ""
	var own []models.Account
	for _, account := range accounts {
		if account.ID == source.AccountID {
			own = append(own, account)
			accountName = account.Name
			if accountName == "" {
				accountName = account.Email
			}
		}
	}
	location := viewsCalendarLocation(h.db.GetUISettings(r.Context(), userID))
	data, err := calendarEditData(event, source, accountName, location, series, occurrence, repeat)
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusConflict)
		return
	}
	data.Senders = calendarFormSenders(data.Sources, own)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.CalendarCreateDialog(data).Render(r.Context(), w); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.could_not_open_the_event_editor"), http.StatusInternalServerError)
	}
}

func calendarEditData(event storage.CalendarEvent, source storage.CalendarSource, accountName string, location *time.Location, series, occurrence bool, repeat *calendar.RecurrenceDraft) (views.CalendarCreateData, error) {
	// A single event in UTC opens in the user's own zone: its times stay the
	// same, and saving keeps the zone it is shown in. A series keeps its zone,
	// which decides its times across daylight-saving changes.
	if zone, err := time.LoadLocation(event.StartTimeZone); err == nil && event.StartTimeZone != "" && event.StartTimeZone != "Local" && (series || occurrence || !calendarZoneIsUTC(zone)) {
		// A zone that keeps the same clocks as the user's, such as Budapest for
		// someone in Prague, is shown as the user's own.
		if location.String() == "Local" || !calendarZonesMatch(zone, location) {
			location = zone
		}
	}
	if location.String() == "Local" {
		location = time.UTC
	}
	data := views.CalendarCreateData{
		EditSeries: series, EditOccurrence: occurrence, Recurrence: repeat,
		EventID: event.ID, Version: event.ETag, RequestID: uuid.NewString(), SourceID: source.ID,
		Sources: []views.CalendarCreateSource{{ID: source.ID, AccountID: source.AccountID, Name: source.Name, AccountName: accountName, Writable: true, Authorized: true, Provider: source.Provider}},
		Summary: event.Summary, Description: calendarDescriptionText(event.Description), DescriptionHTML: calendar.DescriptionHTML(event.Description), Location: event.Location,
		AllDay: event.AllDay, TimeZone: location.String(), StartTime: "09:00", EndTime: "10:00",
	}
	data.Guests, data.Organizer = calendarMeetingGuestText(event), event.OrganizerEmail
	data.Reminder = "none"
	data.ShowAs = event.ShowAs
	data.Private = event.Private
	if event.ReminderMinutes != nil {
		data.Reminder = strconv.Itoa(*event.ReminderMinutes)
	}
	if calendarStoredOutlookOnline(event) {
		data.TeamsState = "other-online"
		if calendarOutlookTeamsJSON(calendarOutlookCachedMeetingJSON(event)) {
			data.TeamsState = "existing"
			// Microsoft can't turn Teams off, so the organizer may replace the
			// meeting with a copy: the dialog creates it, then sends this delete.
			if !occurrence && calendarCachedOrganizer(event) {
				values := url.Values{"version": {event.ETag}}
				if series {
					values.Set("scope", "series")
					values.Set("series_id", event.RemoteID)
				}
				data.TeamsReplaceDelete = values.Encode()
			}
		}
	} else if calendarStoredGoogleMeet(event) {
		data.TeamsState = "existing"
		data.MeetingJoinURL = calendar.MeetingJoinURL(event.OnlineMeetingJSON)
	} else if occurrence && source.Provider == providers.ProviderOutlook {
		data.TeamsState = "recurring"
	}
	if event.AllDay {
		end, err := time.Parse("2006-01-02", event.EndDate)
		if err != nil {
			return views.CalendarCreateData{}, fmt.Errorf("This event's dates are unavailable. Refresh the calendar.")
		}
		data.Date, data.EndDate = event.StartDate, end.AddDate(0, 0, -1).Format("2006-01-02")
	} else if event.StartAt != nil && event.EndAt != nil {
		start, end := event.StartAt.In(location), event.EndAt.In(location)
		data.Date, data.EndDate = start.Format("2006-01-02"), end.Format("2006-01-02")
		data.StartTime, data.EndTime = start.Format("15:04"), end.Format("15:04")
	} else {
		return views.CalendarCreateData{}, fmt.Errorf("This event's times are unavailable. Refresh the calendar.")
	}
	return data, nil
}

func parseCalendarUpdateDraft(r *http.Request) (calendar.EventDraft, string, error) {
	if err := r.ParseForm(); err != nil {
		return calendar.EventDraft{}, "", fmt.Errorf("event details could not be read")
	}
	versions := r.PostForm["version"]
	if len(versions) != 1 || strings.TrimSpace(versions[0]) == "" || len(versions[0]) > 2048 {
		return calendar.EventDraft{}, "", fmt.Errorf("event version is missing; reopen the event")
	}
	if scopes, exists := r.PostForm["edit_scope"]; exists && (len(scopes) != 1 || (scopes[0] != "series" && scopes[0] != "occurrence")) {
		return calendar.EventDraft{}, "", fmt.Errorf("choose a valid edit scope")
	}
	// Reuse creation validation without allowing its callers extra fields.
	copy := r.Clone(r.Context())
	copy.PostForm = make(url.Values, len(r.PostForm))
	for name, values := range r.PostForm {
		if name != "version" && name != "edit_scope" {
			copy.PostForm[name] = values
		}
	}
	copy.Form = copy.PostForm // Only body fields, never query-string overrides.
	draft, err := parseCalendarEventDraft(copy)
	return draft, versions[0], err
}

// errCalendarSeriesDatesReset asks the organizer to confirm a series change
// that can't keep the dates changed one by one; nothing was saved.
var errCalendarSeriesDatesReset = errors.New("Changing the time or repeat of this series resets the dates changed one by one: their own changes are discarded, removed dates come back, and guests get the whole series again.")

// calendarSeriesResetFailure asks the dialog to confirm, then save again.
func calendarSeriesResetFailure(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": serverText(r.Context(), errCalendarSeriesDatesReset.Error()), "confirm": "reset_series_dates", "uncertain": false, "conflict": false})
}

func calendarUpdateFailure(w http.ResponseWriter, r *http.Request, status int, message string, uncertain, conflict bool) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": serverText(r.Context(), message), "uncertain": uncertain, "conflict": conflict})
}

func (h *Handler) updateCalendarProviderEvent(ctx context.Context, source storage.CalendarSource, event storage.CalendarEvent, draft calendar.EventDraft, series bool, occurrenceScope ...bool) (calendar.RemoteEvent, error) {
	occurrence := calendarOccurrenceScope(occurrenceScope)
	if _, owned := ctx.Value(userCalendarProviderKey{}).(*userCalendarRequest); !owned && h.calendarUpdateEvent != nil {
		return h.calendarUpdateEvent(ctx, source, event, draft)
	}
	credentials := h.calendarUpdateCredentials(ctx, source)
	if credentials.err != nil {
		return calendar.RemoteEvent{}, calendarCreateAuthError{credentials.err}
	}
	ctx = withJMAPCalendarDAV(ctx, source, credentials)
	switch source.Provider {
	case providers.ProviderGmail:
		return updateGoogleCalendarEventScope(ctx, credentials.token, source.RemoteID, event, draft, series, occurrence)
	case providers.ProviderOutlook:
		return updateOutlookCalendarEventScope(ctx, credentials.token, source.RemoteID, event, draft, series, occurrence)
	default:
		if _, err := resolveCalDAVHref(credentials.baseURL, source.RemoteID); err != nil {
			return calendar.RemoteEvent{}, err
		}
		if occurrence {
			if len(draft.Guests) > 0 || event.OrganizerEmail != "" || calendarUpdateHasDetails(json.RawMessage(event.AttendeesJSON)) {
				return h.updateCalDAVMeetingOccurrence(ctx, source, credentials, event, &draft)
			}
			return updateCalDAVCalendarOccurrence(ctx, source, credentials.username, credentials.password, event, &draft)
		}
		if calendarCalDAVMeetingUpdate(event, draft) {
			return h.updateCalDAVMeeting(ctx, source, credentials, event, draft)
		}
		return updateCalDAVCalendarEventScope(ctx, source, credentials.username, credentials.password, event, draft, series)
	}
}

// calendarCalDAVMeetingUpdate reports whether a CalDAV edit goes through the
// meeting path, which confirms the organizer and guest list along with the
// editable fields.
func calendarCalDAVMeetingUpdate(event storage.CalendarEvent, draft calendar.EventDraft) bool {
	return len(draft.Guests) > 0 || event.OrganizerEmail != "" || calendarUpdateHasDetails(json.RawMessage(event.AttendeesJSON))
}

func (h *Handler) calendarUpdateCredentials(ctx context.Context, source storage.CalendarSource) calendarCredentials {
	if p, owned := ctx.Value(userCalendarProviderKey{}).(*userCalendarRequest); owned {
		credentials, err := p.credentialsForSource(ctx, h, source)
		credentials.err = err
		return credentials
	}
	credentials := calendarCredentials{}
	if (source.Provider == providers.ProviderGmail || source.Provider == providers.ProviderOutlook) && h.mailCredentials() == nil {
		credentials.err = fmt.Errorf("Calendar OAuth is not configured")
		return credentials
	}
	switch source.Provider {
	case providers.ProviderGmail:
		credentials.token, credentials.err = h.mailCredentials().GetGoogleCalendarWriteTokenForAccount(ctx, source.AccountID)
	case providers.ProviderOutlook:
		credentials.token, credentials.err = h.mailCredentials().GetMicrosoftGraphCalendarWriteTokenForAccount(ctx, source.AccountID)
	case storage.CalendarSourceProviderCalDAV, storage.CalendarSourceProviderJMAP:
		credentials = h.calendarCredentialsForSource(ctx, source.UserID, source)
	default:
		credentials.err = errCalendarUpdateUnsupported
	}
	return credentials
}

func (h *Handler) handleUpdateCalendarEvent(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 384<<10) // Bounded HTML + plain fallback, including URL-encoding overhead.
	draft, version, err := parseCalendarUpdateDraft(r)
	if err != nil {
		calendarUpdateFailure(w, r, http.StatusBadRequest, err.Error(), false, false)
		return
	}
	if draft.TeamsDraftID != "" {
		calendarUpdateFailure(w, r, 400, "Prepared Teams links can only be used for new events.", false, false)
		return
	}
	userID := h.userID(r.Context())
	event, err := h.db.GetCalendarEvent(r.Context(), userID, r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		calendarUpdateFailure(w, r, http.StatusNotFound, "This event is no longer available.", false, true)
		return
	}
	if err != nil {
		calendarUpdateFailure(w, r, http.StatusInternalServerError, "Could not load this event.", false, false)
		return
	}
	if draft.GoogleMeetMeeting && event.SourceProvider != providers.ProviderGmail {
		calendarUpdateFailure(w, r, 400, "Google Meet meetings require a supported Google calendar.", false, false)
		return
	}
	if draft.TeamsMeeting && event.SourceProvider != providers.ProviderOutlook {
		calendarUpdateFailure(w, r, 400, "Teams meetings require a supported Outlook calendar.", false, false)
		return
	}
	if r.PostForm.Get("source_id") != event.SourceID {
		calendarUpdateFailure(w, r, http.StatusBadRequest, "Editing cannot move an event to another calendar.", false, false)
		return
	}
	series := r.PostForm.Get("edit_scope") == "series"
	instance := r.PostForm.Get("edit_scope") == "occurrence"
	if (series || instance) != calendarEventIsSeries(event) || (series && draft.Recurrence == nil) || (instance && (event.SeriesRemoteID == "" || draft.Recurrence != nil)) {
		calendarUpdateFailure(w, r, http.StatusBadRequest, "Choose This event or Entire series. Only Entire series can change repeat settings.", false, false)
		return
	}
	// The shared source gate serializes writes with cache reconciliation. Finish
	// an accepted write even if the browser disconnects; a stale retry conflicts.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), calendarSourceTimeout)
	defer cancel()
	unlock, err := h.lockCalendarCreate(ctx, storage.CalendarSource{ID: event.SourceID, UserID: userID})
	if err != nil {
		calendarUpdateFailure(w, r, http.StatusServiceUnavailable, "Calendar is still refreshing. Try again.", false, false)
		return
	}
	defer unlock()
	event, err = h.db.GetCalendarEvent(ctx, userID, event.ID)
	if err != nil || (!series && event.ETag != version) || (series || instance) != calendarEventIsSeries(event) || (instance && event.SeriesRemoteID == "") {
		calendarUpdateFailure(w, r, http.StatusConflict, "This event changed. Refresh the calendar and reopen it before saving.", false, true)
		return
	}
	source, reason, err := h.calendarEventEditAccess(ctx, event)
	if err != nil || reason != "" {
		if reason == "" {
			reason = "The calendar configuration changed. Reopen the event."
		}
		calendarUpdateFailure(w, r, http.StatusForbidden, reason, false, false)
		return
	}
	if err := calendarSettleFrom(&draft, source, event.OrganizerEmail); err != nil {
		calendarUpdateFailure(w, r, http.StatusBadRequest, err.Error(), false, false)
		return
	}
	occurrence := event
	draft.OrganizerEmail, draft.OrganizerName = event.OrganizerEmail, event.OrganizerName
	if calendarCachedOrganizer(event) {
		event.ResponseStatus = "organizer"
	}
	if series {
		event, err = h.readCalendarProviderSeries(ctx, source, occurrence)
		if err != nil || event.ETag != version {
			message := "The series could not be loaded or has changed. Reopen it before saving."
			if errors.Is(err, errCalendarUpdateUnsupported) {
				message = err.Error()
			}
			calendarUpdateFailure(w, r, http.StatusConflict, message, false, true)
			return
		}
	}
	// Pickers show minutes; retain hidden seconds when the user did not change
	// that endpoint, instead of moving an imported appointment on a title edit.
	if !event.AllDay && !draft.AllDay {
		if event.StartAt != nil && event.StartAt.Truncate(time.Minute).Equal(*draft.StartAt) {
			draft.StartAt = event.StartAt
		}
		if event.EndAt != nil && event.EndAt.Truncate(time.Minute).Equal(*draft.EndAt) {
			draft.EndAt = event.EndAt
		}
	}
	if err := h.attachCalendarMeetDraft(ctx, source, &draft, "event:"+event.ID); err != nil {
		calendarUpdateFailure(w, r, 409, "The Google Meet link could not be loaded. Toggle Google Meet off and on to prepare it again.", false, false)
		return
	}
	remote, err := h.updateCalendarProviderEvent(ctx, source, event, draft, series, instance)
	if err != nil {
		var provider calendarCreateProviderError
		var preflight calendarDeletePreflightError
		var configuration calendarReplyConfigurationError
		switch {
		case errors.Is(err, errCalendarSeriesDatesReset):
			calendarSeriesResetFailure(w, r)
		case errors.As(err, &configuration):
			calendarUpdateFailure(w, r, http.StatusBadRequest, configuration.Error(), false, false)
		case errors.Is(err, errCalendarOccurrenceBoundary):
			calendarUpdateFailure(w, r, http.StatusBadRequest, err.Error(), false, false)
		case errors.Is(err, errCalendarUpdateConflict):
			calendarUpdateFailure(w, r, http.StatusConflict, "This event changed at the provider. Refresh the calendar and reopen it; your changes were not applied.", false, true)
		case errors.Is(err, errCalendarUpdateUnsupported):
			calendarUpdateFailure(w, r, http.StatusForbidden, err.Error()+" Refresh the calendar and reopen the event.", false, true)
		case errors.As(err, &provider) && (provider.Status == 404 || provider.Status == 410):
			calendarUpdateFailure(w, r, http.StatusConflict, "This event is no longer available at the provider. Refresh the calendar.", false, true)
		default:
			uncertain := !errors.As(err, &preflight) && calendarCreateUncertain(err)
			message := "Could not update the event. Check Calendar write access and try again."
			if uncertain {
				message = "The save could not be confirmed. Refresh the calendar and reopen the event to check before making further changes."
			}
			calendarUpdateFailure(w, r, http.StatusBadGateway, message, uncertain, false)
		}
		return
	}
	confirmed := remote
	if (source.Provider == providers.ProviderOutlook || (source.Provider == providers.ProviderGmail && calendarGoogleMeetJSON(remote.OnlineMeeting))) && calendarUpdateHasDetails(remote.OnlineMeeting) {
		confirmed.OnlineMeeting = nil
	}
	restriction := calendarUpdateSavedRestriction(confirmed, draft)
	if instance {
		restriction = calendarOccurrenceRestriction(confirmed, event.SeriesRemoteID)
	}
	if remote.RemoteID != event.RemoteID || strings.TrimSpace(remote.ETag) == "" || restriction != "" || ((draft.Recurrence != nil || instance) && !calendarUpdateMatchesDraft(remote, draft)) {
		calendarUpdateFailure(w, r, http.StatusBadGateway, "The provider's saved event could not be confirmed. Refresh the calendar and reopen the event.", true, false)
		return
	}
	stored := calendarStorageEvent(userID, source.ID, remote)
	if series {
		err = h.db.CompleteCalendarSeriesUpdate(ctx, userID, occurrence.ID, source.ID, occurrence.ETag, stored)
	} else if instance {
		err = h.db.CompleteCalendarOccurrenceUpdate(ctx, userID, event.ID, source.ID, version, stored)
	} else if draft.Recurrence != nil {
		err = h.db.CompleteCalendarSeriesConversion(ctx, userID, event.ID, source.ID, version, stored)
	} else if source.Provider == providers.ProviderGmail && (calendarStoredGoogleMeet(event) || calendarGoogleMeetJSON(remote.OnlineMeeting)) {
		err = h.db.CompleteCalendarOnlineUpdate(ctx, event, stored)
	} else if source.Provider == providers.ProviderOutlook && (calendarStoredOutlookOnline(event) || calendarUpdateHasDetails(remote.OnlineMeeting)) {
		err = h.db.CompleteCalendarOutlookOnlineUpdate(ctx, event, stored)
	} else if storage.CalendarSourceMailServer(source.Provider) && calendarCalDAVMeetingUpdate(event, draft) {
		err = h.db.CompleteCalendarOnlineUpdate(ctx, event, stored)
	} else {
		err = h.db.CompleteCalendarUpdate(ctx, userID, event.ID, source.ID, version, stored)
	}
	if err != nil {
		calendarUpdateFailure(w, r, http.StatusServiceUnavailable, "The provider saved the event, but the local update could not finish. Refresh the calendar and reopen the event.", true, false)
		return
	}
	if h.syncer != nil {
		h.syncer.Events().Publish(mail.Event{Type: mail.EventCalendarChanged, UserID: userID, Payload: map[string]any{"source_id": source.ID, "event_id": event.ID}})
	}
	response := map[string]any{"saved": true, "event_id": event.ID, "source_id": source.ID, "hidden": source.IsHidden, "notify_guests": len(draft.Guests) > 0 || calendarUpdateHasDetails(json.RawMessage(event.AttendeesJSON))}
	if draft.TeamsMeeting && source.Provider == providers.ProviderOutlook {
		response["teams_unconfirmed"] = !calendarTeamsLinkConfirmed(remote.OnlineMeeting)
	}
	if draft.GoogleMeetMeeting && source.Provider == providers.ProviderGmail {
		response["google_meet_unconfirmed"] = !calendarGoogleMeetConfirmed(remote.OnlineMeeting)
	}
	if instance {
		response["scope"] = "occurrence"
	}
	if draft.Recurrence != nil {
		response["series_id"] = remote.RemoteID
		if series {
			response["refresh_pending"] = !h.refreshCalendarEditedSeries(ctx, source, occurrence)
		} else {
			response["refresh_pending"] = !h.refreshCalendarSeries(ctx, source, draft)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(response)
}

func calendarZoneIsUTC(location *time.Location) bool {
	switch location.String() {
	case "UTC", "Etc/UTC", "Etc/GMT", "GMT", "Etc/Zulu", "Zulu":
		return true
	}
	return false
}

// calendarEventTypeRestriction says why an event that isn't an ordinary one
// can't be changed in Gofer, such as a birthday Google makes from a contact.
func calendarEventTypeRestriction(eventType string) string {
	switch eventType {
	case "", "default":
		return ""
	case "birthday":
		return "Birthdays come from your contacts. Change the date in the contact."
	case "fromGmail":
		return "Google made this event from an email. Change it in Google Calendar."
	case "outOfOffice", "focusTime", "workingLocation":
		return "Change this kind of event in Google Calendar."
	}
	return "Only regular events can be changed in Gofer."
}

// calendarZonesMatch reports whether two zones keep the same clocks, from two
// years ago to ten years ahead.
func calendarZonesMatch(a, b *time.Location) bool {
	if a == nil || b == nil {
		return false
	}
	if a.String() == b.String() {
		return true
	}
	now := time.Now()
	end := now.AddDate(10, 0, 0)
	for at := now.AddDate(-2, 0, 0); at.Before(end); {
		_, offsetA := at.In(a).Zone()
		_, offsetB := at.In(b).Zone()
		if offsetA != offsetB {
			return false
		}
		// On to the next change in either zone.
		_, nextA := at.In(a).ZoneBounds()
		_, nextB := at.In(b).ZoneBounds()
		next := nextA
		if next.IsZero() || (!nextB.IsZero() && nextB.Before(next)) {
			next = nextB
		}
		if next.IsZero() {
			break
		}
		if !next.After(at) {
			// ZoneBounds can return a stale boundary near the
			// end of a leap year. Skip a day and recheck offsets.
			at = at.Add(24 * time.Hour)
			continue
		}
		at = next
	}
	return true
}
