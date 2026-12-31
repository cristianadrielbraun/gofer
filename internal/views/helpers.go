package views

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"io"
	"math/rand"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/assets"
	"github.com/cristianadrielbraun/gofer/components/calendar"
	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/themebuilder"
	"github.com/cristianadrielbraun/gofer/internal/themecolors"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

type unifiedFolderOption struct {
	ID   string
	Name string
	Icon string
}

func unifiedFolderOptions() []unifiedFolderOption {
	var options []unifiedFolderOption
	for _, folder := range models.VirtualFolders() {
		if folder.ID != "scheduled" {
			options = append(options, unifiedFolderOption{folder.ID, folder.Name, folder.Icon})
		}
	}
	return options
}

// DefaultMailFolder is the folder the mail page opens when none is asked
// for: the unified Inbox while the sidebar shows it, else the first folder of
// the first account the sidebar shows.
func DefaultMailFolder(accounts []models.Account, settings map[string]string) string {
	if uiSettingGet(settings, "unified_folders_enabled", "true") != "false" {
		for _, folder := range unifiedFolders(accounts, settings) {
			if folder.ID == "inbox" {
				return "inbox"
			}
		}
	}
	for _, account := range accounts {
		if account.EmailSyncEnabled && !account.IsDeleting && !account.Hidden && len(account.Folders) > 0 {
			return account.Folders[0].ID
		}
	}
	return "inbox"
}

// unifiedFolderOptionsInOrder lists the unified folders in the order the
// sidebar shows them.
func unifiedFolderOptionsInOrder(settings map[string]string) []unifiedFolderOption {
	options := unifiedFolderOptions()
	sortByOrderSetting(options, settings, func(o unifiedFolderOption) string { return models.VirtualFolderOrderKey(o.ID) })
	return options
}

// virtualFolderAppearance is also used by Settings for hidden views.
func virtualFolderAppearance(id string, settings map[string]string) models.Folder {
	folder, _ := models.VirtualFolderAppearance(id, settings)
	return folder
}

func unifiedFolderSettingKey(folderID string) string {
	return "unified_folder_" + strings.TrimSpace(folderID) + "_enabled"
}

func unifiedFolderAccountSettingKey(folderID, accountID string) string {
	return "unified_folder_" + strings.TrimSpace(folderID) + "_account_" + strings.TrimSpace(accountID) + "_enabled"
}

func unifiedFolderEnabled(settings map[string]string, folderID string) bool {
	return uiSettingGet(settings, unifiedFolderSettingKey(folderID), "true") != "false"
}

func unifiedFolderAccountEnabled(settings map[string]string, folderID, accountID string) bool {
	return uiSettingGet(settings, unifiedFolderAccountSettingKey(folderID, accountID), "true") != "false"
}

// folderDisplayName names a folder as the sidebar does: a unified one,
// Scheduled, or an account's own.
func folderDisplayName(ctx context.Context, accounts []models.Account, folderID string) string {
	for _, folder := range models.VirtualFolders() {
		if folder.ID == folderID {
			return i18n.FolderName(ctx, folder.Role, folder.Name)
		}
	}
	if folder, ok := mailFolderByID(accounts, folderID); ok {
		return i18n.FolderName(ctx, folder.Role, folder.Name)
	}
	return i18n.T(ctx, "folder.inbox")
}

func mailRoleIsSpam(role string) bool {
	role = strings.TrimSpace(strings.ToLower(role))
	return role == "spam" || role == "junk"
}

func mailFolderIDIsSpam(folderID string, accounts []models.Account) bool {
	if strings.TrimSpace(folderID) == "spam" {
		return true
	}
	folder, ok := mailFolderByID(accounts, folderID)
	return ok && (mailRoleIsSpam(folder.Role) || (folder.SharedMailbox != "" && mailRoleIsSpam(folder.SharedRole)))
}

// mailFolderByID finds an account's folder by id, at any depth, as a shared
// mailbox's folders sit inside the folder that holds them.
func mailFolderByID(accounts []models.Account, folderID string) (models.Folder, bool) {
	var find func([]models.Folder) (models.Folder, bool)
	find = func(folders []models.Folder) (models.Folder, bool) {
		for _, folder := range folders {
			if folder.ID == folderID {
				return folder, true
			}
			if found, ok := find(folder.Children); ok {
				return found, true
			}
		}
		return models.Folder{}, false
	}
	for _, account := range accounts {
		if folder, ok := find(account.Folders); ok {
			return folder, true
		}
	}
	return models.Folder{}, false
}

func mailEmailIsSpam(email *models.Email) bool {
	if email == nil {
		return false
	}
	return email.FolderID == "spam" || mailRoleIsSpam(email.FolderRole)
}

func mailRoleIsArchive(role string) bool {
	return strings.TrimSpace(strings.ToLower(role)) == "archive"
}

func mailFolderIDIsArchive(folderID string, accounts []models.Account) bool {
	if strings.TrimSpace(folderID) == "archive" {
		return true
	}
	for _, account := range accounts {
		for _, folder := range account.Folders {
			if folder.ID == folderID && mailRoleIsArchive(folder.Role) {
				return true
			}
		}
	}
	return false
}

func mailEmailIsArchived(email *models.Email) bool {
	return email != nil && (email.FolderID == "archive" || mailRoleIsArchive(email.FolderRole))
}

// MailLabelOption is a label in the Labels dialog, with how many of the
// emails have it.
type MailLabelOption struct {
	Name      string
	State     string
	FlagColor keywords.FlagColor
}

const (
	MailLabelOnAll  = "all"
	MailLabelOnSome = "some"
	MailLabelOnNone = "none"
)

type mailMoveTarget struct {
	Folder models.Folder
	Depth  int
}

// mailMoveTargets flattens an account's folder tree for the Move to dialog,
// leaving out Starred, which is not a place.
func mailMoveTargets(folders []models.Folder) []mailMoveTarget {
	var targets []mailMoveTarget
	var walk func([]models.Folder, int)
	walk = func(folders []models.Folder, depth int) {
		for _, folder := range folders {
			if folder.Role != "starred" {
				targets = append(targets, mailMoveTarget{Folder: folder, Depth: depth})
			}
			walk(folder.Children, depth+1)
		}
	}
	walk(folders, 0)
	return targets
}

