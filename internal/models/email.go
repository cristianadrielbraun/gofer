package models

import (
	"html/template"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
)

type Account struct {
	ID          string
	Provider    string
	MailService string // "icloud" for an IMAP account on iCloud Mail
	// Name labels the account in Gofer. It is also the name the account's
	// own address sends under unless SenderName is set; see FromName.
	Name  string
	Email string
	// SenderName is the name the account's own address sends under, when
	// it should differ from Name.
	SenderName string
	// DefaultIdentityID is the identity new messages start from; empty
	// starts them from the account's own address.
	DefaultIdentityID string
	Color             string
	Initials          string
	IsActive          bool
	IsDeleting        bool
	// Hidden is set when the user hid the account, which so far only Local
	// folders can be: it leaves the sidebar and the places mail can go.
	Hidden           bool
	EmailSyncEnabled bool
	// SyncPaused is set while the person has paused the account: Gofer syncs
	// it only when they ask.
	SyncPaused          bool
	EmailSyncError      string
	EmailSyncErrorAt    string
	ContactSyncEnabled  bool
	ContactSyncProvider string
	CalendarSyncEnabled bool
	// DAVService is "calendar" or "contacts" for an account with no mail, the
	// one service it is for. DAVLogin and DAVServer are its username and the
	// CalDAV or CardDAV server it signs in to.
	DAVService string
	DAVLogin   string
	DAVServer  string
	// NeedsMailAccess is set for an Outlook account whose grant does not
	// allow sending over SMTP yet.
	NeedsMailAccess bool
	// ReconnectPending is set for an account imported from a profile that
	// still needs its password or sign-in.
	ReconnectPending bool
	// ReconnectNeeds are the logins it still waits for: "mail", "contacts",
	// "calendar", or "signin" for Gmail and Outlook.
	ReconnectNeeds []string
	// MailLogin is set on the account the person signs in to Gofer with, for
	// their account settings.
	MailLogin           AccountMailLogin
	ContactAddressBooks []ContactAddressBook
	CalendarSources     []AccountCalendarSource
	// OtherCalendarSources are the account's calendars that aren't synced,
	// which the Calendar sidebar offers to sync.
	OtherCalendarSources []AccountCalendarSource
	// Identities are the further addresses the account sends as.
	Identities []Identity
	// FromRule is which From addresses the account's own way of sending
	// takes, for a one-time From.
	FromRule FromRule
	// MissingFolderRoles are the roles, such as "trash", no folder of an IMAP
	// account has, once its folders have been listed.
	MissingFolderRoles []string
	Folders            []Folder
	Labels             []Label

	// CalendarFullAccess is set for a Google account that allowed Gofer to
	// manage all its calendars, not only the ones Gofer created.
	CalendarFullAccess bool
	// CalendarCreateNeedsReconnect is set for a Google or Microsoft account
	// whose sign-in is from before Gofer asked to make calendars.
	CalendarCreateNeedsReconnect bool
}

// FromName is the name the account's own address sends under.
func (a Account) FromName() string {
	if name := strings.TrimSpace(a.SenderName); name != "" {
		return name
	}
	return a.Name
}

// DefaultIdentity is the identity new messages start from, or false for the
// account's own address, also when the chosen identity is gone.
func (a Account) DefaultIdentity() (Identity, bool) {
	if a.DefaultIdentityID == "" {
		return Identity{}, false
	}
	for _, identity := range a.Identities {
		if identity.ID == a.DefaultIdentityID {
			// A shared mailbox's identity put aside is not sent as by
			// default; the account's own address is.
			return identity, identity.Usable()
		}
	}
	return Identity{}, false
}

// AccountCalendarSource is sidebar metadata, not account sync configuration.
// Calendar subscriptions are read again every RefreshMinutes; these are the
// choices offered, and the one a new subscription starts with.
var CalendarSubscriptionRefreshChoices = []int{15, 30, 60, 360, 720, 1440}

const CalendarSubscriptionDefaultRefresh = 60

