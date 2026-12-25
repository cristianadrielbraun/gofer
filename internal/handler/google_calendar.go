package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

var googleCalendarAPIBaseURL = "https://www.googleapis.com/calendar/v3"

type googleCalendarListResponse struct {
	Items         []googleCalendarListEntry `json:"items"`
	NextPageToken string                    `json:"nextPageToken"`
}

type googleCalendarListEntry struct {
	ID              string `json:"id"`
	Summary         string `json:"summary"`
	SummaryOverride string `json:"summaryOverride"`
	Description     string `json:"description"`
	Location        string `json:"location"`
	TimeZone        string `json:"timeZone"`
	BackgroundColor string `json:"backgroundColor"`
	AccessRole      string `json:"accessRole"`
	Primary         bool   `json:"primary"`
	Deleted         bool   `json:"deleted"`
}

type googleCalendarEventsResponse struct {
	Items         []googleCalendarEvent `json:"items"`
	NextPageToken string                `json:"nextPageToken"`
	NextSyncToken string                `json:"nextSyncToken"`
	// The calendar's own reminders, for events that use them.
	DefaultReminders []googleCalendarReminder `json:"defaultReminders"`
}

type googleCalendarReminder struct {
	Method  string `json:"method"`
	Minutes int    `json:"minutes"`
}

type googleCalendarEvent struct {
	ID                 string                      `json:"id"`
	ICalUID            string                      `json:"iCalUID"`
	ETag               string                      `json:"etag"`
	Status             string                      `json:"status"`
	Summary            string                      `json:"summary"`
	Description        string                      `json:"description"`
	Location           string                      `json:"location"`
	HTMLLink           string                      `json:"htmlLink"`
	Created            string                      `json:"created"`
	Updated            string                      `json:"updated"`
	RecurringEventID   string                      `json:"recurringEventId"`
	Recurrence         []string                    `json:"recurrence"`
	Attendees          json.RawMessage             `json:"attendees"`
	Organizer          googleCalendarPerson        `json:"organizer"`
	Start              googleCalendarEventDateTime `json:"start"`
	End                googleCalendarEventDateTime `json:"end"`
	ConferenceData     json.RawMessage             `json:"conferenceData"`
	ExtendedProperties struct {
		Private map[string]string `json:"private"`
	} `json:"extendedProperties"`
	HangoutLink string `json:"hangoutLink"`
	// Transparency is "transparent" for an event that leaves the time free.
	Transparency string `json:"transparency"`
	// Visibility is "private" or "confidential" for an event whose details
	// people who share the calendar can't see.
	Visibility string `json:"visibility"`
	// EventType is "default" for an ordinary event; others, such as
	// birthdays, Google lets only Google Calendar change.
	EventType string `json:"eventType"`
	Reminders struct {
		UseDefault bool                     `json:"useDefault"`
		Overrides  []googleCalendarReminder `json:"overrides"`
	} `json:"reminders"`
}

type googleCalendarPerson struct {
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
	Self        *bool  `json:"self,omitempty"`
}

type googleCalendarEventDateTime struct {
	Date     string `json:"date"`
	DateTime string `json:"dateTime"`
	TimeZone string `json:"timeZone"`
}

func discoverGoogleCalendars(ctx context.Context, accessToken string) ([]calendar.RemoteCalendar, error) {
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" {
		return nil, fmt.Errorf("Google Calendar access token is empty")
	}

	return discoverGoogleCalendarsWithFetch(ctx, func(endpoint string, out any) error {
		return doGoogleJSON(ctx, http.MethodGet, endpoint, accessToken, nil, out)
	})
}

