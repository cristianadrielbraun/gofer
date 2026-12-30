package views

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/cristianadrielbraun/gofer/internal/models"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

type CalendarDay struct {
	Date      time.Time
	DayNumber int
	ISODate   string
	InMonth   bool
	IsToday   bool
	IsWeekend bool
}

type CalendarWeek struct {
	Days []CalendarDay
}

type CalendarMonthData struct {
	View             string
	DateKey          string
	PeriodKey        string
	Month            time.Time
	MonthKey         string
	PreviousMonthKey string
	NextMonthKey     string
	TodayMonthKey    string
	TodayDateKey     string
	Weeks            []CalendarWeek
	Events           []CalendarEvent
	SyncMessage      string
	SyncError        bool
	HasSources       bool
	AllSourcesHidden bool
	AutoSync         bool
	Syncing          bool
	SyncPaused       bool // Every calendar belongs to an account whose sync is paused.
	PendingSources   int
	LastSyncedAt     *time.Time
	SyncSourcesJSON  string
	Loading          bool // Presentation only; never starts provider sync or shows empty results.
}

func calendarLoadingData(view string, uiSettings map[string]string) CalendarMonthData {
	location := time.Local
	if timezone := uiSettings["timezone"]; timezone != "" && timezone != "local" {
		if configured, err := time.LoadLocation(timezone); err == nil {
			location = configured
		}
	}
	at := time.Now().In(location)
	data := NewCalendarData(view, at, i18n.ParseWeekStart(uiSettings[i18n.WeekStartSettingKey]))
	data.Loading = true
	return data
}

type CalendarEvent struct {
	ID             string
	SourceID       string
	SourceHidden   bool
	SourceName     string
	SourceColor    string
	Summary        string
	Location       string
	Meeting        string // The online meeting's service, such as "Google Meet", if any
	MeetingLink    string // The meeting's link as Location holds it, if it does
	Status         string
	ResponseStatus string
	AllDay         bool
	StartDate      string
	EndDate        string
	StartAt        *time.Time
	EndAt          *time.Time
	// Movable events can be dragged to a new time; an Occurrence moves alone,
	// leaving the rest of its series.
	Movable    bool
	Occurrence bool
}

// NewCalendarMonthData lays out the month holding at as whole weeks that
// begin on weekStart, with the neighbouring months' days filling the first
// and last ones. A zero at is now.
func NewCalendarMonthData(at time.Time, weekStart time.Weekday) CalendarMonthData {
	if at.IsZero() {
		at = time.Now()
	}
	location := at.Location()
	month := time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, location)
	today := time.Now().In(location)
	monthKey := month.Format("2006-01")

	leadingDays := calendarDaysIntoWeek(month, weekStart)
	daysInMonth := time.Date(month.Year(), month.Month()+1, 0, 0, 0, 0, 0, location).Day()
	cellCount := leadingDays + daysInMonth
	weekCount := (cellCount + 6) / 7
	weeks := make([]CalendarWeek, 0, weekCount)

	for weekIndex := 0; weekIndex < weekCount; weekIndex++ {
		week := CalendarWeek{Days: make([]CalendarDay, 0, 7)}
		for dayIndex := 0; dayIndex < 7; dayIndex++ {
			cellIndex := weekIndex*7 + dayIndex
			date := month.AddDate(0, 0, cellIndex-leadingDays)
			inMonth := date.Month() == month.Month()
			week.Days = append(week.Days, CalendarDay{
				Date:      date,
				DayNumber: date.Day(),
				ISODate:   date.Format("2006-01-02"),
				InMonth:   inMonth,
				IsToday:   sameCalendarDate(date, today),
				IsWeekend: date.Weekday() == time.Saturday || date.Weekday() == time.Sunday,
			})
		}
		weeks = append(weeks, week)
	}

	return CalendarMonthData{
		View:             "month",
		DateKey:          at.Format("2006-01-02"),
		PeriodKey:        monthKey,
		Month:            month,
		MonthKey:         monthKey,
		PreviousMonthKey: month.AddDate(0, -1, 0).Format("2006-01"),
		NextMonthKey:     month.AddDate(0, 1, 0).Format("2006-01"),
		TodayMonthKey:    today.Format("2006-01"),
		TodayDateKey:     today.Format("2006-01-02"),
		Weeks:            weeks,
	}
}

