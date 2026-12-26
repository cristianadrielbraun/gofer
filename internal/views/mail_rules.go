package views

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/a-h/templ"

	"github.com/cristianadrielbraun/gofer/components/combobox"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mailrules"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mailRuleFields are the parts of a message a condition can test, in the
// order the form offers them.
// Each one's label is the message "rules.field.<value>".
var mailRuleFields = []string{
	models.MailRuleFieldFrom,
	models.MailRuleFieldTo,
	models.MailRuleFieldCC,
	models.MailRuleFieldRecipients,
	models.MailRuleFieldSubject,
	models.MailRuleFieldListID,
	models.MailRuleFieldFolder,
	models.MailRuleFieldFlagColor,
	models.MailRuleFieldAge,
}

// MailRuleTextOperators are the comparisons a condition on text can make.
var MailRuleTextOperators = []string{
	models.MailRuleOpContains, models.MailRuleOpNotContains, models.MailRuleOpIs, models.MailRuleOpIsNot,
	models.MailRuleOpStartsWith, models.MailRuleOpEndsWith, models.MailRuleOpMatches,
}

// mailRuleActionKinds are the things a rule can do, in the order the form
// offers them. Each one's label is the message "rules.action.<kind>".
var mailRuleActionKinds = []string{
	models.MailRuleActionMove,
	models.MailRuleActionCopy,
	models.MailRuleActionArchive,
	models.MailRuleActionTrash,
	models.MailRuleActionSpam,
	models.MailRuleActionMarkRead,
	models.MailRuleActionStar,
	models.MailRuleActionLabel,
	models.MailRuleActionSetFlagColor,
	models.MailRuleActionRemoveFlagColor,
}

// mailRuleRoleLabels holds the message naming each folder every account
// has.
var mailRuleRoleLabels = map[string]string{
	"inbox": "folder.inbox", "archive": "folder.archive", "trash": "folder.trash", "junk": "folder.spam", "sent": "folder.sent", "drafts": "folder.drafts",
}

func mailRuleRoleLabel(ctx context.Context, role string) string {
	if key, ok := mailRuleRoleLabels[role]; ok {
		return i18n.T(ctx, key)
	}
	return role
}

func mailRuleFieldLabel(ctx context.Context, field string) string {
	if field == models.MailRuleFieldFlagColor {
		return i18n.T(ctx, "mail.flag_color.title")
	}
	if slices.Contains(mailRuleFields, field) {
		return i18n.T(ctx, "rules.field."+field)
	}
	return field
}

func mailRuleOperatorLabel(ctx context.Context, operator string) string {
	if slices.Contains(MailRuleTextOperators, operator) || operator == models.MailRuleOpOlderThan {
		return i18n.T(ctx, "rules.op."+operator)
	}
	return operator
}

// mailRuleAgeText writes the value of a condition on age in words: "12 months".
func mailRuleAgeText(ctx context.Context, value string) string {
	age, err := mailrules.ParseAge(value)
	if err != nil {
		return value
	}
	return mailRuleCountOf(ctx, "rules.age."+age.Unit, age.Count)
}

// mailRuleAgeUnitChoices are the units of a condition on age.
func mailRuleAgeUnitChoices(ctx context.Context) []selectChoice {
	choices := make([]selectChoice, 0, len(mailrules.AgeUnits))
	for _, unit := range mailrules.AgeUnits {
		choices = append(choices, selectChoice{Value: unit, Label: i18n.T(ctx, "rules.age.unit."+unit)})
	}
	return choices
}

// mailRuleDeletesForGood reports whether a rule moves mail to another account
// and deletes the original for good.
func mailRuleDeletesForGood(rule models.MailRule) bool {
	return slices.ContainsFunc(rule.Actions, func(action models.MailRuleAction) bool {
		return action.Kind == models.MailRuleActionMove && action.ForGood
	})
}

// MailRuleActionKnown reports whether kind is a kind of action a rule can
// have, for the list's filters.
func MailRuleActionKnown(kind string) bool {
	return slices.Contains(mailRuleActionKinds, kind)
}