func discoverGoogleCalendarsWithFetch(ctx context.Context, fetch func(string, any) error) ([]calendar.RemoteCalendar, error) {
	var calendars []calendar.RemoteCalendar
	pageToken := ""
	seenPageTokens := map[string]bool{}
	for pageNumber := 0; ; pageNumber++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if pageNumber >= calendarDiscoveryMaxPages {
			return nil, fmt.Errorf("Google Calendar discovery exceeded its page limit")
		}
		values := url.Values{}
		values.Set("maxResults", "250")
		values.Set("showDeleted", "true")
		if pageToken != "" {
			values.Set("pageToken", pageToken)
		}

		var page googleCalendarListResponse
		endpoint := googleCalendarAPIBaseURL + "/users/me/calendarList?" + values.Encode()
		if err := fetch(endpoint, &page); err != nil {
			return nil, err
		}
		for _, entry := range page.Items {
			if entry.Deleted || strings.TrimSpace(entry.ID) == "" {
				continue
			}
			name := strings.TrimSpace(entry.SummaryOverride)
			if name == "" {
				name = strings.TrimSpace(entry.Summary)
			}
			calendars = append(calendars, calendar.RemoteCalendar{
				RemoteID:    strings.TrimSpace(entry.ID),
				Name:        name,
				Description: strings.TrimSpace(entry.Description),
				TimeZone:    strings.TrimSpace(entry.TimeZone),
				Color:       strings.TrimSpace(entry.BackgroundColor),
				AccessRole:  strings.TrimSpace(entry.AccessRole),
				Primary:     entry.Primary,
			})
		}

		if len(calendars) > calendarDiscoveryMaxSources {
			return nil, fmt.Errorf("Google Calendar discovery exceeded its source limit")
		}
		pageToken = strings.TrimSpace(page.NextPageToken)
		if pageToken == "" {
			return calendars, nil
		}
		if seenPageTokens[pageToken] {
			return nil, fmt.Errorf("Google Calendar returned a repeated pagination token")
		}
		seenPageTokens[pageToken] = true
	}
}

func listGoogleCalendarEvents(ctx context.Context, accessToken, remoteCalendarID string, query calendar.EventQuery) (calendar.EventPage, error) {
	accessToken = strings.TrimSpace(accessToken)
	remoteCalendarID = strings.TrimSpace(remoteCalendarID)
	if accessToken == "" {
		return calendar.EventPage{}, fmt.Errorf("Google Calendar access token is empty")
	}
	if remoteCalendarID == "" {
		return calendar.EventPage{}, fmt.Errorf("Google Calendar id is empty")
	}
	if query.WindowStart.IsZero() || query.WindowEnd.IsZero() || !query.WindowEnd.After(query.WindowStart) {
		return calendar.EventPage{}, fmt.Errorf("Google Calendar event window is invalid")
	}

	return listGoogleCalendarEventsWithFetch(ctx, remoteCalendarID, query, func(endpoint string, out any) error {
		return doGoogleJSON(ctx, http.MethodGet, endpoint, accessToken, nil, out)
	})
}

func listGoogleCalendarEventsWithFetch(ctx context.Context, remoteCalendarID string, query calendar.EventQuery, fetch func(string, any) error) (calendar.EventPage, error) {
	if strings.TrimSpace(remoteCalendarID) == "" || query.WindowStart.IsZero() || query.WindowEnd.IsZero() || !query.WindowEnd.After(query.WindowStart) || fetch == nil {
		return calendar.EventPage{}, fmt.Errorf("invalid calendar event request")
	}
	var events []calendar.RemoteEvent
	pageToken := ""
	seenPageTokens := map[string]bool{}
	var nextSyncToken string
	for pageNumber := 0; ; pageNumber++ {
		if err := ctx.Err(); err != nil {
			return calendar.EventPage{}, err
		}
		if pageNumber >= calendarSyncMaxPages {
			return calendar.EventPage{}, fmt.Errorf("Google Calendar event traversal exceeded its page limit")
		}
		values := url.Values{}
		values.Set("maxResults", "2500")
		values.Set("showDeleted", "true")
		values.Set("singleEvents", "true")
		values.Set("orderBy", "startTime")
		values.Set("timeMin", query.WindowStart.Format(time.RFC3339))
		values.Set("timeMax", query.WindowEnd.Format(time.RFC3339))
		if pageToken != "" {
			values.Set("pageToken", pageToken)
		}

		var page googleCalendarEventsResponse
		endpoint := googleCalendarAPIBaseURL + "/calendars/" + url.PathEscape(remoteCalendarID) + "/events?" + values.Encode()
		if err := fetch(endpoint, &page); err != nil {
			return calendar.EventPage{}, err
		}
		if err := ctx.Err(); err != nil {
			return calendar.EventPage{}, err
		}
		for _, remote := range page.Items {
			if err := ctx.Err(); err != nil {
				return calendar.EventPage{}, err
			}
			if remote.ExtendedProperties.Private["goferMeetDraft"] == "true" {
				continue
			}
			normalized, err := normalizeGoogleCalendarEvent(remote)
			if err != nil {
				return calendar.EventPage{}, err
			}
			if remote.Reminders.UseDefault {
				normalized.ReminderMinutes = googleCalendarEarliestReminder(page.DefaultReminders)
			}
			if strings.TrimSpace(normalized.RemoteID) != "" {
				events = append(events, normalized)
				if len(events) > calendarSyncMaxEvents {
					return calendar.EventPage{}, fmt.Errorf("calendar event traversal exceeded its event limit")
				}
			}
		}

		pageToken = strings.TrimSpace(page.NextPageToken)
		if pageToken == "" {
			nextSyncToken = strings.TrimSpace(page.NextSyncToken)
			break
		}
		if seenPageTokens[pageToken] {
			return calendar.EventPage{}, fmt.Errorf("Google Calendar returned a repeated event pagination token")
		}
		seenPageTokens[pageToken] = true
	}

	result := calendar.EventPage{Events: events}
	if nextSyncToken != "" {
		result.NextSyncCursor = calendar.SyncCursor{Kind: "google-calendar", Value: nextSyncToken}
	}
	return result, nil
}