type AccountCalendarSource struct {
	ID            string
	Name          string
	Color         string
	IsHidden      bool
	SyncState     string
	SyncAttempt   int
	SyncError     string
	LastSyncedAt  string
	NextAttemptAt string
	// Provider is where the calendar lives: gmail, outlook, caldav or jmap,
	// or ics for a subscription to a calendar feed.
	Provider string
	// Undeletable says why the calendar can't be deleted, such as a Google
	// or Microsoft account's main calendar; empty when it can.
	Undeletable string
	// AccessRole is the account's role on the calendar, such as "owner" or
	// "reader", and CreatedInGofer is set when it was created from Gofer.
	AccessRole     string
	CreatedInGofer bool
	// A subscription's feed URL and how often it is read, in minutes.
	SubscriptionURL string
	RefreshMinutes  int
	// ColorInGoferOnly is set when Color was picked in Gofer and the
	// calendar's provider didn't take it, so only Gofer shows it.
	ColorInGoferOnly bool
}

type Folder struct {
	ID           string
	Name         string
	Icon         string
	IconOverride string
	IconStyle    string
	Color        string
	Role         string
	Unread       int
	IsSystem     bool
	// Hidden is set for a folder without a role that the user took out of
	// the sidebar. It still syncs, and every other place still offers it.
	Hidden       bool
	IsVirtual    bool
	IsTag        bool
	IsUnifiedTag bool
	Children     []Folder
	// SharedMailbox is the address of the shared mailbox an IMAP folder is
	// in, and SharedRole its role there; "" for the account's own folders.
	SharedMailbox string
	SharedRole    string
	// SharedMailboxName is the shared mailbox's name as the user or the
	// server gave it, "" when neither did.
	SharedMailboxName string
	// SharedMailboxStale reports an incomplete poll of this mailbox.
	SharedMailboxStale bool
}

// SharedRoleIsSpecial says whether a folder's role in its shared mailbox
// makes it one of that mailbox's own folders, such as its Inbox or Trash,
// or a folder that holds shared mailboxes. "" and "custom" are ordinary
// folders.
func SharedRoleIsSpecial(role string) bool {
	return role != "" && role != "custom"
}

// HasRole says whether the folder is one of its mailbox's own folders: one
// with a role in its account or, in a shared mailbox, in that mailbox.
// Those can't be renamed, deleted or hidden from the sidebar.
func (f Folder) HasRole() bool {
	return f.Role != "custom" || SharedRoleIsSpecial(f.SharedRole)
}

type Email struct {
	ID           string
	AccountID    string
	AccountColor string
	FolderID     string
	FolderRole   string
	// SearchLocation names the account and folder path on search results.
	SearchLocation string
	// SearchGroupStart marks a search result whose location differs from the
	// result before it, so the location shows once above each run.
	SearchGroupStart bool
	From             Contact
	To               []Contact
	CC               []Contact
	BCC              []Contact
	Subject          string
	Preview          string
	Body             template.HTML
	HTMLBody         string
	OriginalHTMLBody string
	TextBody         string
	Date             string
	DateWithTime     string
	DateFull         string
	ReceivedAt       time.Time // in the user's time zone; zero when unknown
	IsRead           bool
	IsStarred        bool
	FlagColor        keywords.FlagColor
	HasAttachment    bool
	// AttachmentCount counts this message's attachments, not inline images.
	AttachmentCount int
	Labels          []Label
	IsSelected      bool
	ThreadCount     int
	ThreadID        string
	// MultipleMailboxes means the conversation spans personal and shared
	// mailboxes or more than one shared mailbox of the same account.
	MultipleMailboxes bool
	// InSharedMailbox remains true for cached messages even when the
	// shared folder is no longer available to name in the account list.
	InSharedMailbox bool
	// ListID is the List-Id of mailing-list mail; empty on personal mail.
	ListID            string
	Attachments       []Attachment
	InternetMessageID string
	InReplyTo         string
	References        string
	IsDraft           bool
	// BodyCached says the body is stored here, and with it the attachments.
	BodyCached bool
}

type Contact struct {
	ID                    string
	Name                  string
	Email                 string
	EmailLabel            string
	AdditionalEmails      []string
	AdditionalEmailLabels []string
	Phone                 string
	PhoneLabel            string
	AdditionalPhones      []string
	AdditionalPhoneLabels []string
	Organization          string
	Title                 string
	Notes                 string
	Initials              string
	Source                string
	// StoredIn is the contact's home: "local", "account:<id>" or
	// "book:<id>". On a new contact it is where the contact goes to live.
	StoredIn  string
	IsManual  bool
	IsDeleted bool
	// TrashedAt is when the contact went to the Trash, and TrashPurgeAt when
	// it is deleted for good from there, formatted for showing.
	TrashedAt    string
	TrashPurgeAt string
	// DeletedFrom are the places, "account:<id>" or "book:<id>", that
	// deleted a contact with Gofer Sync on, while it waits to be resolved.
	DeletedFrom      []string
	MessageCount     int
	CreatedAt        string
	LastSeenAt       string
	UpdatedAt        string
	LastSeenSort     string
	CreatedSort      string
	UpdatedSort      string
	SaveTargets      []string
	AvatarHash       string
	AvatarStatus     string
	AvatarSource     string
	AvatarURL        string
	AvatarDataURL    string
	RemoveAvatar     bool
	GoferSyncEnabled bool
	SourceBooks      []ContactAddressBook
	SyncStatus       string
	SyncError        string
	SyncUpdatedAt    string
}

