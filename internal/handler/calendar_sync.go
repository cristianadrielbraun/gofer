package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type calendarCredentials struct {
	jmap     *models.AccountConfig
	token    string
	baseURL  string
	username string
	password string
	err      error
}

var errCalendarAccountNotConfigured = errors.New("no calendars are configured for this account")

// calendarSourceFailure is why one calendar didn't refresh, named after it.
type calendarSourceFailure struct {
	name string
	err  error
}

func (e calendarSourceFailure) Error() string { return e.name + ": " + e.err.Error() }
func (e calendarSourceFailure) Unwrap() error { return e.err }

// calendarSourceFailures is the first calendar that didn't refresh and how
// many others didn't either.
type calendarSourceFailures struct {
	first error
	more  int
}

func (e calendarSourceFailures) Error() string {
	return fmt.Sprintf("%v (and %d more errors)", e.first, e.more)
}
func (e calendarSourceFailures) Unwrap() error { return e.first }

// calendarRefreshFailureText says in ctx's language why calendars didn't
// refresh: each calendar's name with the reason, which stays as it came when
// a calendar server wrote it.
func calendarRefreshFailureText(ctx context.Context, err error) string {
	var detail func(err error) string
	detail = func(err error) string {
		switch failure := err.(type) {
		case calendarSourceFailures:
			return i18n.N(ctx, "server.calendar.more_errors", failure.more, "error", detail(failure.first), "count", i18n.Number(ctx, failure.more))
		case calendarSourceFailure:
			return failure.name + ": " + serverText(ctx, failure.err.Error())
		case interface{ Unwrap() []error }:
			parts := make([]string, 0, len(failure.Unwrap()))
			for _, part := range failure.Unwrap() {
				parts = append(parts, detail(part))
			}
			return strings.Join(parts, "\n")
		}
		return serverText(ctx, err.Error())
	}
	return i18n.T(ctx, "server.prefix.calendar_refresh_failed", "detail", detail(err))
}

func (h *Handler) syncCalendarWindow(ctx context.Context, userID string, start, end time.Time) (int, error) {
	return h.syncCalendarProviderWindow(ctx, userID, start, end, "")
}

func (h *Handler) syncCalendarProviderWindow(ctx context.Context, userID string, start, end time.Time, provider string) (int, error) {
	return h.syncCalendarScopedWindow(ctx, userID, start, end, provider, "")
}

// syncCalendarScopedWindow refreshes the user's synced calendars, those of
// one provider or one account when given. Calendars of a paused account are
// refreshed only when the account is the one asked for.
func (h *Handler) syncCalendarScopedWindow(ctx context.Context, userID string, start, end time.Time, provider, accountID string) (int, error) {
	sources, err := h.db.ListSelectedCalendarSources(ctx, userID)
	if err != nil {
		return 0, fmt.Errorf("list selected calendars: %w", err)
	}
	credentials := make(map[string]calendarCredentials)
	total := 0
	matched := accountID == ""
	var failures []error
	for _, source := range sources {
		if (provider != "" && source.Provider != provider) || (accountID != "" && source.AccountID != accountID) {
			continue
		}
		if accountID == "" && source.SyncPaused {
			continue
		}
		matched = true
		if err := ctx.Err(); err != nil {
			return total, err
		}
		count, err := h.syncCalendarSource(ctx, source, start, end, false, credentials)
		total += count
		if err != nil {
			failures = append(failures, calendarSourceFailure{source.Name, err})
		}
	}
	if !matched {
		return 0, errCalendarAccountNotConfigured
	}
	if len(failures) > 1 {
		return total, calendarSourceFailures{failures[0], len(failures) - 1}
	}
	if len(failures) == 1 {
		return total, failures[0]
	}
	return total, nil
}