// calendarDaysIntoWeek counts the days from the start of date's week to date,
// in a week that begins on weekStart.
func calendarDaysIntoWeek(date time.Time, weekStart time.Weekday) int {
	return (int(date.Weekday()) - int(weekStart) + 7) % 7
}

func sameCalendarDate(left, right time.Time) bool {
	return left.Year() == right.Year() && left.Month() == right.Month() && left.Day() == right.Day()
}

func calendarMonthURL(monthKey string) string {
	values := url.Values{}
	if strings.TrimSpace(monthKey) != "" {
		values.Set("month", strings.TrimSpace(monthKey))
	}
	if query := values.Encode(); query != "" {
		return "/calendar?" + query
	}
	return "/calendar"
}

// calendarPeriodLabel is the calendar's title: the month, the day shown, or
// the first and last of the days on screen.
func calendarPeriodLabel(ctx context.Context, month CalendarMonthData) string {
	dates := i18n.Dates(ctx)
	if month.View == "day" {
		if date, err := time.ParseInLocation("2006-01-02", month.DateKey, month.Month.Location()); err == nil {
			return dates.LongDate(date)
		}
	}
	if calendarTimelineView(month.View) && len(month.Weeks) > 0 && len(month.Weeks[0].Days) > 0 {
		days := month.Weeks[0].Days
		return dates.DateRange(days[0].Date, days[len(days)-1].Date)
	}
	return dates.MonthYear(month.Month)
}

func calendarDayLabel(ctx context.Context, day CalendarDay) string {
	if !day.InMonth {
		return i18n.T(ctx, "calendar.day_outside_month", "date", i18n.Dates(ctx).LongDate(day.Date))
	}
	return i18n.Dates(ctx).LongDate(day.Date)
}

func calendarDayClass(day CalendarDay) string {
	classes := "relative flex min-h-0 min-w-0 flex-col overflow-hidden border-r border-b border-border/70 bg-background p-1.5 sm:p-2 transition-colors data-[calendar-day-selected=true]:bg-primary/10 data-[calendar-day-selected=true]:ring-2 data-[calendar-day-selected=true]:ring-inset data-[calendar-day-selected=true]:ring-primary"
	if !day.InMonth {
		return classes + " bg-muted/20 text-muted-foreground/45"
	}
	if day.IsWeekend {
		classes += " bg-muted/[0.08]"
	}
	if day.IsToday {
		classes += " bg-primary/[0.045]"
	}
	return classes + " hover:bg-accent/35"
}

func calendarDayNumberClass(day CalendarDay) string {
	classes := "inline-flex size-6 sm:size-7 items-center justify-center rounded-full text-xs font-semibold tabular-nums"
	if day.IsToday {
		return classes + " bg-primary text-primary-foreground shadow-sm"
	}
	if !day.InMonth {
		return classes + " text-muted-foreground/45"
	}
	return classes + " text-foreground"
}

func calendarEventsForDay(day CalendarDay, events []CalendarEvent) []CalendarEvent {
	dayStart := time.Date(day.Date.Year(), day.Date.Month(), day.Date.Day(), 0, 0, 0, 0, day.Date.Location())
	dayEnd := dayStart.AddDate(0, 0, 1)
	var result []CalendarEvent
	for _, event := range events {
		if event.AllDay {
			startDate := strings.TrimSpace(event.StartDate)
			endDate := strings.TrimSpace(event.EndDate)
			if startDate != "" && endDate != "" && startDate < dayEnd.Format("2006-01-02") && endDate > dayStart.Format("2006-01-02") {
				result = append(result, event)
			}
			continue
		}
		if event.StartAt != nil && event.EndAt != nil && event.StartAt.Before(dayEnd.UTC()) &&
			(event.EndAt.After(dayStart.UTC()) || (event.StartAt.Equal(*event.EndAt) && !event.StartAt.Before(dayStart.UTC()))) {
			result = append(result, event)
		}
	}
	return result
}

// calendarDaySourceDots returns the first event of each calendar that has events on
// the day, in order. Small screens mark busy days with one dot per calendar.
func calendarDaySourceDots(events []CalendarEvent) []CalendarEvent {
	seen := make(map[string]bool, len(events))
	var result []CalendarEvent
	for _, event := range events {
		if seen[event.SourceID] {
			continue
		}
		seen[event.SourceID] = true
		result = append(result, event)
	}
	return result
}