func mailRuleActionLabel(ctx context.Context, kind string) string {
	switch kind {
	case models.MailRuleActionSetFlagColor:
		return i18n.T(ctx, "mail.flag_color.set")
	case models.MailRuleActionRemoveFlagColor:
		return i18n.T(ctx, "mail.flag_color.remove")
	}
	if slices.Contains(mailRuleActionKinds, kind) {
		return i18n.T(ctx, "rules.action."+kind)
	}
	return kind
}

func mailRuleOffersFlagColors(rule models.MailRule, accounts []models.MailRuleAccount) bool {
	for _, account := range accounts {
		if rule.WatchesAccount(account.ID) && storage.SupportsFlagColors(account.Provider) {
			return true
		}
	}
	return false
}

// mailRuleFolderValue is how the form names a folder choice.
func mailRuleFolderValue(target *models.MailRuleFolderTarget) string {
	switch {
	case target == nil:
		return ""
	case target.Role != "":
		return "role:" + target.Role
	case target.FolderID != "":
		return "id:" + target.FolderID
	case target.Path != "":
		return mailrules.MissingFolderValue(*target)
	}
	return ""
}

// mailRuleRunTitle is the tooltip of a rule's Run now button, which a rule
// that names a folder an import didn't find can't use until another is
// chosen.
func mailRuleRunTitle(ctx context.Context, rule models.MailRule) string {
	if rule.MissingFolders() {
		return i18n.T(ctx, "rules.missing.cant_run")
	}
	return i18n.T(ctx, "rules.run_now")
}

// mailRuleFolderName names a folder a rule points at.
func mailRuleFolderName(ctx context.Context, target *models.MailRuleFolderTarget, accounts []models.MailRuleAccount) string {
	if target == nil {
		return i18n.T(ctx, "rules.folder.unknown")
	}
	if target.Role != "" {
		return mailRuleRoleLabel(ctx, target.Role)
	}
	if target.Missing() {
		if target.AccountName != "" {
			return i18n.T(ctx, "rules.missing.folder_in", "folder", target.Path, "account", target.AccountName)
		}
		return i18n.T(ctx, "rules.missing.folder", "folder", target.Path)
	}
	for _, account := range accounts {
		for _, folder := range account.Folders {
			if folder.ID == target.FolderID {
				return i18n.T(ctx, "rules.folder.in_account", "folder", mailRuleFolderChoiceName(folder), "account", mailRuleAccountTitle(account))
			}
		}
	}
	if target.Path != "" {
		return target.Path
	}
	return i18n.T(ctx, "rules.folder.gone")
}

// mailRuleAccountTitle names an account: its address, or its name when it
// has none, as Local folders.
func mailRuleAccountTitle(account models.MailRuleAccount) string {
	if account.Email != "" {
		return account.Email
	}
	return account.Name
}

// mailRuleWatchable reports whether a rule can run on an account's mail.
// Mail never arrives in Local folders, so rules only move or copy mail
// there.
func mailRuleWatchable(account models.MailRuleAccount) bool {
	return account.Provider != "local"
}

// mailRuleAccountValues are the choices of a rule's accounts field: "all",
// or the accounts it is for.
func mailRuleAccountValues(rule models.MailRule) []string {
	if !rule.AccountsChosen {
		return []string{"all"}
	}
	return rule.AccountIDs
}

// mailRuleFormAccountItems name the choices of a rule's accounts field for
// its chips: All accounts, then each account mail arrives in.
func mailRuleFormAccountItems(ctx context.Context, accounts []models.MailRuleAccount) []combobox.ItemData {
	items := []combobox.ItemData{{Value: "all", Label: i18n.T(ctx, "rules.accounts.all")}}
	for _, account := range accounts {
		if mailRuleWatchable(account) {
			items = append(items, combobox.ItemData{Value: account.ID, Label: mailRuleAccountTitle(account)})
		}
	}
	return items
}

// mailRuleAccountItems name the accounts of the list's account filter for
// its chips.
func mailRuleAccountItems(accounts []models.MailRuleAccount) []combobox.ItemData {
	items := make([]combobox.ItemData, 0, len(accounts))
	for _, account := range accounts {
		items = append(items, combobox.ItemData{Value: account.ID, Label: mailRuleAccountTitle(account)})
	}
	return items
}