// mailMoveAccountProblem says why another account can't take an email from
// the Move dialog, or nothing when it can.
func mailMoveAccountProblem(ctx context.Context, account models.Account, own bool) string {
	switch {
	case own:
		return ""
	case account.ReconnectPending:
		return i18n.T(ctx, "mail.move.needs_password")
	}
	return ""
}

// mailMoveAccountNote is what the Move dialog says beside an account's name:
// why it can't be picked, that it keeps mail on this device only, or that
// it is another account than the email's.
func mailMoveAccountNote(ctx context.Context, account models.Account, own bool, problem string) string {
	switch {
	case problem != "":
		return problem
	case accountIsLocalFolders(account):
		return i18n.T(ctx, "mail.move.local_only")
	case !own:
		return i18n.T(ctx, "mail.move.other_account")
	}
	return ""
}

// mailMoveIndent indents a Move dialog row by its depth in the folder tree.
func mailMoveIndent(depth int) string {
	return fmt.Sprintf("padding-left: %.2frem", 0.625+float64(depth)*1.25)
}

// mailMoveTakesOtherAccounts reports whether a folder can take email from
// another account. Gmail and Outlook only take drafts made as drafts.
func mailMoveTakesOtherAccounts(account models.Account, folder models.Folder) bool {
	return !((account.Provider == "gmail" || account.Provider == "outlook") && folder.Role == "drafts")
}

func mailRoleIsTrash(role string) bool {
	return strings.TrimSpace(strings.ToLower(role)) == "trash"
}

func mailFolderIDIsTrash(folderID string, accounts []models.Account) bool {
	if strings.TrimSpace(folderID) == "trash" {
		return true
	}
	folder, ok := mailFolderByID(accounts, folderID)
	return ok && (mailRoleIsTrash(folder.Role) || (folder.SharedMailbox != "" && mailRoleIsTrash(folder.SharedRole)))
}

func mailEmailIsTrash(email *models.Email) bool {
	return email != nil && (email.FolderID == "trash" || mailRoleIsTrash(email.FolderRole))
}

func mailThreadItemIsTrash(item *models.ThreadItem) bool {
	return item != nil && mailRoleIsTrash(item.FolderRole)
}

func mailDeleteActionClass(size, normal string, permanent bool) string {
	if permanent {
		return size + " border border-red-500/35 bg-red-500/12 text-red-700 shadow-[0_1px_2px_rgba(0,0,0,0.04)] hover:bg-red-500/20 hover:text-red-800 dark:border-red-300/20 dark:bg-red-300/10 dark:text-red-300 dark:hover:text-red-200"
	}
	return size + " " + normal
}

func mailArchiveSelectionLabel(ctx context.Context, unarchive bool) string {
	if unarchive {
		return i18n.T(ctx, "mail.selection.unarchive")
	}
	return i18n.T(ctx, "mail.selection.archive")
}

func mailHiddenClass(class string, hidden bool) string {
	if hidden {
		return strings.TrimSpace(class + " hidden")
	}
	return class
}

// menuDestructiveClass gives a menu item that deletes the red highlight the
// account menu's Delete has, instead of the ordinary one.
const menuDestructiveClass = "hover:bg-destructive/10 hover:text-destructive focus:bg-destructive/10 focus:text-destructive"

// mailContextItemClass highlights the message menu's Delete in red.
func mailContextItemClass(action string) string {
	if action == "delete" {
		return menuDestructiveClass
	}
	return ""
}

// mailDeleteAllFolder names the folder kind whose list toolbar Delete acts on
// the whole folder while nothing is selected: "trash", "spam" or "".
func mailDeleteAllFolder(activeFolder string, accounts []models.Account) string {
	switch {
	case mailFolderIDIsTrash(activeFolder, accounts):
		return "trash"
	case mailFolderIDIsSpam(activeFolder, accounts):
		return "spam"
	}
	return ""
}

// Nothing is selected at first, so Delete starts out acting on the whole
// folder where it can. app.js keeps these in step with the selection.
func mailDeleteAllLabel(ctx context.Context, folder string) string {
	switch folder {
	case "trash":
		return i18n.T(ctx, "mail.selection.empty_trash")
	case "spam":
		return i18n.T(ctx, "mail.selection.spam_to_trash")
	}
	return i18n.T(ctx, "mail.selection.delete")
}

func mailDeleteAllTooltip(ctx context.Context, folder string) string {
	switch folder {
	case "trash":
		return i18n.T(ctx, "mail.selection.empty_trash")
	case "spam":
		return i18n.T(ctx, "mail.folder_menu.spam_to_trash")
	}
	return i18n.T(ctx, "shortcuts.delete")
}

func mailViewPartialURL(emailID, folderID string, single bool) templ.SafeURL {
	values := url.Values{}
	if folderID = strings.TrimSpace(folderID); folderID != "" {
		values.Set("folder_id", folderID)
	}
	if single {
		values.Set("single", "1")
	}
	path := "/email/" + url.PathEscape(strings.TrimSpace(emailID))
	if query := values.Encode(); query != "" {
		path += "?" + query
	}
	return templ.URL(path)
}

func composeDefaultAccountID(accounts []models.Account) string {
	if len(accounts) > 0 {
		return accounts[0].ID
	}
	return ""
}

// composeDefaultIdentityID is the identity a new message starts from: the
// first account's default identity, or empty for its own address.
func composeDefaultIdentityID(accounts []models.Account) string {
	if len(accounts) > 0 {
		if identity, ok := accounts[0].DefaultIdentity(); ok {
			return identity.ID
		}
	}
	return ""
}

func composeDefaultEmail(accounts []models.Account) string {
	if len(accounts) > 0 {
		if identity, ok := accounts[0].DefaultIdentity(); ok {
			return identity.Email
		}
		return accounts[0].Email
	}
	return ""
}