// calendarAgendaEvents lists every event in the open view, past ones included: the
// month grid with its leading and trailing days, or the week. The view's events are
// already loaded for exactly those days.
func calendarAgendaEvents(month CalendarMonthData) []CalendarEvent {
	var result []CalendarEvent
	for _, event := range month.Events {
		if !event.SourceHidden {
			result = append(result, event)
		}
	}
	return result
}

func calendarEventTimestamp(at *time.Time) string {
	if at == nil {
		return ""
	}
	return at.Format(time.RFC3339)
}

type calendarMonthCandidate struct {
	Event   CalendarEvent
	Visible bool
}

func calendarMonthCandidates(events []CalendarEvent) []calendarMonthCandidate {
	result := make([]calendarMonthCandidate, 0, len(events))
	visible := 0
	for _, event := range events {
		show := !event.SourceHidden && visible < 3
		if !event.SourceHidden {
			visible++
		}
		result = append(result, calendarMonthCandidate{Event: event, Visible: show})
	}
	return result
}

func calendarVisibleEventCount(events []CalendarEvent) int {
	count := 0
	for _, event := range events {
		if !event.SourceHidden {
			count++
		}
	}
	return count
}

func calendarSourceDisplayName(ctx context.Context, source models.AccountCalendarSource) string {
	if name := strings.TrimSpace(source.Name); name != "" {
		return name
	}
	return i18n.T(ctx, "calendar.untitled_calendar")
}

func calendarEventSummary(ctx context.Context, event CalendarEvent) string {
	if summary := strings.TrimSpace(event.Summary); summary != "" {
		return summary
	}
	return i18n.T(ctx, "calendar.untitled_event")
}

func calendarEventColorStyle(event CalendarEvent) string {
	color := strings.TrimSpace(event.SourceColor)
	if color == "" {
		return "background-color: var(--primary);"
	}
	return "background-color: " + accountColorValue(color) + ";"
}

func calendarEventTimeLabel(ctx context.Context, event CalendarEvent, location *time.Location) string {
	if event.AllDay {
		return i18n.T(ctx, "calendar.all_day")
	}
	if event.StartAt == nil {
		return ""
	}
	return i18n.Dates(ctx).Time(event.StartAt.In(location))
}

func calendarEventAgendaDateLabel(ctx context.Context, event CalendarEvent, location *time.Location) string {
	if event.AllDay {
		if parsed, err := time.ParseInLocation("2006-01-02", event.StartDate, location); err == nil {
			return i18n.Dates(ctx).WeekdayShortDate(parsed)
		}
		return event.StartDate
	}
	if event.StartAt == nil {
		return ""
	}
	return i18n.Dates(ctx).WeekdayShortDate(event.StartAt.In(location))
}

func calendarEventAgendaTimeLabel(ctx context.Context, event CalendarEvent, location *time.Location) string {
	if event.AllDay {
		return i18n.T(ctx, "calendar.all_day")
	}
	if event.StartAt == nil {
		return ""
	}
	dates := i18n.Dates(ctx)
	if event.EndAt == nil || event.EndAt.Equal(*event.StartAt) {
		return dates.Time(event.StartAt.In(location))
	}
	return dates.TimeRange(event.StartAt.In(location), event.EndAt.In(location))
}

func calendarEventMeta(event CalendarEvent) string {
	source := strings.TrimSpace(event.SourceName)
	location := strings.TrimSpace(event.Location)
	// Outlook puts "Microsoft Teams Meeting" in the location itself; Google
	// leaves it empty, so name the meeting there instead. A link that is in
	// the location gives way to its service's name, which says as much.
	if location == "" {
		location = event.Meeting
	} else if event.MeetingLink != "" {
		location = strings.Replace(location, event.MeetingLink, event.Meeting, 1)
	}
	if source == "" {
		return location
	}
	if location == "" {
		return source
	}
	return source + " · " + location
}

func calendarAgendaStatusClass(month CalendarMonthData) string {
	if month.Syncing {
		return "flex items-center gap-2 text-xs font-semibold text-foreground"
	}
	if month.SyncError {
		return "flex items-center gap-2 text-xs font-semibold text-destructive"
	}
	return "flex items-center gap-2 text-xs font-semibold text-foreground"
}

func calendarAgendaStatusDotClass(month CalendarMonthData) string {
	if month.Syncing {
		return "size-2 rounded-full bg-primary animate-pulse"
	}
	if month.SyncError {
		return "size-2 rounded-full bg-destructive"
	}
	if !month.SyncPaused && month.LastSyncedAt != nil && month.PendingSources == 0 {
		return "size-2 rounded-full bg-emerald-500"
	}
	return "size-2 rounded-full bg-muted-foreground/50"
}