// mailRuleActionItems name the kinds of action of the list's action filter
// for its chips.
func mailRuleActionItems(ctx context.Context) []combobox.ItemData {
	items := make([]combobox.ItemData, 0, len(mailRuleActionKinds))
	for _, kind := range mailRuleActionKinds {
		items = append(items, combobox.ItemData{Value: kind, Label: mailRuleActionLabel(ctx, kind)})
	}
	return items
}

// filterChipsClass makes a Filters menu's chips fields, the rules' and
// the contacts', as compact as the menu's other controls.
const filterChipsClass = "min-h-8 py-1 text-xs"

// mailRulesStatusFilterValue is the status filter's choice: "any" when the
// list shows rules turned on and off.
func mailRulesStatusFilterValue(status string) string {
	if status == "" {
		return "any"
	}
	return status
}

// mailRulesStatusFilterLabel names a status filter choice.
func mailRulesStatusFilterLabel(ctx context.Context, status string) string {
	switch status {
	case "on":
		return i18n.T(ctx, "rules.filters.status_on")
	case "off":
		return i18n.T(ctx, "rules.filters.status_off")
	}
	return i18n.T(ctx, "rules.filters.status_any")
}

func mailRuleFolderChoiceName(folder models.MailRuleFolderChoice) string {
	if folder.Path != "" {
		return folder.Path
	}
	return folder.Name
}

// mailRulesPillAttributes mark a pill of the rules list's filters: the
// filter it turns off, and its key, for settings.js to tell a pill already
// shown from a new one.
func mailRulesPillAttributes(filter, text string) templ.Attributes {
	return templ.Attributes{"data-mail-rules-filter-remove": filter, "data-mail-rules-filter-key": filter + ":" + text}
}

// mailRulesPillTooltip marks the text of a rules pill's tooltip.
var mailRulesPillTooltip = templ.Attributes{"data-mail-rules-filter-tooltip": ""}

// mailRulesFolderPill is the text of the pill for the folder whose rules the
// list shows, or "" when it shows every folder's.
func mailRulesFolderPill(ctx context.Context, data models.MailRulesData) string {
	if name := mailRulesFolderFilterName(ctx, data.FolderFilter, data.Accounts); name != "" {
		return i18n.T(ctx, "rules.filters.folder_pill", "folder", name)
	}
	return ""
}

// mailRulesShownFolder is the folder whose rules the list shows, or "" when
// it shows every folder's or no account has the folder asked for.
func mailRulesShownFolder(ctx context.Context, data models.MailRulesData) string {
	if mailRulesFolderFilterName(ctx, data.FolderFilter, data.Accounts) == "" {
		return ""
	}
	return data.FolderFilter
}

// mailRulesActiveFilterCount is how many of the list's filters are on, for
// the Filters button.
func mailRulesActiveFilterCount(ctx context.Context, data models.MailRulesData) int {
	count := 0
	for _, on := range []bool{mailRulesShownFolder(ctx, data) != "", len(data.TagFilter) > 0, len(data.AccountFilter) > 0, data.StatusFilter != "", len(data.ActionFilter) > 0} {
		if on {
			count++
		}
	}
	return count
}

// mailRulesFolderFilterName names the folder the rules list is filtered by,
// with its account, or is "" when no account has it. A special folder is
// named as the sidebar names it; another by its path, as rules name it.
func mailRulesFolderFilterName(ctx context.Context, folderID string, accounts []models.MailRuleAccount) string {
	if folderID == "" {
		return ""
	}
	for _, account := range accounts {
		for _, folder := range account.Folders {
			if folder.ID != folderID {
				continue
			}
			name := mailRuleFolderChoiceName(folder)
			if folder.Role != "" && folder.Role != "custom" {
				name = i18n.FolderName(ctx, folder.Role, folder.Name)
			}
			return i18n.T(ctx, "rules.folder.in_account", "folder", name, "account", mailRuleAccountTitle(account))
		}
	}
	return ""
}