func composeDefaultName(accounts []models.Account) string {
	if len(accounts) > 0 {
		if identity, ok := accounts[0].DefaultIdentity(); ok {
			return identity.Name
		}
		return accounts[0].FromName()
	}
	return ""
}

// composeDefaultFrom is how the From field first reads: "Name <address>", or
// the address alone when it sends under no name.
func composeDefaultFrom(accounts []models.Account) string {
	email := composeDefaultEmail(accounts)
	if name := composeDefaultName(accounts); name != "" {
		return name + " <" + email + ">"
	}
	return email
}

// composeAccountDefaultIdentityID is the identity new messages of acc start
// from, or empty for its own address.
func composeAccountDefaultIdentityID(acc models.Account) string {
	if identity, ok := acc.DefaultIdentity(); ok {
		return identity.ID
	}
	return ""
}

func syncAccountDisplayName(account models.AccountSyncStatus) string {
	if strings.TrimSpace(account.AccountName) != "" {
		return account.AccountName
	}
	if strings.TrimSpace(account.AccountEmail) != "" {
		return account.AccountEmail
	}
	return account.AccountID
}

func uiSettingsJSON(settings map[string]string) string {
	b, _ := json.Marshal(settings)
	return string(b)
}

func uiSettingGet(settings map[string]string, key, fallback string) string {
	if v, ok := settings[key]; ok && v != "" {
		return v
	}
	return fallback
}

// panelSectionKeys names the panel sizes contacts and calendar keep apart from
// mail. Mail owns the original keys.
var panelSectionKeys = map[string]map[string]string{
	"contacts": {"sidebar_width": "contacts_sidebar_width", "mail_list_width": "contacts_list_width", "mail_list_height": "contacts_list_height"},
	"calendar": {"sidebar_width": "calendar_sidebar_width", "mail_list_width": "calendar_list_width", "mail_list_height": "calendar_list_height"},
}

// PanelSetting reads a panel size for one app section. A section that was
// never resized uses mail's size.
func PanelSetting(settings map[string]string, section, key, fallback string) string {
	if sectionKey := panelSectionKeys[section][key]; sectionKey != "" {
		if v := settings[sectionKey]; v != "" {
			return v
		}
	}
	return uiSettingGet(settings, key, fallback)
}

// pickerCalendar is a calendar for one date with the month and year menus,
// as the mail date filters and the scheduled send show it: its field id and
// name, its cell size class, and the years its menu offers. Pressing the
// chosen day again keeps it chosen. Its weeks start on the user's day.
func pickerCalendar(id, name, class string, firstYear, lastYear int) calendar.Props {
	required := true
	return calendar.Props{
		ID:            id,
		Name:          name,
		Class:         class,
		Mode:          calendar.ModeSingle,
		Required:      &required,
		CaptionLayout: calendar.CaptionLayoutDropdown,
		StartMonth:    time.Date(firstYear, time.January, 1, 0, 0, 0, 0, time.UTC),
		EndMonth:      time.Date(lastYear, time.December, 1, 0, 0, 0, 0, time.UTC),
	}
}

func uiSettingsLocation(settings map[string]string) *time.Location {
	timezone := strings.TrimSpace(uiSettingGet(settings, "timezone", "local"))
	if timezone != "" && timezone != "local" {
		if loc, err := time.LoadLocation(timezone); err == nil {
			return loc
		}
	}
	return time.Local
}

func formatAccountSyncErrorAt(ctx context.Context, raw string, settings map[string]string) string {
	t, ok := parseAccountSyncErrorAt(raw)
	if !ok {
		return strings.TrimSpace(raw)
	}
	t = t.In(uiSettingsLocation(settings))
	zone, _ := t.Zone()
	return i18n.Dates(ctx).DateTime(t) + " " + zone
}

func parseAccountSyncErrorAt(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
	} {
		if t, err := time.ParseInLocation(layout, raw, time.UTC); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func mailListWidthCSS(width string) string {
	v := strings.TrimSpace(width)
	if v == "" {
		return "clamp(300px,50%,calc(100% - 300px))"
	}

	if strings.HasSuffix(v, "%") {
		n, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(v, "%")), 64)
		if err == nil && n > 0 {
			return fmt.Sprintf("clamp(300px,%s%%,calc(100%% - 300px))", strconv.FormatFloat(n, 'f', -1, 64))
		}
	}

	if strings.HasSuffix(v, "px") {
		n, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(v, "px")), 64)
		if err == nil && n > 0 {
			return strconv.FormatFloat(n, 'f', -1, 64) + "px"
		}
	}

	n, err := strconv.ParseFloat(v, 64)
	if err == nil && n > 0 {
		return strconv.FormatFloat(n, 'f', -1, 64) + "px"
	}

	return "clamp(300px,50%,calc(100% - 300px))"
}

func uiSettingCSVHas(settings map[string]string, key, fallback, value string) bool {
	for _, part := range strings.Split(uiSettingGet(settings, key, fallback), ",") {
		if strings.TrimSpace(part) == value {
			return true
		}
	}
	return false
}

func sidebarAccountCollapsed(settings map[string]string, accountID string, active bool) bool {
	if active {
		return false
	}
	var state map[string]bool
	if err := json.Unmarshal([]byte(uiSettingGet(settings, "sidebar_account_collapsed", "{}")), &state); err != nil {
		return false
	}
	return state[accountID]
}

func sidebarTagGroupID(accountID string) string {
	if strings.TrimSpace(accountID) == "" {
		return "__unified__"
	}
	return strings.TrimSpace(accountID)
}

func sidebarTagGroupCollapsed(settings map[string]string, accountID string, active bool) bool {
	if active {
		return false
	}
	var state map[string]bool
	if err := json.Unmarshal([]byte(uiSettingGet(settings, "sidebar_tag_group_collapsed", "{}")), &state); err != nil {
		return false
	}
	return state[sidebarTagGroupID(accountID)]
}

func sidebarFolderGroupID(accountID string, folderID string) string {
	scope := strings.TrimSpace(accountID)
	if scope == "" {
		scope = "__unified__"
	}
	return scope + ":" + strings.TrimSpace(folderID)
}