func calendarSyncMessageClass(month CalendarMonthData) string {
	if month.Syncing {
		return "inline-flex items-center gap-1.5 text-muted-foreground"
	}
	if month.SyncError {
		return "inline-flex items-center gap-1.5 text-destructive"
	}
	if !month.SyncPaused && month.LastSyncedAt != nil && month.PendingSources == 0 {
		return "inline-flex items-center gap-1.5 text-emerald-700 dark:text-emerald-300"
	}
	return "inline-flex items-center gap-1.5 text-muted-foreground"
}

func calendarSyncMessage(ctx context.Context, month CalendarMonthData) string {
	if month.Syncing {
		return i18n.T(ctx, "calendar.status.refreshing_all")
	}
	if month.SyncPaused && !month.SyncError {
		return i18n.T(ctx, "sync.paused")
	}
	if month.SyncMessage != "" {
		return month.SyncMessage
	}
	if month.LastSyncedAt != nil && month.PendingSources == 0 {
		return i18n.T(ctx, "calendar.status.last_synced", "time", i18n.Dates(ctx).Time(month.LastSyncedAt.In(month.Month.Location())))
	}
	if month.HasSources {
		return i18n.T(ctx, "calendar.status.waiting_first")
	}
	return i18n.T(ctx, "calendar.status.choose_calendars")
}

func calendarSourceSyncTitle(ctx context.Context, source models.AccountCalendarSource) string {
	switch source.SyncState {
	case "syncing":
		return i18n.T(ctx, "calendar.status.refreshing_one")
	case "failed":
		return i18n.T(ctx, "calendar.status.failed", "error", i18n.ServerText(ctx, source.SyncError))
	case "ok":
		if source.LastSyncedAt != "" && source.SyncError != "" {
			return i18n.T(ctx, "calendar.status.unread_events", "time", source.LastSyncedAt, "events", source.SyncError)
		}
		if source.LastSyncedAt != "" {
			return i18n.T(ctx, "calendar.status.last_synced", "time", source.LastSyncedAt)
		}
	}
	return i18n.T(ctx, "calendar.status.waiting_first")
}

func calendarAccountName(ctx context.Context, account models.Account) string {
	if name := strings.TrimSpace(account.Name); name != "" {
		return name
	}
	if email := strings.TrimSpace(account.Email); email != "" {
		return email
	}
	return i18n.T(ctx, "calendar.connected_account")
}

func calendarConfiguredAccounts(accounts []models.Account) []models.Account {
	configured := make([]models.Account, 0, len(accounts))
	for _, account := range accounts {
		// Local folders hold only subscriptions, listed apart.
		if account.IsDeleting || account.Provider == "local" || (!account.CalendarSyncEnabled && len(account.OtherCalendarSources) == 0) {
			continue
		}
		configured = append(configured, account)
	}
	return configured
}

// calendarManageState is whether the account may rename and delete a
// calendar from Gofer: "ok"; "access" for a Google calendar it owns but Gofer
// didn't create, which needs full calendar access; or "owner" for one only
// its owner can change, such as a calendar shared with it or subscribed to.
// A Google calendar it doesn't own is "personal" instead: Gofer can rename it
// or remove it just in the account's own calendar list, as Google Calendar
// does, which also needs full calendar access ("personal-access").
func calendarManageState(account models.Account, source models.AccountCalendarSource) string {
	role := strings.ToLower(strings.TrimSpace(source.AccessRole))
	switch source.Provider {
	case "gmail":
		if role != "owner" {
			if account.CalendarFullAccess {
				return "personal"
			}
			return "personal-access"
		}
		if account.CalendarFullAccess || source.CreatedInGofer {
			return "ok"
		}
		return "access"
	case "outlook":
		if role != "" && role != "owner" {
			return "owner"
		}
	default:
		if role == "reader" || role == "freebusyreader" {
			return "owner"
		}
	}
	return "ok"
}

// calendarPersonalItemClass greys out a just-for-you item that first needs
// full calendar access.
func calendarPersonalItemClass(state string) string {
	if state == "personal-access" {
		return "justify-start gap-2 text-muted-foreground opacity-70"
	}
	return "justify-start gap-2"
}