// mailRuleCategoryAddLabel is a categories field's item for a category
// that isn't there yet, {value} standing for the typed text (combobox.Create).
func mailRuleCategoryAddLabel(ctx context.Context) string {
	return i18n.T(ctx, "rules.categories.add_one", "category", "{value}")
}

// mailRuleCategoryChoices is what a categories field lists: every category
// the rules have, then the field's own that aren't among them, so each
// chosen one has its item.
func mailRuleCategoryChoices(all, chosen []string) []string {
	choices := append([]string(nil), all...)
	for _, tag := range chosen {
		if !slices.Contains(choices, tag) {
			choices = append(choices, tag)
		}
	}
	return choices
}

// mailRuleAccountsList is the accounts a rule runs on, as its row carries
// them for the list's filters: "*" for every account.
func mailRuleAccountsList(rule models.MailRule) string {
	if !rule.AccountsChosen {
		return `["*"]`
	}
	return mailRuleJSONList(rule.AccountIDs)
}

// mailRuleActionsList is the kinds of action a rule has, as its row carries
// them for the list's filters.
func mailRuleActionsList(rule models.MailRule) string {
	var kinds []string
	for _, action := range rule.Actions {
		if !slices.Contains(kinds, action.Kind) {
			kinds = append(kinds, action.Kind)
		}
	}
	return mailRuleJSONList(kinds)
}

// mailRulesFilterAccounts are the accounts the list can be filtered by:
// those rules run on, which leaves out Local folders.
func mailRulesFilterAccounts(accounts []models.MailRuleAccount) []models.MailRuleAccount {
	var watched []models.MailRuleAccount
	for _, account := range accounts {
		if mailRuleWatchable(account) {
			watched = append(watched, account)
		}
	}
	return watched
}

// mailRulesFilterAccountNames names the accounts the list is filtered by.
func mailRulesFilterAccountNames(data models.MailRulesData) string {
	var names []string
	for _, account := range data.Accounts {
		if slices.Contains(data.AccountFilter, account.ID) {
			names = append(names, mailRuleAccountTitle(account))
		}
	}
	return strings.Join(names, ", ")
}

// mailRulesFilterActionNames names the kinds of action the list is
// filtered by, in the order the rule form offers them.
func mailRulesFilterActionNames(ctx context.Context, data models.MailRulesData) string {
	var names []string
	for _, kind := range mailRuleActionKinds {
		if slices.Contains(data.ActionFilter, kind) {
			names = append(names, mailRuleActionLabel(ctx, kind))
		}
	}
	return strings.Join(names, ", ")
}

// mailRuleJSONList is a list a rule's row, or the list, carries for the
// list's filters (settings.js filterMailRules): the folders a rule moves
// mail into, its categories, or the values a filter has.
func mailRuleJSONList(ids []string) string {
	if len(ids) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// mailRuleRunSummary is the rule's summary in its run dialog.
func mailRuleRunSummary(ctx context.Context, rule models.MailRule, accounts []models.MailRuleAccount) string {
	return mailRuleListSummary(ctx, rule, accounts)
}

// mailRuleActionText says what an action does, in words.
func mailRuleActionText(ctx context.Context, action models.MailRuleAction, accounts []models.MailRuleAccount) string {
	switch action.Kind {
	case models.MailRuleActionMove:
		return i18n.T(ctx, "rules.action_text.move", "folder", mailRuleFolderName(ctx, action.Folder, accounts))
	case models.MailRuleActionCopy:
		return i18n.T(ctx, "rules.action_text.copy", "folder", mailRuleFolderName(ctx, action.Folder, accounts))
	case models.MailRuleActionLabel:
		return i18n.T(ctx, "rules.action_text.label", "label", action.Label)
	case models.MailRuleActionSetFlagColor, models.MailRuleActionRemoveFlagColor:
		return mailRuleActionLabel(ctx, action.Kind) + " · " + i18n.T(ctx, "mail.flag_color."+action.FlagColor)
	}
	return mailRuleActionLabel(ctx, action.Kind)
}

type mailRuleIndexedCondition struct {
	index     int
	condition models.MailRuleCondition
}

// mailRuleConditionGroups splits a rule's conditions, which come grouped,
// into their groups, keeping each one's place in the form.
func mailRuleConditionGroups(rule models.MailRule) [][]mailRuleIndexedCondition {
	var groups [][]mailRuleIndexedCondition
	for i, condition := range rule.Conditions {
		if i == 0 || condition.Group != rule.Conditions[i-1].Group {
			groups = append(groups, nil)
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], mailRuleIndexedCondition{i, condition})
	}
	return groups
}