// FallbackName is what a contact is called when it has no name: its email
// address, or failing that its organization or phone number. Contacts don't
// need an email address.
func (c Contact) FallbackName() string {
	for _, value := range []string{c.Name, c.Email, c.Organization, c.Phone} {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// HasDetails reports whether a contact has something to identify it by: a
// name, email address, phone number or organization.
func (c Contact) HasDetails() bool {
	return c.FallbackName() != ""
}

type ContactSyncConfig struct {
	AccountID      string
	UserID         string
	Provider       string
	Enabled        bool
	BaseURL        string
	AddressBookURL string
	AddressBooks   []ContactAddressBook
	Username       string
	HasPassword    bool
	LastSyncToken  string
	LastError      string
	LastSuccessAt  string
	UpdatedAt      string
}

// CalendarSource describes one discovered provider calendar in account setup.
type CalendarSource struct {
	ID          string
	RemoteID    string
	Name        string
	Description string
	TimeZone    string
	Color       string
	AccessRole  string
	IsPrimary   bool
	IsSelected  bool
}

// CalendarSyncConfig describes the local Calendar source selection for one
// mailbox account. Provider authorization and discovery create the sources;
// this configuration controls whether selected sources appear in Calendar.
type CalendarSyncConfig struct {
	AccountID                   string
	UserID                      string
	Provider                    string
	CalDAVBaseURL               string
	CalDAVUsername              string
	CalDAVHasPassword           bool
	CalDAVUseAccountCredentials bool
	// Protocol is "jmap" when a JMAP account's calendars come over its own
	// JMAP connection, and "caldav" for an IMAP or JMAP account using CalDAV.
	Protocol            string
	Enabled             bool
	SourceCount         int
	SelectedSourceCount int
	Sources             []CalendarSource
	// CreateAccess is, for a Google or Microsoft account, whether its grant
	// lets Gofer make calendars; other accounts leave it empty.
	CreateAccess string
	// FoundNone is set, for the answer to a discovery only, when the server
	// has no calendars yet.
	FoundNone bool
	// FullAccess is set for a Google account that allowed Gofer to manage
	// all its calendars, not only the ones Gofer made.
	FullAccess bool
}

// What CalendarSyncConfig.CreateAccess says.
const (
	CalendarCreateAllowed        = "allowed"
	CalendarCreateNeedsReconnect = "reconnect"
)

type ContactAddressBook struct {
	ID            string `json:"id,omitempty"`
	AccountID     string `json:"account_id,omitempty"`
	AccountName   string `json:"account_name,omitempty"`
	Name          string `json:"name"`
	URL           string `json:"url"`
	Selected      bool   `json:"selected,omitempty"`
	Default       bool   `json:"default,omitempty"`
	LastSyncToken string `json:"-"`
}

// ContactTrashRetentionDays is how long a contact stays in the Trash before
// it is deleted for good.
const ContactTrashRetentionDays = 30

// ContactFilters narrows the contacts list. Source, StoredIn, SaveTarget and
// Activity each hold one value or several separated by commas: a contact
// matches a filter when it matches any of its values, and the list when it
// matches every filter.
type ContactFilters struct {
	// Trash lists the contacts in the Trash instead of the others.
	Trash bool
	// Unresolved lists the contacts with Gofer Sync on that one of their
	// places deleted, still to resolve, instead of the others.
	Unresolved bool
	Query      string
	WithEmail  bool // only contacts that can be written to, for address suggestions
	Source     string
	SaveTarget string
	// StoredIn keeps the contacts with a copy in this place: "local" for
	// Gofer Local, "account:<id>" or "book:<id>" for a copy on the account.
	StoredIn  string
	Activity  string
	View      string
	SortBy    string
	SortOrder string
}

// ContactOriginImported is the origin of a contact a vCard import created.
// A save sets it from Contact.Source; an existing contact keeps its own.
const ContactOriginImported = "imported"

// ContactFilterValues splits a contacts filter into its values, without
// blanks or repeats.
func ContactFilterValues(filter string) []string {
	var values []string
	seen := make(map[string]bool)
	for _, value := range strings.Split(filter, ",") {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		values = append(values, value)
	}
	return values
}

// ContactFilterHas says whether value is one of the filter's values.
func ContactFilterHas(filter, value string) bool {
	for _, have := range ContactFilterValues(filter) {
		if have == value {
			return true
		}
	}
	return false
}

type Label struct {
	ID           string
	AccountID    string
	Name         string
	Color        string
	ProviderID   string
	ProviderType string
	// Personal icon appearance is separate from the provider's badge classes in Color.
	AppearanceColor string
	IconStyle       string
	IsUnified       bool
	// Hidden is set for a tag the user took out of the sidebar's tags. Mail
	// keeps it, and every other place still offers it.
	Hidden bool
}

type Attachment struct {
	ID          int64
	Filename    string
	ContentType string
	SizeBytes   int64
	ContentID   string
	Inline      bool
	StoragePath string
}

type EmailPage struct {
	Emails []Email
	// Before is the row just before Emails in a search, which tells whether
	// the first of them starts a new location (Email.SearchGroupStart).
	Before            *Email
	TotalCount        int
	DisplayTotalCount int
	WindowStart       int
	WindowEnd         int
	NextCursor        string
	HasMore           bool
}

type EmailFilters struct {
	SearchScope     *MailSearchScope
	Unread          bool
	Starred         bool
	FlagColor       keywords.FlagColor
	Attachments     bool
	Read            bool
	NoAttach        bool
	HasTags         bool
	NoTags          bool
	ThreadsOnly     bool
	NoThreads       bool
	Participant     string
	From            string
	To              string
	RecipientType   string
	RecipientDomain string
	Subject         string
	Body            string
	FromDomain      string
	Attachment      string
	AttachmentType  string
	AttachmentExt   string
	MinSizeBytes    int64
	MaxSizeBytes    int64
	Tag             string
	AccountID       string
	TagAccountID    string
	TagProviderID   string
	TagProviderType string
	Query           string
	After           string
	Before          string
	SortBy          string
	SortOrder       string
	// ByMessage lists each message on its own row instead of each
	// conversation once. It is how the list is shown, not a filter.
	ByMessage bool
	// KeepRead are messages read while the Unread filter was on. Their rows
	// stay in that list until the filters change, so a message opened there
	// is marked read without leaving the list under the reader.
	KeepRead []int64
	// RetiredFlagLabel identifies an old keyword filter that needs a replacement.
	RetiredFlagLabel string
}

type ThreadItem struct {
	ID            string
	AccountID     string
	AccountColor  string
	From          Contact
	To            []Contact
	CC            []Contact
	BCC           []Contact
	Subject       string
	Preview       string
	TextBody      string
	Date          string
	DateWithTime  string
	DateFull      string
	IsRead        bool
	IsStarred     bool
	FlagColor     keywords.FlagColor
	IsDraft       bool
	HasAttachment bool
	FolderName    string
	FolderID      string
	FolderRole    string
	// InSharedMailbox follows the copy selected for this row, including in scoped searches.
	InSharedMailbox bool
	// ElsewhereFolder names the folder the message is filed in when an
	// expanded conversation's list isn't that folder, like Sent in Inbox.
	ElsewhereFolder   string
	Labels            []Label
	Attachments       []Attachment
	InternetMessageID string
	// NormalizedMessageID is the Message-ID the recipients have, without its
	// brackets. A provider may have given it when sending.
	NormalizedMessageID string
	References          string
	ReceivedAt          time.Time
	// OtherPart is set for a message of the conversation's part in another
	// account, when it is split between a mail account and Local folders.
	// What is done to the whole conversation leaves it alone.
	OtherPart bool
	// BodyCached says the body is stored here, and with it the attachments.
	BodyCached bool
}

type ComposeRequest struct {
	AccountID  string `json:"account_id"`
	To         string `json:"to"`
	CC         string `json:"cc"`
	Bcc        string `json:"bcc"`
	Subject    string `json:"subject"`
	Body       string `json:"body"`
	InReplyTo  string `json:"in_reply_to"`
	References string `json:"references"`
}

type SendResult int

const (
	SendSuccess SendResult = iota
	SendFailed
	SendAmbiguous
)