// calendarPersonalItemAttributes are a just-for-you Rename or Remove's
// attributes: the change itself, or, without full calendar access, the offer
// to allow it.
func calendarPersonalItemAttributes(state, action string, account models.Account, source models.AccountCalendarSource, name string) templ.Attributes {
	attributes := templ.Attributes{
		"type": "button", "data-calendar-source-name": name,
		"data-calendar-account-email": account.Email, "data-calendar-account-name": account.Name,
	}
	if state == "personal-access" {
		attributes["aria-disabled"] = "true"
		attributes["data-calendar-source-needs-access"] = action
	} else {
		attributes["data-calendar-source-"+action] = source.ID
	}
	return attributes
}

// calendarColorNote says why only Gofer would show a color picked for a
// synced calendar: "google_access" for a Google account that hasn't allowed
// Gofer full calendar access, which changing its calendar list needs,
// or "reconnect" for a Microsoft account whose sign-in can't change its
// calendars until it is reconnected. It is empty when the provider takes
// the color too, as far as Gofer can tell before trying.
func calendarColorNote(account models.Account, source models.AccountCalendarSource) string {
	switch source.Provider {
	case "gmail":
		if account.CalendarFullAccess {
			return ""
		}
		return "google_access"
	case "outlook":
		if account.CalendarCreateNeedsReconnect {
			return "reconnect"
		}
		return ""
	}
	return ""
}

// calendarColorItemAttributes are a synced calendar's Color… item, with
// what the color picker shows for it.
func calendarColorItemAttributes(ctx context.Context, account models.Account, source models.AccountCalendarSource) templ.Attributes {
	return templ.Attributes{
		"type":                         "button",
		"data-calendar-source-color":   source.ID,
		"data-calendar-source-name":    calendarSourceDisplayName(ctx, source),
		"data-calendar-color":          strings.TrimSpace(source.Color),
		"data-calendar-color-in-gofer": strconv.FormatBool(source.ColorInGoferOnly),
		"data-calendar-color-note":     calendarColorNote(account, source),
		"data-calendar-account-email":  account.Email,
		"data-calendar-account-name":   account.Name,
	}
}

// calendarSourceHome names where a calendar lives, for saying what deleting
// it deletes from.
func calendarSourceHome(ctx context.Context, source models.AccountCalendarSource) string {
	switch source.Provider {
	case "gmail":
		return "Google Calendar"
	case "outlook":
		return "Outlook"
	case "jmap":
		return i18n.T(ctx, "calendar.home.jmap")
	}
	return i18n.T(ctx, "calendar.home.caldav")
}

func calendarAccountProviderLabel(account models.Account) string {
	switch strings.ToLower(strings.TrimSpace(account.Provider)) {
	case "gmail":
		return "Google"
	case "outlook":
		return "Microsoft"
	case "imap":
		return "IMAP"
	case "jmap":
		return "JMAP"
	case "dav":
		return "CalDAV"
	default:
		provider := strings.TrimSpace(account.Provider)
		if provider == "" {
			return "Mailbox"
		}
		return strings.ToUpper(provider[:1]) + provider[1:]
	}
}

// calendarMoveAttributes marks an event that can be dragged to a new time,
// with what the page needs to move it: its id, scope and current times.
func calendarMoveAttributes(event CalendarEvent) templ.Attributes {
	if !event.Movable {
		return templ.Attributes{}
	}
	return templ.Attributes{
		"data-calendar-move":            event.ID,
		"data-calendar-move-occurrence": strconv.FormatBool(event.Occurrence),
		"data-calendar-move-start":      calendarEventTimestamp(event.StartAt),
		"data-calendar-move-end":        calendarEventTimestamp(event.EndAt),
	}
}

// calendarTransferProvider says whether Gofer can import into and export a
// calendar of the provider.
func calendarTransferProvider(provider string) bool {
	switch provider {
	case "caldav", "jmap", "gmail", "outlook":
		return true
	}
	return false
}

// calendarTransferCalendars are the synced calendars of the accounts that
// Gofer can import into (writable only) and export.
func calendarTransferCalendars(ctx context.Context, accounts []models.Account, writable bool) []calendarTransferChoice {
	var choices []calendarTransferChoice
	for _, account := range calendarConfiguredAccounts(accounts) {
		for _, source := range account.CalendarSources {
			if !calendarTransferProvider(source.Provider) {
				continue
			}
			if writable && !calendarTransferWritable(source) {
				continue
			}
			choices = append(choices, calendarTransferChoice{Value: "source:" + source.ID, Label: calendarAccountName(ctx, account) + " / " + calendarSourceDisplayName(ctx, source), SourceID: source.ID})
		}
	}
	return choices
}