// mailRuleCompactControl keeps a condition's fields low, so a rule with many
// conditions stays short.
const mailRuleCompactControl = "bg-background h-8 md:text-xs"

// mailRuleListSummary says in a line who a rule is for, how much it tests
// and what it does: "All accounts · 3 conditions in 2 groups · Archive".
func mailRuleListSummary(ctx context.Context, rule models.MailRule, accounts []models.MailRuleAccount) string {
	return mailRuleAccountName(ctx, rule, accounts) + " · " + mailRuleConditionsCount(ctx, rule) + " · " + mailRuleActionsText(ctx, rule, accounts)
}

// mailRuleSearchText is what the rules search looks in, in lower case: the
// rule's name, its line in the list, the accounts it is for and each
// condition and action in words, with the folders they name, so a folder's
// name finds the rules that move mail to it or test for it.
func mailRuleSearchText(ctx context.Context, rule models.MailRule, accounts []models.MailRuleAccount) string {
	parts := []string{rule.Name, mailRuleListSummary(ctx, rule, accounts)}
	for _, account := range accounts {
		if rule.AccountsChosen && slices.Contains(rule.AccountIDs, account.ID) {
			parts = append(parts, mailRuleAccountTitle(account), account.Name)
		}
	}
	for _, condition := range rule.Conditions {
		if condition.Folder != nil {
			parts = append(parts, mailRuleFieldLabel(ctx, condition.Field), mailRuleFolderName(ctx, condition.Folder, accounts), condition.Folder.Path)
			continue
		}
		value := condition.Value
		if condition.Field == models.MailRuleFieldAge {
			value = mailRuleAgeText(ctx, value)
		}
		parts = append(parts, mailRuleFieldLabel(ctx, condition.Field), mailRuleOperatorLabel(ctx, condition.Operator), value)
	}
	for _, action := range rule.Actions {
		if action.Folder != nil {
			parts = append(parts, action.Folder.Path)
		}
	}
	parts = append(parts, rule.Tags...)
	return strings.ToLower(strings.Join(parts, " "))
}

// mailRulesSelectionItemClass is an item of the selected rules' menu, in the
// destructive color for Delete.
func mailRulesSelectionItemClass(destructive bool) string {
	if destructive {
		return "justify-start gap-2 text-destructive hover:text-destructive focus:text-destructive"
	}
	return "justify-start gap-2 disabled:pointer-events-none disabled:opacity-50"
}

// mailRuleConditionsCount counts a rule's conditions, and its groups when
// it has more than one: "1 condition", "3 conditions in 2 groups".
func mailRuleConditionsCount(ctx context.Context, rule models.MailRule) string {
	count := i18n.N(ctx, "rules.conditions", len(rule.Conditions))
	if groups := len(mailRuleConditionGroups(rule)); groups > 1 {
		return i18n.T(ctx, "rules.conditions_in_groups", "conditions", count, "groups", groups)
	}
	return count
}

func mailRuleActionsText(ctx context.Context, rule models.MailRule, accounts []models.MailRuleAccount) string {
	actions := make([]string, 0, len(rule.Actions))
	for _, action := range rule.Actions {
		actions = append(actions, mailRuleActionText(ctx, action, accounts))
	}
	return strings.Join(actions, ", ")
}