func normalizeGoogleCalendarEvent(remote googleCalendarEvent) (calendar.RemoteEvent, error) {
	event := calendar.RemoteEvent{
		RemoteID:       strings.TrimSpace(remote.ID),
		ICalUID:        strings.TrimSpace(remote.ICalUID),
		SeriesRemoteID: strings.TrimSpace(remote.RecurringEventID),
		ETag:           strings.TrimSpace(remote.ETag),
		Status:         strings.ToLower(strings.TrimSpace(remote.Status)),
		Summary:        strings.TrimSpace(remote.Summary),
		Description:    strings.TrimSpace(remote.Description),
		Location:       strings.TrimSpace(remote.Location),
		OrganizerName:  strings.TrimSpace(remote.Organizer.DisplayName),
		OrganizerEmail: strings.TrimSpace(remote.Organizer.Email),
		StartTimeZone:  strings.TrimSpace(remote.Start.TimeZone),
		EndTimeZone:    strings.TrimSpace(remote.End.TimeZone),
		HTMLLink:       strings.TrimSpace(remote.HTMLLink),
		Deleted:        strings.EqualFold(strings.TrimSpace(remote.Status), "cancelled"),
	}
	if event.Status == "" {
		event.Status = "confirmed"
	}

	if len(remote.Recurrence) > 0 {
		value, err := json.Marshal(remote.Recurrence)
		if err != nil {
			return calendar.RemoteEvent{}, fmt.Errorf("encode Google Calendar recurrence for %q: %w", event.RemoteID, err)
		}
		event.Recurrence = value
	} else {
		event.Recurrence = json.RawMessage("[]")
	}
	if len(remote.Attendees) > 0 && json.Valid(remote.Attendees) {
		event.Attendees = append(json.RawMessage(nil), remote.Attendees...)
	} else {
		event.Attendees = json.RawMessage("[]")
	}
	_, event.ResponseStatus = googleCalendarSelfResponse(remote)
	if remote.Organizer.Self != nil && *remote.Organizer.Self {
		event.ResponseStatus = "organizer"
	}
	event.OnlineMeeting = calendarGoogleMeetingJSON(remote)
	if !remote.Reminders.UseDefault {
		event.ReminderMinutes = googleCalendarEarliestReminder(remote.Reminders.Overrides)
	}
	event.ShowAs = "busy"
	if remote.Transparency == "transparent" {
		event.ShowAs = "free"
	}
	event.Private = remote.Visibility == "private" || remote.Visibility == "confidential"
	if remote.EventType != "default" {
		event.EventType = strings.TrimSpace(remote.EventType)
	}

	var err error
	event.ProviderCreatedAt, err = parseGoogleCalendarTimestamp(remote.Created)
	if err != nil {
		return calendar.RemoteEvent{}, fmt.Errorf("parse Google Calendar created time for %q: %w", event.RemoteID, err)
	}
	event.ProviderUpdatedAt, err = parseGoogleCalendarTimestamp(remote.Updated)
	if err != nil {
		return calendar.RemoteEvent{}, fmt.Errorf("parse Google Calendar updated time for %q: %w", event.RemoteID, err)
	}

	if strings.TrimSpace(remote.Start.Date) != "" || strings.TrimSpace(remote.End.Date) != "" {
		event.AllDay = true
		event.StartDate = strings.TrimSpace(remote.Start.Date)
		event.EndDate = strings.TrimSpace(remote.End.Date)
		if !event.Deleted && (event.StartDate == "" || event.EndDate == "" || event.StartDate >= event.EndDate) {
			return calendar.RemoteEvent{}, fmt.Errorf("Google Calendar all-day event %q has an invalid date range", event.RemoteID)
		}
		return event, nil
	}

	event.StartAt, err = parseGoogleCalendarEventTime(remote.Start)
	if err != nil {
		return calendar.RemoteEvent{}, fmt.Errorf("parse Google Calendar start for %q: %w", event.RemoteID, err)
	}
	event.EndAt, err = parseGoogleCalendarEventTime(remote.End)
	if err != nil {
		return calendar.RemoteEvent{}, fmt.Errorf("parse Google Calendar end for %q: %w", event.RemoteID, err)
	}
	// An event may end when it starts, as a reminder of a moment.
	if !event.Deleted && (event.StartAt == nil || event.EndAt == nil || event.EndAt.Before(*event.StartAt)) {
		return calendar.RemoteEvent{}, fmt.Errorf("Google Calendar timed event %q has an invalid time range", event.RemoteID)
	}
	return event, nil
}