func sidebarFolderCollapsed(settings map[string]string, accountID string, folder models.Folder, activeFolder string) bool {
	if folderHasActiveDescendant(folder, activeFolder) {
		return false
	}
	var state map[string]bool
	if err := json.Unmarshal([]byte(uiSettingGet(settings, "sidebar_folder_collapsed", "{}")), &state); err != nil {
		return false
	}
	return state[sidebarFolderGroupID(accountID, folder.ID)]
}

func accountHasActiveFolder(account models.Account, activeFolder string, filters models.EmailFilters) bool {
	if sidebarAccountHasActiveTag(account.ID, filters) {
		return true
	}
	for _, folder := range account.Folders {
		if folderHasActiveID(folder, activeFolder) {
			return true
		}
	}
	return false
}

func folderHasActiveID(folder models.Folder, activeFolder string) bool {
	if folder.ID == activeFolder {
		return true
	}
	for _, child := range folder.Children {
		if folderHasActiveID(child, activeFolder) {
			return true
		}
	}
	return false
}

func folderHasActiveDescendant(folder models.Folder, activeFolder string) bool {
	for _, child := range folder.Children {
		if folderHasActiveID(child, activeFolder) {
			return true
		}
	}
	return false
}

func unifiedHasActiveFolder(activeFolder string, settings map[string]string, filters models.EmailFilters) bool {
	if sidebarFlagColorMatch(filters, "") {
		return true
	}
	if sidebarUnifiedHasActiveTag(filters) {
		return true
	}
	for _, folder := range unifiedFolderOptions() {
		if folder.ID == activeFolder {
			return unifiedFolderEnabled(settings, activeFolder)
		}
	}
	return false
}

func unifiedFolders(accounts []models.Account, settings map[string]string) []models.Folder {
	unreadByRole := make(map[string]int)
	seenRole := make(map[string]bool)
	for _, account := range accounts {
		if account.IsDeleting || !account.EmailSyncEnabled || account.Hidden {
			continue
		}
		collectUnifiedFolders(account.Folders, account.ID, settings, unreadByRole, seenRole)
	}

	options := unifiedFolderOptions()
	folders := make([]models.Folder, 0, len(options))
	for _, option := range options {
		if !unifiedFolderEnabled(settings, option.ID) {
			continue
		}
		// Starred and All aren't folders of a role an account must have.
		if option.ID == "starred" || option.ID == "all" {
			if !hasUnifiedFolderAccount(accounts, settings, option.ID) {
				continue
			}
		} else if !seenRole[option.ID] {
			continue
		}
		folder := virtualFolderAppearance(option.ID, settings)
		folder.Unread = unreadByRole[option.ID]
		folders = append(folders, folder)
	}
	sortByOrderSetting(folders, settings, func(f models.Folder) string { return models.VirtualFolderOrderKey(f.ID) })
	return folders
}

// sortByOrderSetting puts the items the user put in order first, by their
// place in settings (storage/folder_order.go), and leaves the rest after
// them as they came.
func sortByOrderSetting[T any](items []T, settings map[string]string, key func(T) string) {
	place := func(item T) (int, bool) {
		n, err := strconv.Atoi(settings[key(item)])
		return n, err == nil
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, aok := place(items[i])
		b, bok := place(items[j])
		if aok && bok {
			return a < b
		}
		return aok && !bok
	})
}

func hasUnifiedFolderAccount(accounts []models.Account, settings map[string]string, folderID string) bool {
	for _, account := range accounts {
		if !account.IsDeleting && account.EmailSyncEnabled && !account.Hidden && unifiedFolderAccountEnabled(settings, folderID, account.ID) {
			return true
		}
	}
	return false
}

func collectUnifiedFolders(folders []models.Folder, accountID string, settings map[string]string, unreadByRole map[string]int, seenRole map[string]bool) {
	for _, folder := range folders {
		role := unifiedFolderIDFromRole(folder.Role)
		if role != "" && role != "custom" && unifiedFolderAccountEnabled(settings, role, accountID) {
			seenRole[role] = true
			unreadByRole[role] += folder.Unread
		}
		collectUnifiedFolders(folder.Children, accountID, settings, unreadByRole, seenRole)
	}
}

func unifiedFolderIDFromRole(role string) string {
	if role == "junk" {
		return "spam"
	}
	return role
}

func unifiedSidebarLabels(accounts []models.Account, settings map[string]string) []models.Label {
	labels := make([]models.Label, 0)
	seen := make(map[string]bool)
	for _, account := range accounts {
		if account.IsDeleting || !account.EmailSyncEnabled {
			continue
		}
		for _, label := range account.Labels {
			name := strings.TrimSpace(label.Name)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			label.Name = name
			labels = append(labels, models.UnifiedTagAppearance(label, settings))
		}
	}
	sort.SliceStable(labels, func(i, j int) bool {
		return strings.ToLower(labels[i].Name) < strings.ToLower(labels[j].Name)
	})
	sortByOrderSetting(labels, settings, func(l models.Label) string { return models.UnifiedTagOrderKey(l.ID) })
	return labels
}

func sidebarTagBaseFolder(activeFolder string) string {
	folder := strings.TrimSpace(activeFolder)
	if folder == "" || folder == "scheduled" || folder == "search" {
		return "inbox"
	}
	return folder
}

func hasFlagColorAccounts(accounts []models.Account) bool {
	for _, account := range accounts {
		if account.EmailSyncEnabled && !account.Hidden && !account.IsDeleting && storage.SupportsFlagColors(account.Provider) {
			return true
		}
	}
	return false
}

type sidebarFlagColorsKey struct{}

// WithSidebarFlagColors supplies the colors present in the unified search scope.
func WithSidebarFlagColors(ctx context.Context, colors []keywords.FlagColor) context.Context {
	return context.WithValue(ctx, sidebarFlagColorsKey{}, colors)
}

func sidebarFlagColors(ctx context.Context) []keywords.FlagColor {
	colors, _ := ctx.Value(sidebarFlagColorsKey{}).([]keywords.FlagColor)
	return colors
}