// mailRuleAccountName says which accounts a rule is for.
func mailRuleAccountName(ctx context.Context, rule models.MailRule, accounts []models.MailRuleAccount) string {
	if !rule.AccountsChosen {
		return i18n.T(ctx, "rules.accounts.all")
	}
	var names []string
	for _, account := range accounts {
		if slices.Contains(rule.AccountIDs, account.ID) {
			names = append(names, mailRuleAccountTitle(account))
		}
	}
	switch len(names) {
	case 0:
		return i18n.T(ctx, "rules.accounts.none")
	case 1:
		return names[0]
	case 2:
		return i18n.T(ctx, "rules.accounts.two", "first", names[0], "second", names[1])
	}
	return i18n.T(ctx, "rules.accounts.many", "count", len(names))
}

// mailRuleAccountColor is the color of the one account a rule is for, or
// "" when it is for more than one.
func mailRuleAccountColor(rule models.MailRule, accounts []models.MailRuleAccount) string {
	if !rule.AccountsChosen || len(rule.AccountIDs) != 1 {
		return ""
	}
	for _, account := range accounts {
		if account.ID == rule.AccountIDs[0] {
			return account.Color
		}
	}
	return ""
}

// mailRuleRunScopes are the folders every account has that a rule can be
// run on, in each account it is for.
func mailRuleRunScopes(ctx context.Context, rule models.MailRule, accounts []models.MailRuleAccount) []folderFieldExtra {
	watched := 0
	for _, account := range accounts {
		if mailRuleWatchable(account) && rule.WatchesAccount(account.ID) {
			watched++
		}
	}
	roles := mailRuleRoleChoices(ctx, "inbox", "archive", "junk", "trash")
	if watched > 1 {
		for i := range roles {
			roles[i].Label = i18n.T(ctx, "rules.run.each_account", "folder", roles[i].Label)
		}
	}
	return roles
}

// MailRuleRunScopeName names the folder chosen for a run.
func MailRuleRunScopeName(ctx context.Context, scope string, accounts []models.MailRuleAccount) string {
	kind, rest, _ := strings.Cut(scope, ":")
	if kind == "role" {
		return mailRuleRoleLabel(ctx, rest)
	}
	return mailRuleFolderName(ctx, &models.MailRuleFolderTarget{FolderID: rest}, accounts)
}

// mailRuleCount writes a count with the language's digit grouping: 12,345.
func mailRuleCount(ctx context.Context, n int) string {
	return i18n.Number(ctx, n)
}

// MailRuleMessages counts messages in words: "1 message", "2,500 messages".
func MailRuleMessages(ctx context.Context, n int) string {
	return mailRuleCountOf(ctx, "rules.messages", n)
}

// mailRuleCountOf fills a counted message with n, written with the
// language's digit grouping.
func mailRuleCountOf(ctx context.Context, key string, n int, args ...any) string {
	return i18n.N(ctx, key, n, append([]any{"count", mailRuleCount(ctx, n)}, args...)...)
}

// mailRuleRunScopeOpen reports whether the folder of a run can still be
// changed: not while it is changing mail.
func mailRuleRunScopeOpen(run *models.MailRuleRunData) bool {
	return run.State != models.MailRuleRunRunning
}

// mailRuleDialogWidth is the rule dialog's width: wide for a rule's form,
// narrower for a run, which only counts.
func mailRuleDialogWidth(data models.MailRulesData) string {
	if data.Run != nil {
		return "sm:max-w-xl"
	}
	if data.TagChange != nil {
		return "sm:max-w-md"
	}
	if data.Import != nil {
		return "sm:max-w-2xl"
	}
	return "sm:max-w-3xl"
}

// MailRuleRunDoneNotice says what a finished run by hand did, or the run that
// turning on a rule on the age of mail started.
func MailRuleRunDoneNotice(ctx context.Context, run models.MailRuleRunData) string {
	if run.TurnOn {
		notice := i18n.T(ctx, "rules.turn_on.done.nothing")
		if run.Changed > 0 {
			notice = mailRuleCountOf(ctx, "rules.turn_on.done.changed", run.Changed)
		}
		if run.Failed > 0 {
			notice += " " + mailRuleCountOf(ctx, "rules.run.done.failed", run.Failed)
		}
		return notice
	}
	if run.Changed == 0 {
		return i18n.T(ctx, "rules.run.done.nothing")
	}
	notice := mailRuleCountOf(ctx, "rules.run.done.changed", run.Changed, "scope", run.ScopeName)
	if run.Unchanged > 0 {
		notice += " " + mailRuleCountOf(ctx, "rules.run.done.unchanged", run.Unchanged)
	}
	if run.Failed > 0 {
		notice += " " + mailRuleCountOf(ctx, "rules.run.done.failed", run.Failed)
	}
	return notice
}