func parseGoogleCalendarTimestamp(value string) (*time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return nil, err
	}
	parsed = parsed.UTC()
	return &parsed, nil
}

func parseGoogleCalendarEventTime(value googleCalendarEventDateTime) (*time.Time, error) {
	raw := strings.TrimSpace(value.DateTime)
	if raw == "" {
		return nil, nil
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		parsed = parsed.UTC()
		return &parsed, nil
	}

	location := time.UTC
	if timezone := strings.TrimSpace(value.TimeZone); timezone != "" {
		loaded, err := time.LoadLocation(timezone)
		if err != nil {
			return nil, fmt.Errorf("load timezone %q: %w", timezone, err)
		}
		location = loaded
	}
	parsed, err := time.ParseInLocation("2006-01-02T15:04:05", raw, location)
	if err != nil {
		return nil, err
	}
	parsed = parsed.UTC()
	return &parsed, nil
}

func (h *Handler) syncGoogleCalendarWindow(ctx context.Context, userID string, windowStart, windowEnd time.Time) (int, error) {
	return h.syncCalendarProviderWindow(ctx, userID, windowStart, windowEnd, providers.ProviderGmail)
}

func (h *Handler) discoverGoogleCalendarSources(ctx context.Context, userID, accountID, accessToken string, create *davCreate) (int, error) {
	calendars, err := discoverGoogleCalendars(ctx, accessToken)
	if err != nil {
		return 0, fmt.Errorf("discover Google calendars: %w", err)
	}

	hasPrimary := false
	for _, remote := range calendars {
		if remote.Primary {
			hasPrimary = true
			break
		}
	}
	sources := make([]storage.CalendarSource, 0, len(calendars))
	for index, remote := range calendars {
		selected := remote.Primary
		if !hasPrimary && index == 0 {
			selected = true
		}
		sources = append(sources, storage.CalendarSource{
			UserID:      userID,
			AccountID:   accountID,
			Provider:    providers.ProviderGmail,
			RemoteID:    remote.RemoteID,
			Name:        remote.Name,
			Description: remote.Description,
			TimeZone:    remote.TimeZone,
			Color:       remote.Color,
			AccessRole:  remote.AccessRole,
			IsPrimary:   remote.Primary,
			IsSelected:  selected,
		})
	}
	selectCreatedCalendar(sources, create)
	if err := h.db.ReplaceCalendarSources(ctx, userID, accountID, providers.ProviderGmail, sources); err != nil {
		return 0, fmt.Errorf("store discovered Google calendars: %w", err)
	}
	return len(sources), nil
}