func mailFlagStarLabel(ctx context.Context, color keywords.FlagColor) string {
	label := i18n.T(ctx, "mail.actions.unstar")
	if color.Valid() {
		label += " · " + i18n.T(ctx, "mail.flag_color."+color.Key())
	}
	return label
}

func sidebarFlagColorURL(folderID string, color keywords.FlagColor, accountID string) templ.SafeURL {
	values := url.Values{"scope": {string(models.MailSearchAll)}, "flag_color": {color.Key()},
		"exclude_spam_trash": {"1"}, "search_from": {sidebarTagBaseFolder(folderID)}}
	if accountID != "" {
		values.Set("scope", string(models.MailSearchAccount))
		values.Set("scope_account_id", accountID)
	}
	return templ.SafeURL("/mail/search?" + values.Encode())
}

// sidebarTagFilterURL lists a tag's mail wherever it is: every folder of the
// tag's account, or of every account for a unified tag, except Spam and
// Trash. It is a search, which goes back to folderID when it ends.
func sidebarTagFilterURL(folderID string, label models.Label, accountID string) templ.SafeURL {
	values := url.Values{}
	accountID = strings.TrimSpace(accountID)
	if accountID != "" {
		values.Set("scope", string(models.MailSearchAccount))
		values.Set("scope_account_id", accountID)
	} else {
		values.Set("scope", string(models.MailSearchAll))
	}
	values.Set("exclude_spam_trash", "1")
	values.Set("search_from", sidebarTagBaseFolder(folderID))
	values.Set("tag", strings.TrimSpace(label.Name))
	if accountID != "" {
		values.Set("tag_account_id", accountID)
		if providerID := strings.TrimSpace(label.ProviderID); providerID != "" {
			values.Set("tag_provider_id", providerID)
			if providerType := strings.TrimSpace(label.ProviderType); providerType != "" {
				values.Set("tag_provider_type", providerType)
			}
		}
	}
	return templ.URL("/mail/search?" + values.Encode())
}

// sidebarTagActive reports whether the open search is the tag's own list.
func sidebarTagActive(activeFolder string, filters models.EmailFilters, label models.Label, accountID string) bool {
	if strings.TrimSpace(activeFolder) != "search" || filters.SearchScope == nil || filters.RetiredFlagLabel != "" {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(filters.Tag), strings.TrimSpace(label.Name)) {
		return false
	}
	accountID = strings.TrimSpace(accountID)
	if strings.TrimSpace(filters.TagAccountID) != accountID {
		return false
	}
	scope := filters.SearchScope
	if accountID == "" {
		return scope.Kind == models.MailSearchAll
	}
	return scope.Kind == models.MailSearchAccount && scope.AccountID == accountID
}

// A tag's own list is a search; a folder filtered by a tag is not.
func sidebarAccountHasActiveTag(accountID string, filters models.EmailFilters) bool {
	return filters.SearchScope != nil && strings.TrimSpace(filters.Tag) != "" && strings.TrimSpace(filters.TagAccountID) == strings.TrimSpace(accountID)
}

func sidebarUnifiedHasActiveTag(filters models.EmailFilters) bool {
	return filters.SearchScope != nil && strings.TrimSpace(filters.Tag) != "" && strings.TrimSpace(filters.TagAccountID) == ""
}

func sidebarFlagColorMatch(filters models.EmailFilters, accountID string) bool {
	scope := filters.SearchScope
	if !filters.FlagColor.Valid() || filters.Tag != "" || scope == nil || !scope.ExcludeSpamTrash {
		return false
	}
	if accountID == "" {
		return scope.Kind == models.MailSearchAll
	}
	return scope.Kind == models.MailSearchAccount && scope.AccountID == accountID
}

func sidebarTagGroupActive(filters models.EmailFilters, accountID string) bool {
	if strings.TrimSpace(accountID) == "" {
		return sidebarUnifiedHasActiveTag(filters)
	}
	return sidebarAccountHasActiveTag(accountID, filters)
}

// themeClass is the page's light or dark class. Express has no dark mode, so it
// is always light; the saved choice still applies to the other styles.
func themeClass(settings map[string]string) string {
	switch themeStyle(settings) {
	case "express":
		return ""
	case themebuilder.StyleName:
		return customThemeClass(settings)
	}
	if uiSettingGet(settings, "theme", "dark") == "dark" {
		return "dark"
	}
	return ""
}

// themeStyle is the style the page is drawn with. The Custom theme falls back
// to Classic when none is saved.
func themeStyle(settings map[string]string) string {
	style := uiSettingGet(settings, "theme_style", "classic")
	if style == themebuilder.StyleName && !customThemeSaved(settings) {
		return "classic"
	}
	return style
}

// fontPickerValue is a font setting as its picker's value: "default" for the
// built-in font.
func fontPickerValue(value string) string {
	if value == "" {
		return "default"
	}
	return value
}

// textWeightStepLabel names a text weight step in its menu.
func textWeightStepLabel(ctx context.Context, step int) string {
	switch step {
	case -200:
		return i18n.T(ctx, "settings.appearance.weights.much_lighter")
	case -100:
		return i18n.T(ctx, "settings.appearance.weights.lighter")
	case 100:
		return i18n.T(ctx, "settings.appearance.weights.bolder")
	case 200:
		return i18n.T(ctx, "settings.appearance.weights.much_bolder")
	}
	return i18n.T(ctx, "settings.appearance.weights.default")
}

// customThemeSaved reports whether a Custom theme exists to choose.
func customThemeSaved(settings map[string]string) bool {
	_, ok := themebuilder.FromSettings(settings)
	return ok
}

// customThemeClass is "dark" when the Custom theme is a dark one. The Custom
// theme is shown in its own mode, whatever the color mode setting says.
func customThemeClass(settings map[string]string) string {
	if theme, ok := themebuilder.FromSettings(settings); ok && theme.Dark() {
		return "dark"
	}
	return ""
}

// customThemeCSS is the Custom theme's palette and corners, or "" if there is
// none. It is written even while another style is shown, so switching to
// Custom needs no reload.
func customThemeCSS(settings map[string]string) string {
	theme, ok := themebuilder.FromSettings(settings)
	if !ok {
		return ""
	}
	return theme.CSS()
}