// MailRuleActionOffered reports whether the action at index may become kind:
// mail goes to one place only, so once another action moves it, no further
// move is offered, and an action already there isn't offered twice. A rule
// can add several labels, and copy mail to several folders.
func MailRuleActionOffered(actions []models.MailRuleAction, index int, kind string) bool {
	for i, other := range actions {
		if i == index {
			continue
		}
		if mailrules.MovesMessage(kind) && mailrules.MovesMessage(other.Kind) {
			return false
		}
		if kind != models.MailRuleActionLabel && kind != models.MailRuleActionCopy && other.Kind == kind {
			return false
		}
	}
	return true
}

func mailRuleCanAddCondition(rule *models.MailRule) bool {
	return len(rule.Conditions) < mailrules.MaxConditions
}

func mailRuleCanAddAction(rule *models.MailRule) bool {
	return len(rule.Actions) < mailrules.MaxActions
}

// mailRuleSentence starts a text of the activity with a capital.
func mailRuleSentence(text string) string {
	if text == "" {
		return text
	}
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(first)) + text[size:]
}

// mailRuleActivityRuleName names an entry's rule; a rule deleted before a
// run by hand finished has no name stored.
func mailRuleActivityRuleName(ctx context.Context, run models.MailRuleRun) string {
	if run.RuleName == "" {
		return i18n.T(ctx, "rules.activity.deleted_rule")
	}
	return run.RuleName
}

// mailRuleActivityDetail says, under an entry, which rule it was and what
// it did: "Newsletters · From news@example.com · Archived".
func mailRuleActivityDetail(ctx context.Context, run models.MailRuleRun) string {
	parts := []string{mailRuleActivityRuleName(ctx, run)}
	if run.MessageID == 0 {
		if run.Trigger == models.MailRuleTriggerManual {
			parts = append(parts, i18n.T(ctx, "rules.activity.by_hand"))
		}
		return strings.Join(parts, " · ")
	}
	if run.FromEmail != "" {
		parts = append(parts, i18n.T(ctx, "rules.activity.from", "email", run.FromEmail))
	}
	switch run.Trigger {
	case models.MailRuleTriggerManual:
		parts = append(parts, i18n.T(ctx, "rules.activity.by_hand"))
	case models.MailRuleTriggerSchedule:
		parts = append(parts, i18n.T(ctx, "rules.activity.daily"))
	}
	if run.Detail != "" {
		parts = append(parts, mailRuleSentence(mailrules.DetailText(ctx, run.Detail)))
	}
	return strings.Join(parts, " · ")
}

// mailRuleActivityTime says when an entry happened: the time today, the
// day this year, or the date.
func mailRuleActivityTime(ctx context.Context, at, now time.Time) string {
	now = now.In(at.Location())
	dates := i18n.Dates(ctx)
	switch {
	case at.Year() == now.Year() && at.YearDay() == now.YearDay():
		return dates.Time(at)
	case at.Year() == now.Year():
		return dates.ShortDateTime(at)
	}
	return dates.Date(at)
}

// mailRuleActivityMessageURL opens the message an entry names, in a folder
// it shows in now.
func mailRuleActivityMessageURL(run models.MailRuleRun) string {
	return "/folder/" + url.PathEscape(run.FolderID) + "/" + strconv.FormatInt(run.MessageID, 10)
}

// mailRuleActivityMorePath shows the activity with more entries, filtered
// as it is.
func mailRuleActivityMorePath(data models.MailRuleActivityData) string {
	query := url.Values{"limit": {strconv.Itoa(data.Limit + 50)}}
	if data.RuleID != "" {
		query.Set("rule", data.RuleID)
	}
	if data.FailedOnly {
		query.Set("failed", "1")
	}
	return mailRulePath("/activity/list?" + query.Encode())
}