func (h *Handler) fetchCalendarSource(ctx context.Context, source storage.CalendarSource, query calendar.EventQuery, credentials map[string]calendarCredentials) (page calendar.EventPage, err error) {
	defer recoverCalendarPanic("calendar sync "+source.ID, &err)
	if h.calendarFetchEvents != nil {
		return h.calendarFetchEvents(ctx, source, query)
	}
	credential := h.calendarCredentialsCached(ctx, source, credentials)
	if credential.err != nil {
		return calendar.EventPage{}, credential.err
	}
	switch source.Provider {
	case providers.ProviderGmail:
		return listGoogleCalendarEvents(ctx, credential.token, source.RemoteID, query)
	case providers.ProviderOutlook:
		return listOutlookCalendarEvents(ctx, credential.token, source.RemoteID, query)
	case storage.CalendarSourceProviderCalDAV:
		if _, err := resolveCalDAVHref(credential.baseURL, source.RemoteID); err != nil {
			return calendar.EventPage{}, err
		}
		return listCalDAVCalendarEvents(ctx, source, credential.username, credential.password, query)
	case storage.CalendarSourceProviderJMAP:
		return listJMAPCalendarEvents(ctx, source, credential.jmap, credential.password, query)
	case storage.CalendarSourceProviderICS:
		ctx, err := h.defaultProxyContext(ctx, source.UserID)
		if err != nil {
			return calendar.EventPage{}, err
		}
		return listCalendarFeedEvents(ctx, source, query)
	default:
		return calendar.EventPage{}, fmt.Errorf("this calendar provider is not supported")
	}
}

// calendarCredentialsCached are the credentials of the source's account,
// read once for all its calendars.
func (h *Handler) calendarCredentialsCached(ctx context.Context, source storage.CalendarSource, credentials map[string]calendarCredentials) calendarCredentials {
	key := source.Provider + ":" + source.AccountID
	credential, ok := credentials[key]
	if !ok {
		credential = h.calendarCredentialsForSource(ctx, source.UserID, source)
		credentials[key] = credential
	}
	return credential
}

// calendarSourceChangeTag is a CalDAV or JMAP calendar's change tag, empty
// for other calendars or when it can't be read.
func (h *Handler) calendarSourceChangeTag(ctx context.Context, source storage.CalendarSource, credentials map[string]calendarCredentials) string {
	if (source.Provider != storage.CalendarSourceProviderCalDAV && source.Provider != storage.CalendarSourceProviderJMAP) || h.calendarFetchEvents != nil {
		return ""
	}
	credential := h.calendarCredentialsCached(ctx, source, credentials)
	if credential.err != nil {
		return ""
	}
	if source.Provider == storage.CalendarSourceProviderJMAP {
		tag, _ := jmapCalendarChangeTag(ctx, credential.jmap, credential.password)
		return tag
	}
	if _, err := resolveCalDAVHref(credential.baseURL, source.RemoteID); err != nil {
		return ""
	}
	tag, _ := calDAVCalendarChangeTag(ctx, source.RemoteID, credential.username, credential.password)
	return tag
}

// calendarSourceChanged asks the provider whether anything in the calendar
// changed since mark.
func (h *Handler) calendarSourceChanged(ctx context.Context, source storage.CalendarSource, mark calendarChangeMark, credentials map[string]calendarCredentials) (bool, error) {
	if h.calendarCheckChanges != nil {
		return h.calendarCheckChanges(ctx, source, mark)
	}
	credential := h.calendarCredentialsCached(ctx, source, credentials)
	if credential.err != nil {
		return false, credential.err
	}
	if source.Provider == storage.CalendarSourceProviderCalDAV {
		if _, err := resolveCalDAVHref(credential.baseURL, source.RemoteID); err != nil {
			return false, err
		}
	}
	changed, _, err := calendarChanged(source, mark, func(endpoint string, out any) error {
		return calendarCreateJSON(ctx, http.MethodGet, endpoint, credential.token, nil, out)
	}, func() (string, error) {
		if source.Provider == storage.CalendarSourceProviderJMAP {
			return jmapCalendarChangeTag(ctx, credential.jmap, credential.password)
		}
		return calDAVCalendarChangeTag(ctx, source.RemoteID, credential.username, credential.password)
	})
	return changed, err
}

