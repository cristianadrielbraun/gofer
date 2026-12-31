// Package calendar defines the provider-neutral Calendar boundary.
//
// Provider adapters translate Google Calendar, Microsoft Graph, and CalDAV responses
// into these types. Storage and HTTP layers should not depend on either
// provider's wire representation.
package calendar

import (
	"context"
	"encoding/json"
	"time"
)

type Provider string

const (
	ProviderGmail   Provider = "gmail"
	ProviderOutlook Provider = "outlook"
	ProviderCalDAV  Provider = "caldav"
)

type SyncCursor struct {
	Kind        string
	Value       string
	WindowStart time.Time
	WindowEnd   time.Time
}

// RemoteCalendar is the provider-facing representation of one calendar that
// belongs to a connected mailbox account. RemoteID is scoped to that account.
type RemoteCalendar struct {
	RemoteID    string
	Name        string
	Description string
	TimeZone    string
	Color       string
	AccessRole  string
	Primary     bool
}

// RemoteEvent is normalized enough for the local cache and UI while keeping
// provider-specific recurrence, attendee, and online-meeting details as JSON.
// All-day events use the inclusive start date and exclusive end date fields;
// timed events use StartAt/EndAt and preserve the provider timezone names.
type RemoteEvent struct {
	RemoteID       string
	ICalUID        string
	SeriesRemoteID string
	ETag           string
	Status         string
	Summary        string
	Description    string
	Location       string
	OrganizerName  string
	OrganizerEmail string
	ResponseStatus string // This calendar owner's RSVP, "organizer", or empty when unknown.

	AllDay        bool
	StartDate     string
	EndDate       string
	StartAt       *time.Time
	EndAt         *time.Time
	StartTimeZone string
	EndTimeZone   string

	Recurrence    json.RawMessage
	Attendees     json.RawMessage
	OnlineMeeting json.RawMessage
	HTMLLink      string
	Deleted       bool
	// ReminderMinutes is the event's earliest pop-up reminder, in minutes
	// before it starts; nil when it has none.
	ReminderMinutes *int
	// ShowAs is how the event marks its time: busy, free, tentative, oof or
	// working_elsewhere; empty when the provider doesn't say.
	ShowAs string
	// Private hides the event's details from people who share the calendar.
	Private bool
	// EventType is the provider's kind of event when it isn't an ordinary
	// one, such as Google's "birthday"; empty otherwise.
	EventType string

	ProviderCreatedAt *time.Time
	ProviderUpdatedAt *time.Time
}

type EventQuery struct {
	WindowStart    time.Time
	WindowEnd      time.Time
	Cursor         SyncCursor
	IncludeDeleted bool
}

// UnreadEvent is an event that couldn't be read, with all its dates.
type UnreadEvent struct {
	// RemoteID is the event's RemoteID, or its dates' SeriesRemoteID.
	RemoteID string
	Name     string
	Err      error
}

type EventPage struct {
	Events []RemoteEvent
	// Unread are the events the calendar has that couldn't be read. They
	// aren't in Events, but they weren't deleted either.
	Unread           []UnreadEvent
	NextPageToken    string
	NextSyncCursor   SyncCursor
	FullSyncRequired bool
}

// RecurrenceDraft describes a simple series anchored to the event's local start.
// Until is an inclusive local date; Count includes the first occurrence. With
// neither set the series has no end. Attendees and invitations remain separate.
type RecurrenceDraft struct {
	Frequency string
	Interval  int
	Until     string
	Count     int
}

// EventDraft creates either a single appointment or a simple recurring series.
type EventDraft struct {
	RequestID            string
	Summary              string
	Description          string
	DescriptionHTML      *string         `json:",omitempty"` // Nil keeps legacy plain-text requests and hashes unchanged.
	TeamsMeeting         bool            `json:",omitempty"`
	TeamsDraftID         string          `json:",omitempty"`
	TeamsRemoteID        string          `json:"-"`
	TeamsConference      json.RawMessage `json:"-"`
	TeamsMeetingSet      bool            `json:"-"` // Distinguish an explicit disable from an omitted field.
	GoogleMeetMeeting    bool            `json:",omitempty"`
	GoogleMeetMeetingSet bool            `json:"-"`
	// ResetSeriesDates confirms that changing a series' time or repeat rule
	// resets the dates changed one by one (CalDAV meetings).
	ResetSeriesDates bool `json:"-"`
	// ReminderSet says the reminder was chosen; otherwise a new event gets the
	// calendar's default and an edit leaves it as it is. ReminderMinutes is
	// minutes before the start, or nil for no reminder.
	ReminderSet     bool `json:",omitempty"`
	ReminderMinutes *int `json:",omitempty"`
	// ShowAs is the chosen busy or free state; empty leaves it as it is.
	ShowAs string `json:",omitempty"`
	// PrivateSet says whether the event was marked private (Private) or not;
	// otherwise an edit leaves it as it is.
	PrivateSet           bool            `json:",omitempty"`
	Private              bool            `json:",omitempty"`
	GoogleMeetDraftID    string          `json:",omitempty"`
	GoogleMeetConference json.RawMessage `json:"-"`
	Location             string
	TimeZone             string
	AllDay               bool
	StartDate            string // inclusive
	EndDate              string // exclusive
	StartAt              *time.Time
	EndAt                *time.Time
	Recurrence           *RecurrenceDraft `json:",omitempty"` // Preserve existing single-event idempotency hashes.
	Guests               []GuestDraft     `json:",omitempty"`
	From                 string           `json:",omitempty"` // The address of the account that invites the guests. Empty is the account's own.
	GuestsSet            bool             `json:"-"`
	OrganizerEmail       string           `json:"-"` // Trusted account identity, never a form field.
	OrganizerName        string           `json:"-"`
	ScheduleAgent        string           `json:"-"`
}

type GuestDraft struct {
	Email    string
	Name     string `json:",omitempty"`
	Optional bool   `json:",omitempty"`
}

// CreateProvider is separate from reading: it requires both a writable source
// and an explicitly authorized credential. RequestID remains stable on retry.
type CreateProvider interface {
	CreateEvent(ctx context.Context, remoteCalendarID string, draft EventDraft) (RemoteEvent, error)
}

// ReadProvider never creates or changes provider events.
type ReadProvider interface {
	ListCalendars(ctx context.Context) ([]RemoteCalendar, error)
	ListEvents(ctx context.Context, remoteCalendarID string, query EventQuery) (EventPage, error)
}