func (h *Handler) handleDiscoverAccountCalendars(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountID := strings.TrimSpace(r.PathValue("id"))
	if accountID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.account_id_required"), http.StatusBadRequest)
		return
	}
	if !h.requireOwnedAccount(w, r, accountID) {
		return
	}

	data, err := h.accountStore.GetEditData(ctx, accountID)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.account_not_found"), http.StatusNotFound)
		return
	}
	statusMessage := ""
	statusError := false
	discoverySucceeded := false
	userID := h.userID(ctx)
	create, createErr := davCreateFromForm(r)
	if createErr != nil {
		statusMessage, statusError = createErr.Error(), true
	}
	found := -1
	if createErr == nil {
		statusMessage, statusError, discoverySucceeded = h.discoverAccountCalendars(ctx, w, r, data, userID, accountID, create, &found)
	}
	if discoverySucceeded {
		if refreshed, refreshErr := h.accountStore.GetEditData(ctx, accountID); refreshErr == nil {
			data = refreshed
		}
		data.CalendarSync.FoundNone = found == 0
	}
	h.markCalendarCreateAccess(ctx, data)

	if err := views.CalendarSyncSettingsResult(*data, serverText(r.Context(), statusMessage), statusError).Render(ctx, w); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_calendar_discovery_result"), http.StatusInternalServerError)
	}
}