// The browser can use the scheme and tint before it applies CSS. Read the
// same background we send to the page, including any edits for this mode.
func appLaunchTheme(settings map[string]string, customCSS string) (scheme, color string) {
	scheme = "light"
	if themeClass(settings) == "dark" {
		scheme = "dark"
	}
	style := themeStyle(settings)
	if tint := styleColors(settings, style)[scheme]["background"]; tint != "" {
		return scheme, tint
	}

	if style == themebuilder.StyleName {
		return scheme, paletteBackground(customCSS)
	}

	suffix := ""
	if scheme == "dark" {
		suffix = ".dark"
	}
	selector := `[data-theme="` + style + `"]` + suffix
	for rule := range strings.SplitSeq(assets.ThemeBackgrounds, "}") {
		selectors, declarations, _ := strings.Cut(rule, "{")
		for name := range strings.SplitSeq(selectors, ",") {
			switch strings.TrimSpace(name) {
			case selector:
				return scheme, paletteBackground(declarations)
			case `[data-theme="classic"]` + suffix:
				color = paletteBackground(declarations)
			}
		}
	}
	return scheme, color
}

func paletteBackground(css string) string {
	_, value, _ := strings.Cut(css, "--background:")
	color, _, _ := strings.Cut(value, ";")
	return strings.TrimSpace(color)
}

// themeLookAttributes are the page's visual preferences, including the
// theme's depth and corners and the visibility of pane scrollbars.
func themeLookAttributes(settings map[string]string) templ.Attributes {
	attrs := templ.Attributes{}
	if scrollbars := ScrollbarsSetting(settings); scrollbars != "show" {
		attrs["data-scrollbars"] = scrollbars
	}
	switch themeStyle(settings) {
	case "minimal":
		attrs["data-depth"] = "flat"
		attrs["data-corners"] = "square"
	case themebuilder.StyleName:
		theme, _ := themebuilder.FromSettings(settings)
		for name, value := range theme.LookAttributes() {
			attrs[name] = value
		}
	}
	return attrs
}

// ScrollbarsSetting is how scrollbars show: "show" always, "scrolling"
// only while an area scrolls, or "hide" never. Anything else is "show".
func ScrollbarsSetting(settings map[string]string) string {
	switch settings["scrollbars"] {
	case "scrolling", "hide":
		return settings["scrollbars"]
	default:
		return "show"
	}
}

// customThemeOption is one choice in the theme builder.
type customThemeOption struct {
	Value string
	Label string
}

// themeColorsCSS is a style's changed colors as CSS, or "" if it has none.
func themeColorsCSS(settings map[string]string, style string) string {
	return styleColors(settings, style).CSS(style)
}

// themeColorsChanged reports whether a style has changed colors to discard.
func themeColorsChanged(settings map[string]string, style string) bool {
	return !styleColors(settings, style).Empty()
}

// styleColors are a style's hand-edited colors. Each Custom theme keeps its
// own, and the active one's are the Custom style's.
func styleColors(settings map[string]string, style string) themecolors.Overrides {
	if style == themebuilder.StyleName {
		saved, _ := themebuilder.ActiveFromSettings(settings)
		return saved.Colors
	}
	return themecolors.FromSettings(settings, style)
}

// customThemeCardID is the element ID of a Custom theme's card in Settings.
func customThemeCardID(id string) string {
	return "custom-theme-card-" + id
}

// customThemeCardsCSS draws each Custom theme's card preview in that theme's
// own colors. The ID selectors outrank the page's Custom palette and hand
// edits, which are the active theme's.
func customThemeCardsCSS(themes []themebuilder.Saved) string {
	var b strings.Builder
	for _, theme := range themes {
		b.WriteString(theme.CardCSS("#" + customThemeCardID(theme.ID) + " [data-theme-preview]"))
	}
	return b.String()
}

// customThemeSelected reports whether a Custom theme is the one the page is
// drawn with.
func customThemeSelected(settings map[string]string, id string) bool {
	if themeStyle(settings) != themebuilder.StyleName {
		return false
	}
	active, ok := themebuilder.ActiveFromSettings(settings)
	return ok && active.ID == id
}

// customThemeModeClass is "dark" for a dark Custom theme's card preview.
func customThemeModeClass(theme themebuilder.Saved) string {
	if theme.Dark() {
		return "dark"
	}
	return ""
}

func senderDisplay(contact models.Contact, mode string) string {
	switch mode {
	case "email":
		if contact.Email != "" {
			return contact.Email
		}
		return contact.Name
	case "both":
		if contact.Name == "" || contact.Email == "" || contact.Name == contact.Email {
			if contact.Name != "" {
				return contact.Name
			}
			return contact.Email
		}
		return fmt.Sprintf("%s <%s>", contact.Name, contact.Email)
	default:
		if contact.Name != "" {
			return contact.Name
		}
		return contact.Email
	}
}

// senderDisplayPrimary and senderDisplayAddressSuffix split the "both" form of
// senderDisplay so small screens can drop the address and keep the name.
func senderDisplayPrimary(contact models.Contact, mode string) string {
	if senderDisplayAddressSuffix(contact, mode) != "" {
		return contact.Name
	}
	return senderDisplay(contact, mode)
}

func senderDisplayAddressSuffix(contact models.Contact, mode string) string {
	if mode != "both" || contact.Name == "" || contact.Email == "" || contact.Name == contact.Email {
		return ""
	}
	return fmt.Sprintf(" <%s>", contact.Email)
}

func contactsDisplay(contacts []models.Contact, mode string) string {
	if len(contacts) == 0 {
		return ""
	}
	if len(contacts) == 1 {
		return senderDisplay(contacts[0], mode)
	}
	return fmt.Sprintf("%s +%d", senderDisplay(contacts[0], mode), len(contacts)-1)
}

// AccountDisplayName is what an account is called where mail is listed: its
// name, or its address without one.
func AccountDisplayName(accounts []models.Account, accountID string) string {
	for _, account := range accounts {
		if account.ID != accountID {
			continue
		}
		if strings.TrimSpace(account.Name) != "" {
			return account.Name
		}
		if strings.TrimSpace(account.Email) != "" {
			return account.Email
		}
		return account.ID
	}
	return accountID
}