// mailRuleForGoodValue is the form's value for whether mail moved from
// another account is deleted there for good.
func mailRuleForGoodValue(forGood bool) string {
	if forGood {
		return "1"
	}
	return "0"
}

// mailRuleTargetIn reports whether a rule's folder is one of the account's.
func mailRuleTargetIn(target *models.MailRuleFolderTarget, account models.MailRuleAccount) bool {
	if target == nil || target.FolderID == "" {
		return false
	}
	if target.AccountID == account.ID {
		return true
	}
	for _, folder := range account.Folders {
		if folder.ID == target.FolderID {
			return true
		}
	}
	return false
}

// selectChoice is one choice of a dropdown whose choices are worked out
// before it is drawn, such as a rule's.
type selectChoice struct {
	Value string
	Label string
	// Disabled shows the choice but doesn't offer it.
	Disabled bool
}

// pairChoices makes choices of [value, label] pairs.
func pairChoices(pairs [][2]string) []selectChoice {
	choices := make([]selectChoice, len(pairs))
	for i, pair := range pairs {
		choices[i] = selectChoice{Value: pair[0], Label: pair[1]}
	}
	return choices
}

// selectChoiceLabel names the choice with value, or is empty when the
// dropdown doesn't offer it.
func selectChoiceLabel(choices []selectChoice, value string) string {
	for _, choice := range choices {
		if choice.Value == value {
			return choice.Label
		}
	}
	return ""
}

// mailRuleFieldChoices are the parts of a message a condition can test.
// Flag colors are offered when an account of the rule keeps them, or when
// the condition tests them already.
func mailRuleFieldChoices(ctx context.Context, rule models.MailRule, condition models.MailRuleCondition, accounts []models.MailRuleAccount) []selectChoice {
	var choices []selectChoice
	for _, field := range mailRuleFields {
		if field != models.MailRuleFieldFlagColor || field == condition.Field || mailRuleOffersFlagColors(rule, accounts) {
			choices = append(choices, selectChoice{Value: field, Label: mailRuleFieldLabel(ctx, field)})
		}
	}
	return choices
}

// mailRuleOperatorChoices are the ways a condition can compare: is or
// isn't for a folder or a flag color, the text operators otherwise.
func mailRuleOperatorChoices(ctx context.Context, condition models.MailRuleCondition) []selectChoice {
	if condition.Field == models.MailRuleFieldFolder || condition.Field == models.MailRuleFieldFlagColor {
		return []selectChoice{
			{Value: models.MailRuleOpIs, Label: i18n.T(ctx, "rules.op.is")},
			{Value: models.MailRuleOpIsNot, Label: i18n.T(ctx, "rules.op.is_not")},
		}
	}
	choices := make([]selectChoice, 0, len(MailRuleTextOperators))
	for _, operator := range MailRuleTextOperators {
		choices = append(choices, selectChoice{Value: operator, Label: mailRuleOperatorLabel(ctx, operator)})
	}
	return choices
}

// mailRuleActionChoices are the kinds an action row can be: those the
// rule's other actions leave open, flag colors only when an account of the
// rule keeps them, and always the row's own.
func mailRuleActionChoices(ctx context.Context, data models.MailRulesData, rule models.MailRule, index int, action models.MailRuleAction) []selectChoice {
	var choices []selectChoice
	for _, kind := range mailRuleActionKinds {
		if kind == models.MailRuleActionCopy && kind != action.Kind && !mailRuleOffersCopy(rule, data.Accounts) {
			continue
		}
		if MailRuleActionOffered(rule.Actions, index, kind) && (kind == action.Kind || kind != models.MailRuleActionSetFlagColor && kind != models.MailRuleActionRemoveFlagColor || mailRuleOffersFlagColors(rule, data.Accounts)) {
			choices = append(choices, selectChoice{Value: kind, Label: mailRuleActionLabel(ctx, kind)})
		}
	}
	return choices
}