// calendarTransferWritable says whether Gofer can import into a calendar:
// one the account owns or can write to, or whose role it doesn't know.
func calendarTransferWritable(source models.AccountCalendarSource) bool {
	role := strings.ToLower(strings.TrimSpace(source.AccessRole))
	return role == "" || role == "unknown" || role == "owner" || role == "writer"
}

// calendarTransferNewTargets are the accounts that sync calendars, where an
// import can make a new calendar.
func calendarTransferNewTargets(ctx context.Context, accounts []models.Account) []calendarTransferChoice {
	var choices []calendarTransferChoice
	for _, account := range calendarConfiguredAccounts(accounts) {
		syncs := false
		for _, list := range [][]models.AccountCalendarSource{account.CalendarSources, account.OtherCalendarSources} {
			for _, source := range list {
				syncs = syncs || calendarTransferProvider(source.Provider)
			}
		}
		if syncs {
			name := calendarAccountName(ctx, account)
			choice := calendarTransferChoice{Value: "account:" + account.ID, Label: i18n.T(ctx, "calendar.transfer.new_in", "account", name)}
			if account.CalendarCreateNeedsReconnect {
				// Its sign-in can't make calendars until it is reconnected.
				choice.Label = i18n.T(ctx, "calendar.transfer.new_in_reconnect", "account", name)
				choice.Disabled = true
			}
			choices = append(choices, choice)
		}
	}
	return choices
}

// calendarTransferChoice is one option in the import or export dialog.
type calendarTransferChoice struct {
	Value, Label, SourceID string
	Disabled               bool
}

// calendarImportTarget is what the import dialog offers first: the first
// calendar, else the first new calendar it can make, else nothing.
func calendarImportTarget(calendars, targets []calendarTransferChoice) string {
	if len(calendars) > 0 {
		return calendars[0].Value
	}
	for _, target := range targets {
		if !target.Disabled {
			return target.Value
		}
	}
	return ""
}

// calendarTransferLabel names the choice with value, or is empty.
func calendarTransferLabel(choices []calendarTransferChoice, value string) string {
	for _, choice := range choices {
		if choice.Value == value {
			return choice.Label
		}
	}
	return ""
}

// calendarSubscriptions are the synced subscriptions to calendar feeds,
// which belong to Local folders, and that account.
func calendarSubscriptions(accounts []models.Account) ([]models.AccountCalendarSource, models.Account) {
	for _, account := range accounts {
		if account.Provider != "local" || account.IsDeleting {
			continue
		}
		var sources []models.AccountCalendarSource
		for _, source := range account.CalendarSources {
			if source.Provider == "ics" {
				sources = append(sources, source)
			}
		}
		return sources, account
	}
	return nil, models.Account{}
}

// calendarSubscriptionEditAttributes open the subscription dialog filled in
// with a subscription's settings.
func calendarSubscriptionEditAttributes(source models.AccountCalendarSource) templ.Attributes {
	return templ.Attributes{
		"type":                               "button",
		"data-calendar-subscription-edit":    source.ID,
		"data-calendar-subscription-url":     source.SubscriptionURL,
		"data-calendar-subscription-name":    source.Name,
		"data-calendar-subscription-color":   source.Color,
		"data-calendar-subscription-minutes": strconv.Itoa(source.RefreshMinutes),
	}
}

func calendarSubscriptionRefreshChoices() []int { return models.CalendarSubscriptionRefreshChoices }

func calendarSubscriptionDefaultRefresh() int { return models.CalendarSubscriptionDefaultRefresh }

// calendarSubscriptionRefreshLabel names a refresh interval: "Every 15
// minutes", "Every hour", "Every 6 hours".
func calendarSubscriptionRefreshLabel(ctx context.Context, minutes int) string {
	switch {
	case minutes < 60:
		return i18n.N(ctx, "calendar.subscription.every_minutes", minutes, "count", i18n.Number(ctx, minutes))
	case minutes == 1440:
		return i18n.T(ctx, "calendar.subscription.every_day")
	default:
		return i18n.N(ctx, "calendar.subscription.every_hours", minutes/60, "count", i18n.Number(ctx, minutes/60))
	}
}

// calendarExportSource is the calendar the export dialog offers first, or
// empty when there is none.
func calendarExportSource(calendars []calendarTransferChoice) string {
	if len(calendars) == 0 {
		return ""
	}
	return calendars[0].SourceID
}