// mailListSharedMailboxKey holds, in a list's render context, the shared
// mailbox of each shared folder, so each card looks its folder up instead of
// walking every folder of the account.
type mailListSharedMailboxKey struct{}

// mailListSharedFolder is a shared folder's mailbox, by address and by name.
type mailListSharedFolder struct{ address, name string }

// mailListSharedMailboxes renders its children with the shared mailbox of
// each of the accounts' shared folders at hand, for mailListSharedMailbox.
func mailListSharedMailboxes(accounts []models.Account) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		children := templ.GetChildren(ctx)
		ctx = templ.ClearChildren(ctx)
		index := map[string]map[string]mailListSharedFolder{}
		var add func(accountID string, folders []models.Folder)
		add = func(accountID string, folders []models.Folder) {
			for _, folder := range folders {
				if folder.SharedMailbox != "" {
					if index[accountID] == nil {
						index[accountID] = map[string]mailListSharedFolder{}
					}
					index[accountID][folder.ID] = mailListSharedFolder{folder.SharedMailbox, sharedmailbox.MailboxName(folder.SharedMailbox, folder.SharedMailboxName, "")}
				}
				add(accountID, folder.Children)
			}
		}
		for _, account := range accounts {
			add(account.ID, account.Folders)
		}
		return children.Render(context.WithValue(ctx, mailListSharedMailboxKey{}, index), w)
	})
}

// mailListSharedMailbox gives the shared mailbox an email's folder is in,
// by address and by name, "" for one of the account's own folders. Inside
// mailListSharedMailboxes it looks the folder up; a card rendered on its own
// walks the account's folders.
func mailListSharedMailbox(ctx context.Context, accounts []models.Account, email models.Email) (string, string) {
	if email.FolderID == "" {
		return "", ""
	}
	if index, ok := ctx.Value(mailListSharedMailboxKey{}).(map[string]map[string]mailListSharedFolder); ok {
		folder := index[email.AccountID][email.FolderID]
		return folder.address, folder.name
	}
	var find func(folders []models.Folder) (string, string)
	find = func(folders []models.Folder) (string, string) {
		for _, folder := range folders {
			if folder.ID == email.FolderID {
				if folder.SharedMailbox == "" {
					return "", ""
				}
				return folder.SharedMailbox, sharedmailbox.MailboxName(folder.SharedMailbox, folder.SharedMailboxName, "")
			}
			if address, name := find(folder.Children); address != "" {
				return address, name
			}
		}
		return "", ""
	}
	for _, account := range accounts {
		if account.ID == email.AccountID {
			return find(account.Folders)
		}
	}
	return "", ""
}

func contactAvatarListFallback(isRead bool) string {
	if isRead {
		return "bg-muted text-muted-foreground"
	}
	return "bg-gradient-to-b from-amber-700/80 to-amber-900/80 text-amber-100"
}

func contactAvatarThreadFallback(isCurrent bool) string {
	if isCurrent {
		return "bg-gradient-to-b from-amber-700/70 to-amber-900/70 text-amber-100"
	}
	return "bg-ink/[0.06] text-ink/40"
}

// mailPaneLayout is "side", "stacked", or "list": the message list alone,
// with a message opened in its place.
func mailPaneLayout(value string) string {
	if value == "stacked" || value == "list" {
		return value
	}
	return "side"
}

// PaneLayout is the layout of one app section. Unlike the panel sizes,
// contacts and calendar never borrow mail's layout, and only mail can do
// without its second pane.
func PaneLayout(settings map[string]string, section string) string {
	if section == "contacts" || section == "calendar" {
		if layout := mailPaneLayout(settings[section+"_pane_layout"]); layout != "list" {
			return layout
		}
		return "side"
	}
	return mailPaneLayout(settings["mail_pane_layout"])
}

func mailPaneLayoutClass(value string) string {
	if mailPaneLayout(value) == "stacked" {
		return "flex flex-1 min-w-0 flex-col"
	}
	return "flex flex-1 min-w-0"
}

func translationProviderSettingValue(value string) string {
	switch strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), "-", "_") {
	case "", "google", "google_web", "google_web_basic", "google_translate":
		return "google_web_basic"
	default:
		return strings.TrimSpace(value)
	}
}

func translationLanguageSettingLabel(ctx context.Context, value string) string {
	name := i18n.LanguageName(ctx, i18n.TranslationTarget(ctx, value))
	if value = strings.TrimSpace(value); value == "" || value == "auto" {
		return i18n.T(ctx, "settings.regional.language.auto") + " (" + name + ")"
	}
	return name
}

type translationLanguageOption struct {
	Value string
	Label string
}

func translationLanguageOptions(ctx context.Context) []translationLanguageOption {
	options := []translationLanguageOption{
		{Value: "en", Label: "English"},
		{Value: "cs", Label: "Czech"},
		{Value: "de", Label: "German"},
		{Value: "es", Label: "Spanish"},
		{Value: "fr", Label: "French"},
		{Value: "it", Label: "Italian"},
		{Value: "nl", Label: "Dutch"},
		{Value: "pl", Label: "Polish"},
		{Value: "pt", Label: "Portuguese"},
		{Value: "ro", Label: "Romanian"},
		{Value: "ru", Label: "Russian"},
		{Value: "uk", Label: "Ukrainian"},
		{Value: "zh-CN", Label: "Chinese"},
		{Value: "ja", Label: "Japanese"},
		{Value: "ko", Label: "Korean"},
	}
	for i := range options {
		options[i].Label = i18n.LanguageName(ctx, options[i].Value)
	}
	return options
}

func signatureTotal(data []models.AccountSignatureData) int {
	if len(data) == 0 {
		return 0
	}
	return len(data[0].Signatures)
}