// discoverAccountCalendars lists a shared-store account's calendars, first
// making the one create asks for, when it isn't nil, and says how it went.
// found is set to how many calendars it found.
func (h *Handler) discoverAccountCalendars(ctx context.Context, w http.ResponseWriter, r *http.Request, data *models.EditAccountData, userID, accountID string, create *davCreate, found *int) (statusMessage string, statusError, discoverySucceeded bool) {
	var err error
	switch data.Provider {
	case providers.ProviderGmail:
		if h.mailCredentials() == nil || !h.mailCredentials().HasGoogleOAuth() {
			statusMessage = i18n.T(r.Context(), "server.msg.google_oauth_is_not_configured_for_this")
			statusError = true
			break
		}
		accessToken, tokenErr := h.mailCredentials().GetGoogleCalendarTokenForAccount(ctx, accountID)
		if tokenErr != nil {
			statusMessage = i18n.T(r.Context(), "server.msg.google_calendar_access_is_missing_reconnect_this")
			statusError = true
			break
		}
		if create != nil {
			if create.Created, err = h.createOAuthCalendar(ctx, accountID, providers.ProviderGmail, create.Name); err != nil {
				statusMessage = "Calendar creation failed: " + err.Error()
				statusError = true
				break
			}
		}
		count, discoverErr := h.discoverGoogleCalendarSources(ctx, userID, accountID, accessToken, create)
		if discoverErr != nil {
			statusMessage = "Calendar discovery failed: " + discoverErr.Error()
			statusError = true
			break
		}
		if create != nil && create.Created != "" {
			// Google lets Gofer change the calendars it created.
			if err := h.db.MarkCalendarCreatedInGofer(ctx, userID, accountID, create.Created); err != nil {
				log.Printf("calendar: mark %s created in Gofer: %v", accountID, err)
			}
		}
		statusMessage = calendarDiscoveryMessage(count, create, fmt.Sprintf("Discovered %d Google calendar source(s). The primary calendar is selected by default.", count))
		*found = count
		discoverySucceeded = true
	case providers.ProviderOutlook:
		if h.mailCredentials() == nil || !h.mailCredentials().HasMicrosoftOAuth() {
			statusMessage = i18n.T(r.Context(), "server.msg.microsoft_oauth_is_not_configured_for_this")
			statusError = true
			break
		}
		accessToken, tokenErr := h.mailCredentials().GetMicrosoftGraphCalendarTokenForAccount(ctx, accountID)
		if tokenErr != nil {
			statusMessage = i18n.T(r.Context(), "server.msg.microsoft_calendar_access_is_missing_reconnect_this")
			statusError = true
			break
		}
		if create != nil {
			if create.Created, err = h.createOAuthCalendar(ctx, accountID, providers.ProviderOutlook, create.Name); err != nil {
				statusMessage = "Calendar creation failed: " + err.Error()
				statusError = true
				break
			}
		}
		count, discoverErr := h.discoverOutlookCalendarSources(ctx, userID, accountID, accessToken, create)
		if discoverErr != nil {
			statusMessage = "Calendar discovery failed: " + discoverErr.Error()
			statusError = true
			break
		}
		statusMessage = calendarDiscoveryMessage(count, create, fmt.Sprintf("Discovered %d Microsoft calendar source(s). The primary calendar is selected by default.", count))
		*found = count
		discoverySucceeded = true
	case providers.ProviderIMAP, providers.ProviderJMAP:
		if err := r.ParseForm(); err != nil {
			statusMessage = i18n.T(r.Context(), "server.msg.calendar_discovery_failed_the_caldav_server_url")
			statusError = true
			break
		}
		if data.Provider == providers.ProviderJMAP && calendarDiscoveryProtocol(r, storage.CalendarSourceProviderCalDAV) == storage.CalendarSourceProviderJMAP {
			count, discoverErr := h.discoverJMAPCalendarSources(ctx, userID, accountID, create)
			if discoverErr != nil {
				statusMessage = "Calendar discovery failed: " + discoverErr.Error()
				statusError = true
				break
			}
			statusMessage = calendarDiscoveryMessage(count, create, fmt.Sprintf("Discovered %d JMAP calendar(s). The default calendar is selected.", count))
			*found = count
			discoverySucceeded = true
			break
		}
		autodiscover := r.FormValue("autodiscover") == "1"
		useAccountCredentials := r.FormValue("use_account_credentials") == "1"
		// A saved password only goes to the servers the account already
		// uses; another needs the password typed.
		savedPasswordHosts := accountServerHosts(*data)
		baseURL := strings.TrimSpace(r.FormValue("caldav_url"))
		if baseURL == "" && !autodiscover {
			baseURL = data.CalendarSync.CalDAVBaseURL
		}
		data.CalendarSync.CalDAVBaseURL = baseURL
		data.CalendarSync.CalDAVUseAccountCredentials = useAccountCredentials
		username := strings.TrimSpace(r.FormValue("username"))
		password := r.FormValue("password")
		if useAccountCredentials {
			username = strings.TrimSpace(data.Username)
			if username == "" {
				username = strings.TrimSpace(data.EmailAddress)
			}
			password, err = h.accountStore.DecryptPassword(ctx, accountID)
			if err != nil || strings.TrimSpace(password) == "" {
				statusMessage = i18n.T(r.Context(), "server.msg.caldav_discovery_needs_this_mailbox_s_password")
				statusError = true
				break
			}
			ctx = withSavedPasswordHosts(ctx, savedPasswordHosts)
			data.CalendarSync.CalDAVUsername = ""
		} else {
			if username == "" {
				username = strings.TrimSpace(data.CalendarSync.CalDAVUsername)
			}
			data.CalendarSync.CalDAVUsername = username
			if strings.TrimSpace(password) == "" {
				password, err = h.accountStore.CalDAVPassword(ctx, userID, accountID)
				if err != nil {
					statusMessage = i18n.T(r.Context(), "server.msg.could_not_read_the_saved_caldav_password")
					statusError = true
					break
				}
				ctx = withSavedPasswordHosts(ctx, savedPasswordHosts)
			}
			if username == "" || strings.TrimSpace(password) == "" {
				statusMessage = i18n.T(r.Context(), "server.msg.enter_the_caldav_username_and_password_or")
				statusError = true
				break
			}
		}
		// Discovery signs in as the account, through its proxy.
		if err := h.accountStore.BindDAVLogin(ctx, accountID, password, username); err != nil {
			statusMessage = "Calendar discovery failed: " + err.Error()
			statusError = true
			break
		}
		normalizedBaseURL := ""
		if !autodiscover {
			var normalizeErr error
			normalizedBaseURL, normalizeErr = normalizeCalDAVBaseURL(baseURL)
			if normalizeErr != nil {
				statusMessage = "Calendar discovery failed: " + normalizeErr.Error()
				statusError = true
				break
			}
		}
		discoveryCtx, cancel := context.WithTimeout(ctx, cardDAVDiscoveryOverallTimeout)
		var calendars []storage.CalendarSource
		var discoverErr error
		if autodiscover {
			candidates := calDAVAutodiscoveryCandidates(discoveryCtx, []string{baseURL, jmapServerAddress(data.JMAPSessionURL)}, data.EmailAddress, data.IMAPHost, data.SMTPHost)
			calendars, normalizedBaseURL, discoverErr = discoverCalDAVCalendarsCandidates(discoveryCtx, candidates, username, password, userID, accountID, create)
		} else {
			calendars, discoverErr = discoverCalDAVCalendars(discoveryCtx, normalizedBaseURL, username, password, userID, accountID, create)
		}
		cancel()
		if discoverErr != nil {
			statusMessage = "Calendar discovery failed: " + discoverErr.Error()
			statusError = true
			break
		}
		if saveErr := h.accountStore.SaveCalDAVConfig(ctx, userID, accountID, normalizedBaseURL, username, password, useAccountCredentials); saveErr != nil {
			statusMessage = i18n.T(r.Context(), "server.msg.calendars_were_found_but_the_caldav_settings")
			statusError = true
			break
		}
		data.CalendarSync.CalDAVBaseURL = normalizedBaseURL
		if storeErr := h.db.ReplaceCalendarSources(ctx, userID, accountID, storage.CalendarSourceProviderCalDAV, calendars); storeErr != nil {
			statusMessage = i18n.T(r.Context(), "server.msg.could_not_save_the_discovered_caldav_calendars")
			statusError = true
			break
		}
		*found = len(calendars)
		statusMessage = calendarDiscoveryMessage(len(calendars), create, fmt.Sprintf("Discovered %d CalDAV calendar(s). The first calendar is selected by default.", len(calendars)))
		discoverySucceeded = true
		if r.FormValue("password") != "" || useAccountCredentials {
			if remaining, waiting, err := h.resolveImportedLogin(ctx, userID, accountID, storage.ImportedLoginCalendar); err != nil {
				log.Printf("account %s: turn on imported calendars: %v", accountID, err)
			} else if waiting {
				markImportedLoginResolved(w, storage.ImportedLoginCalendar, remaining)
				statusMessage = fmt.Sprintf("Discovered %d CalDAV calendar(s). The calendars from your profile are selected.", len(calendars))
			}
		}
	default:
		statusMessage = i18n.T(r.Context(), "server.msg.calendar_discovery_is_not_available_for_this")
		statusError = true
	}
	return statusMessage, statusError, discoverySucceeded
}