func (h *Handler) calendarCredentialsForSource(ctx context.Context, userID string, source storage.CalendarSource) calendarCredentials {
	var result calendarCredentials
	switch source.Provider {
	case providers.ProviderGmail:
		if h.mailCredentials() == nil {
			result.err = fmt.Errorf("Google authorization is not configured")
		} else {
			result.token, result.err = h.mailCredentials().GetGoogleCalendarTokenForAccount(ctx, source.AccountID)
		}
	case providers.ProviderOutlook:
		if h.mailCredentials() == nil {
			result.err = fmt.Errorf("Microsoft authorization is not configured")
		} else {
			result.token, result.err = h.mailCredentials().GetMicrosoftGraphCalendarTokenForAccount(ctx, source.AccountID)
		}
	case storage.CalendarSourceProviderCalDAV:
		if h.accountStore == nil {
			result.err = fmt.Errorf("CalDAV account settings are not available")
			return result
		}
		cfg, err := h.accountStore.GetCalendarSyncConfig(ctx, userID, source.AccountID)
		if err != nil {
			result.err = err
			return result
		}
		if cfg.Provider != providers.ProviderIMAP && cfg.Provider != providers.ProviderJMAP && cfg.Provider != providers.ProviderDAV {
			result.err = fmt.Errorf("CalDAV is not configured for this account")
			return result
		}
		result.baseURL, result.err = normalizeCalDAVBaseURL(cfg.CalDAVBaseURL)
		if result.err != nil {
			return result
		}
		result.username = strings.TrimSpace(cfg.CalDAVUsername)
		if cfg.CalDAVUseAccountCredentials {
			result.err = h.db.Read().QueryRowContext(ctx, `
				SELECT COALESCE(NULLIF(username, ''), email_address)
				FROM accounts WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`, source.AccountID, userID).Scan(&result.username)
			if result.err == nil {
				result.password, result.err = h.accountStore.DecryptPassword(ctx, source.AccountID)
			}
		} else {
			result.password, result.err = h.accountStore.CalDAVPassword(ctx, userID, source.AccountID)
		}
		if result.err == nil && (strings.TrimSpace(result.username) == "" || result.password == "") {
			result.err = fmt.Errorf("complete Calendar authentication in account setup")
		}
		if result.err == nil {
			result.err = h.accountStore.BindDAVLogin(ctx, source.AccountID, result.password, result.username)
		}
	case storage.CalendarSourceProviderJMAP:
		result.jmap, result.password, result.err = h.jmapAccountConnection(ctx, source.AccountID)
		result.baseURL, result.username = jmapCalendarDAVOrigin, "jmap"
	case storage.CalendarSourceProviderICS:
		// A subscription's feed needs no sign-in.
	default:
		result.err = fmt.Errorf("this calendar provider is not supported")
	}
	return result
}

// calendarUnread is what storage keeps of the events of source that couldn't
// be read. The log says why the first one couldn't.
func calendarUnread(source storage.CalendarSource, events []calendar.UnreadEvent) storage.CalendarUnread {
	var out storage.CalendarUnread
	var names []string
	for _, event := range events {
		out.RemoteIDs = append(out.RemoteIDs, event.RemoteID)
		if len(names) < 3 {
			name := []rune(strings.Join(strings.Fields(event.Name), " "))
			if len(name) > 60 {
				name = append(name[:60], '…')
			}
			names = append(names, "“"+string(name)+"”")
		}
	}
	if len(events) == 0 {
		return out
	}
	out.Names = strings.Join(names, ", ")
	if more := len(events) - len(names); more > 0 {
		out.Names += fmt.Sprintf(" (+%d)", more)
	}
	log.Printf("calendar sync %s: %d events couldn't be read, first %s: %v", source.ID, len(events), events[0].RemoteID, events[0].Err)
	return out
}

func calendarStorageEvent(userID, sourceID string, remote calendar.RemoteEvent) storage.CalendarEvent {
	return storage.CalendarEvent{
		UserID: userID, SourceID: sourceID, RemoteID: remote.RemoteID,
		ICalUID: remote.ICalUID, SeriesRemoteID: remote.SeriesRemoteID, ETag: remote.ETag,
		Status: remote.Status, Summary: remote.Summary, Description: remote.Description, Location: remote.Location,
		OrganizerName: remote.OrganizerName, OrganizerEmail: remote.OrganizerEmail,
		ResponseStatus: remote.ResponseStatus,
		AllDay:         remote.AllDay, StartDate: remote.StartDate, EndDate: remote.EndDate,
		StartAt: remote.StartAt, EndAt: remote.EndAt, StartTimeZone: remote.StartTimeZone, EndTimeZone: remote.EndTimeZone,
		RecurrenceJSON: string(remote.Recurrence), AttendeesJSON: string(remote.Attendees), OnlineMeetingJSON: string(remote.OnlineMeeting),
		HTMLLink: remote.HTMLLink, ProviderCreatedAt: remote.ProviderCreatedAt, ProviderUpdatedAt: remote.ProviderUpdatedAt,
		IsDeleted: remote.Deleted, ReminderMinutes: remote.ReminderMinutes, ShowAs: remote.ShowAs, Private: remote.Private, EventType: remote.EventType,
	}
}