func signatureAssignmentCount(data []models.AccountSignatureData) int {
	count := 0
	for _, item := range data {
		if item.Settings.NewEnabled && item.Settings.NewSignatureID != "" {
			count++
		}
		if item.Settings.ReplyEnabled && item.Settings.ReplySignatureID != "" {
			count++
		}
		if item.Settings.ForwardEnabled && item.Settings.ForwardSignatureID != "" {
			count++
		}
	}
	return count
}

func mailListViewMode(mode string) string {
	if mode == "table" {
		return "table"
	}
	return "cards"
}

func mailListViewIndicatorStyle(mode string) string {
	if mailListViewMode(mode) == "table" {
		return "transform: translateX(calc(100% + 2px));"
	}
	return "transform: translateX(0);"
}

func mailListNavigationMode(mode string) string {
	if mode == "pagination" {
		return "pagination"
	}
	return "infinite"
}

func mailListPaginationPageSize() int {
	return 50
}

func mailListPaginationTotalPages(totalCount int, pageSize int) int {
	if totalCount <= 0 || pageSize <= 0 {
		return 1
	}
	return (totalCount + pageSize - 1) / pageSize
}

func mailListPaginationPage(windowStart int, pageSize int) int {
	if windowStart < 0 || pageSize <= 0 {
		return 1
	}
	return (windowStart / pageSize) + 1
}

func mailListPaginationRangeLabel(ctx context.Context, windowStart int, itemCount int, totalCount int) string {
	if totalCount <= 0 || itemCount <= 0 {
		return i18n.T(ctx, "mail.pagination.none")
	}
	start := windowStart + 1
	end := windowStart + itemCount
	if end > totalCount {
		end = totalCount
	}
	return i18n.T(ctx, "mail.pagination.range", "start", i18n.Number(ctx, start), "end", i18n.Number(ctx, end), "total", i18n.Number(ctx, totalCount))
}

// SubjectThreadingEnabled reports whether mail without reply headers is
// grouped into conversations by subject.
func SubjectThreadingEnabled(settings map[string]string) bool {
	return uiSettingGet(settings, "subject_threading", "false") == "true"
}

// SubjectThreadingLateReplies reports whether replies grouped by subject
// join their conversation however long ago it was. It is on unless turned
// off.
func SubjectThreadingLateReplies(settings map[string]string) bool {
	return uiSettingGet(settings, "subject_threading_late_replies", "true") != "false"
}

// SubjectThreadingWindowDays is the subject grouping window as shown.
func SubjectThreadingWindowDays(settings map[string]string) string {
	return strconv.Itoa(storage.SubjectThreadingWindowDays(uiSettingGet(settings, "subject_threading_window_days", "")))
}

// SubjectThreadingMaxMessages is the subject grouping size limit as shown.
func SubjectThreadingMaxMessages(settings map[string]string) string {
	return strconv.Itoa(storage.SubjectThreadingMaxMessages(uiSettingGet(settings, "subject_threading_max_messages", "")))
}

// GroupConversations reports whether mail lists show each conversation
// once, opening into all its messages, rather than each message on its own.
func GroupConversations(settings map[string]string) bool {
	return uiSettingGet(settings, "group_conversations", "true") != "false"
}

// ThreadNewestFirst reports whether the reading pane lists a thread's messages
// newest first, like the message list, rather than in reading order.
func ThreadNewestFirst(settings map[string]string) bool {
	return uiSettingGet(settings, "thread_order", "newest") != "oldest"
}

func attachmentPosition(settings map[string]string) string {
	if settings["attachment_position"] == "bottom" {
		return "bottom"
	}
	return "top"
}

// EmailBodyStyle is how message bodies look until one is switched in the
// reading pane: "theme" follows the app's color mode, "dark" and "light"
// recolor the message, "original" shows it as sent, and "text" shows plain text.
func EmailBodyStyle(settings map[string]string) string {
	switch value := uiSettingGet(settings, "email_body_style", "theme"); value {
	case "dark", "light", "original", "text":
		return value
	}
	return "theme"
}

func accountColorStyle(color string) string {
	return "background-color: " + accountColorValue(color)
}

func accountColorValue(color string) string {
	color = strings.TrimSpace(color)
	if len(color) == 6 {
		color = "#" + color
	}
	if len(color) != 7 || color[0] != '#' {
		return "#8b5cf6"
	}
	for _, r := range color[1:] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return "#8b5cf6"
		}
	}
	return strings.ToLower(color)
}

func accountColorOptions() []string {
	return []string{
		"#ef4444", "#f97316", "#facc15", "#84cc16", "#22c55e", "#14b8a6",
		"#06b6d4", "#0ea5e9", "#2563eb", "#4f46e5", "#7c3aed", "#d946ef",
		"#ec4899", "#fb7185", "#7f1d1d", "#14532d", "#083344", "#111827",
	}
}

func accountColorSelected(current, option string) bool {
	return accountColorValue(current) == accountColorValue(option)
}

func accountMarkerStyle(accounts []models.Account) string {
	colors := make([]string, 0, len(accounts))
	seen := map[string]bool{}
	for _, account := range accounts {
		color := account.Color
		if color == "" {
			color = "#8b5cf6"
		}
		if seen[color] {
			continue
		}
		seen[color] = true
		colors = append(colors, color)
	}
	if len(colors) == 0 {
		return "background-color: #8b5cf6"
	}
	if len(colors) > 3 {
		rand.Shuffle(len(colors), func(i, j int) {
			colors[i], colors[j] = colors[j], colors[i]
		})
		colors = colors[:3]
	}
	if len(colors) == 1 {
		return "background-color: " + colors[0]
	}
	step := 360 / len(colors)
	style := "background: conic-gradient("
	for i, color := range colors {
		if i > 0 {
			style += ", "
		}
		start := i * step
		end := (i + 1) * step
		if i == len(colors)-1 {
			end = 360
		}
		style += fmt.Sprintf("%s %ddeg %ddeg", color, start, end)
	}
	return style + ")"
}

func sidebarFolderHref(folderID, accountID string) templ.SafeURL {
	if accountID == "" {
		return templ.URL(fmt.Sprintf("/?folder=%s", folderID))
	}
	return templ.URL(fmt.Sprintf("/?folder=%s&account=%s", folderID, accountID))
}