// googleCalendarEarliestReminder returns the earliest pop-up reminder; email
// reminders are left to Google.
func googleCalendarEarliestReminder(reminders []googleCalendarReminder) *int {
	var earliest *int
	for _, reminder := range reminders {
		if reminder.Method != "popup" || reminder.Minutes < 0 {
			continue
		}
		if earliest == nil || reminder.Minutes > *earliest {
			minutes := reminder.Minutes
			earliest = &minutes
		}
	}
	return earliest
}

// googleCalendarDefaultReminder reads a calendar's own reminders, for an
// event read on its own that uses them.
func googleCalendarDefaultReminder(ctx context.Context, token, calendarID string) *int {
	var entry struct {
		DefaultReminders []googleCalendarReminder `json:"defaultReminders"`
	}
	if err := calendarCreateJSON(ctx, http.MethodGet, googleCalendarAPIBaseURL+"/users/me/calendarList/"+url.PathEscape(calendarID), token, nil, &entry); err != nil {
		return nil
	}
	return googleCalendarEarliestReminder(entry.DefaultReminders)
}

// googleCalendarReminderPayload sets one pop-up reminder, or none, keeping the
// event's email reminders.
func googleCalendarReminderPayload(minutes *int, current []googleCalendarReminder) map[string]any {
	overrides := []googleCalendarReminder{}
	for _, reminder := range current {
		if reminder.Method == "email" {
			overrides = append(overrides, reminder)
		}
	}
	if minutes != nil {
		overrides = append(overrides, googleCalendarReminder{Method: "popup", Minutes: *minutes})
	}
	return map[string]any{"useDefault": false, "overrides": overrides}
}

// googleCalendarTransparency is Google's value for a show-as choice: Google
// has only busy and free, so the other Outlook states count as busy.
func googleCalendarTransparency(showAs string) string {
	if showAs == "free" {
		return "transparent"
	}
	return "opaque"
}

func googleCalendarVisibility(private bool) string {
	if private {
		return "private"
	}
	return "default"
}
