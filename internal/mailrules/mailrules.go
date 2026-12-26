// Package mailrules checks mail rules and tells which messages they match.
// It does not act on mail; storage applies what a matching rule asks for.
package mailrules

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// Limits on what a rule may hold.
const (
	MaxNameLength    = 120
	MaxValueLength   = 500
	MaxConditions    = 20
	MaxActions       = 10
	MaxRulesPerOwner = 500
	MaxTagLength     = 40
	MaxTagsPerRule   = 10
)

// CleanTag is a tag as rules keep it: without the spaces at its ends or the
// # it may be written with, with each run of spaces made one, and without
// invisible control characters. It is "" when nothing is left.
func CleanTag(tag string) string {
	tag = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, tag)
	tag = strings.Join(strings.Fields(tag), " ")
	return strings.TrimSpace(strings.TrimLeft(tag, "#"))
}

// TagError is a tag refused, or too many tags, saying why for the person who
// wrote them to change them.
type TagError string

func (e TagError) Error() string { return string(e) }

// ErrTooManyTags is a rule given more tags than one may have.
var ErrTooManyTags = TagError(fmt.Sprintf("a rule can have at most %d tags", MaxTagsPerRule))

// CheckTag cleans a tag and says why it can't be one, as a TagError: there's
// nothing left of it, it is too long, or it has a comma, which the tags
// field separates tags with.
func CheckTag(tag string) (string, error) {
	tag = CleanTag(tag)
	switch {
	case tag == "":
		return "", TagError("enter the tag to add")
	case strings.Contains(tag, ","):
		return "", TagError("a tag can't contain a comma")
	case utf8.RuneCountInString(tag) > MaxTagLength:
		return "", TagError(fmt.Sprintf("a tag can be at most %d characters", MaxTagLength))
	}
	return tag, nil
}

// checkTags cleans a rule's tags: empty ones go, and so does a tag that
// repeats another but for its capitals, the first spelling staying.
func checkTags(tags []string) ([]string, error) {
	kept := tags[:0]
	seen := map[string]bool{}
	for _, tag := range tags {
		if CleanTag(tag) == "" {
			continue
		}
		tag, err := CheckTag(tag)
		if err != nil {
			return nil, err
		}
		if key := strings.ToLower(tag); !seen[key] {
			seen[key] = true
			kept = append(kept, tag)
		}
	}
	if len(kept) > MaxTagsPerRule {
		return nil, ErrTooManyTags
	}
	if len(kept) == 0 {
		return nil, nil
	}
	return kept, nil
}

// TargetRoles are the folder roles a rule may name for any account.
var TargetRoles = []string{"inbox", "archive", "trash", "junk", "sent", "drafts"}

// ErrFlagColor indicates a missing or invalid flag color in the rule form.
var ErrFlagColor = errors.New("choose a flag color")

// Message is what rules see of a message: its headers as synced, and the
// folders it shows in.
type Message struct {
	// Now and Newest are what age conditions compare: the time of the check,
	// and the date of the newest message in the conversation. Mail that just
	// arrived has neither, so an age condition never holds for it.
	Now               time.Time
	Newest            time.Time
	FromName          string
	FromEmail         string
	To                []Address
	CC                []Address
	Subject           string
	ListID            string
	Folders           []Folder
	FlagColor         keywords.FlagColor
	SupportsFlagColor bool
}

// Address is one recipient.
type Address struct {
	Name  string
	Email string
}

// Folder is one folder a message shows in.
type Folder struct {
	ID   string
	Role string
}

// InFolderRole reports whether the message shows in a folder with that role.
func (m Message) InFolderRole(role string) bool {
	for _, folder := range m.Folders {
		if sameRole(folder.Role, role) {
			return true
		}
	}
	return false
}

// sameRole treats junk and spam as one role: providers call the folder
// either.
func sameRole(a, b string) bool {
	if a == "spam" {
		a = "junk"
	}
	if b == "spam" {
		b = "junk"
	}
	return a != "" && a == b
}

// Rule is a rule ready to be matched: checked, with its patterns compiled.
type Rule struct {
	models.MailRule
	patterns []*regexp.Regexp
	ages     []Age
}

// Compile checks a rule and prepares it for matching.
func Compile(rule models.MailRule) (*Rule, error) {
	if err := Validate(&rule); err != nil {
		return nil, err
	}
	compiled := &Rule{MailRule: rule, patterns: make([]*regexp.Regexp, len(rule.Conditions)), ages: make([]Age, len(rule.Conditions))}
	for i, condition := range rule.Conditions {
		if condition.Operator == models.MailRuleOpMatches {
			compiled.patterns[i] = regexp.MustCompile("(?i)" + condition.Value)
		}
		if condition.Field == models.MailRuleFieldAge {
			age, err := ParseAge(condition.Value)
			if err != nil {
				return nil, err
			}
			compiled.ages[i] = age
		}
	}
	return compiled, nil
}

// GroupConditions puts a rule's conditions in their groups, numbered from 0
// in order with each group's conditions together, and reads a rule from
// before groups, which matched when any condition held, as one group per
// condition.
func GroupConditions(rule *models.MailRule) {
	if !rule.MatchAll {
		for i := range rule.Conditions {
			rule.Conditions[i].Group = i
		}
		rule.MatchAll = true
	}
	number := map[int]int{}
	for _, condition := range rule.Conditions {
		if _, ok := number[condition.Group]; !ok {
			number[condition.Group] = len(number)
		}
	}
	for i := range rule.Conditions {
		rule.Conditions[i].Group = number[rule.Conditions[i].Group]
	}
	slices.SortStableFunc(rule.Conditions, func(a, b models.MailRuleCondition) int { return a.Group - b.Group })
}

// Validate checks a rule and puts it in the form it is stored in: trimmed,
// grouped, with lower-case values where case doesn't matter. Its error is
// shown to the person who wrote the rule.
func Validate(rule *models.MailRule) error {
	return validate(rule, false)
}

// ValidateImported checks a rule read from a rules file, as Validate does,
// but also takes what the import couldn't find here: folders with no ID
// (MailRuleFolderTarget.Missing), and no account left of the accounts it
// was for. Such a rule is kept to be fixed, and doesn't run until it is.
func ValidateImported(rule *models.MailRule) error {
	return validate(rule, true)
}

func validate(rule *models.MailRule, imported bool) error {
	GroupConditions(rule)
	rule.Name = strings.TrimSpace(rule.Name)
	accounts := rule.AccountIDs[:0]
	for _, id := range rule.AccountIDs {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(accounts, id) {
			accounts = append(accounts, id)
		}
	}
	rule.AccountIDs = accounts
	if !rule.AccountsChosen {
		rule.AccountIDs = nil
	} else if len(rule.AccountIDs) == 0 && !imported {
		return errors.New("choose the accounts the rule is for")
	}
	if rule.Name == "" {
		return errors.New("give the rule a name")
	}
	tags, err := checkTags(rule.Tags)
	if err != nil {
		return err
	}
	rule.Tags = tags
	if utf8.RuneCountInString(rule.Name) > MaxNameLength {
		return fmt.Errorf("the name can be at most %d characters", MaxNameLength)
	}
	if len(rule.Conditions) == 0 {
		return errors.New("add at least one condition")
	}
	if len(rule.Conditions) > MaxConditions {
		return fmt.Errorf("a rule can have at most %d conditions", MaxConditions)
	}
	for i := range rule.Conditions {
		if err := validateCondition(&rule.Conditions[i], imported); err != nil {
			return err
		}
	}
	if len(rule.Actions) == 0 {
		return errors.New("add at least one action")
	}
	if len(rule.Actions) > MaxActions {
		return fmt.Errorf("a rule can have at most %d actions", MaxActions)
	}
	seen := map[string]bool{}
	location := ""
	for i := range rule.Actions {
		action := &rule.Actions[i]
		if err := validateAction(action, imported); err != nil {
			return err
		}
		if MovesMessage(action.Kind) {
			if location != "" {
				return errors.New("a rule can only move mail to one place")
			}
			location = action.Kind
		}
		key := action.Kind + "\x00" + strings.ToLower(action.Label)
		if action.Kind == models.MailRuleActionCopy {
			// Copies can go to several folders, but once to each. One an
			// import didn't find is known by its account and path.
			key += action.Folder.FolderID
			if action.Folder.Missing() {
				key += "\x00" + action.Folder.AccountName + "\x00" + action.Folder.Path
			}
		}
		if seen[key] {
			return errors.New("the rule has the same action twice")
		}
		seen[key] = true
	}
	return nil
}

// MovesMessage reports whether an action takes a message out of the folder
// it is in.
func MovesMessage(kind string) bool {
	switch kind {
	case models.MailRuleActionMove, models.MailRuleActionArchive, models.MailRuleActionTrash, models.MailRuleActionSpam:
		return true
	}
	return false
}

// PutsMessage reports whether an action puts a message, or a copy of it, in
// a folder.
func PutsMessage(kind string) bool {
	return MovesMessage(kind) || kind == models.MailRuleActionCopy
}

// ErrCopyFolder is a copy to a folder of the account the message is in. A
// rule only copies mail to other accounts.
var ErrCopyFolder = errors.New("choose a folder of another account to copy mail to")

// CopiesWithinAccount reports whether a rule is for one account and copies
// its mail to a folder of that same account, so it could never copy any.
func CopiesWithinAccount(rule models.MailRule) bool {
	if !rule.AccountsChosen || len(rule.AccountIDs) != 1 {
		return false
	}
	for _, action := range rule.Actions {
		if action.Kind == models.MailRuleActionCopy && action.Folder != nil && action.Folder.AccountID == rule.AccountIDs[0] {
			return true
		}
	}
	return false
}

func validateCondition(condition *models.MailRuleCondition, imported bool) error {
	condition.Field = strings.TrimSpace(condition.Field)
	condition.Operator = strings.TrimSpace(condition.Operator)
	if condition.Field == models.MailRuleFieldFolder {
		if condition.Operator != models.MailRuleOpIs && condition.Operator != models.MailRuleOpIsNot {
			return errors.New("a folder condition can only be \"is\" or \"is not\"")
		}
		condition.Value = ""
		return validateFolderTarget(condition.Folder, imported)
	}
	condition.Folder = nil
	if condition.Field == models.MailRuleFieldAge {
		if condition.Operator != models.MailRuleOpOlderThan {
			return fmt.Errorf("unknown comparison %q", condition.Operator)
		}
		age, err := ParseAge(condition.Value)
		if err != nil {
			return err
		}
		condition.Value = age.String()
		return nil
	}
	if condition.Field == models.MailRuleFieldFlagColor {
		if !keywords.ParseFlagColor(condition.Value).Valid() || (condition.Operator != models.MailRuleOpIs && condition.Operator != models.MailRuleOpIsNot) {
			return ErrFlagColor
		}
		return nil
	}
	switch condition.Field {
	case models.MailRuleFieldFrom, models.MailRuleFieldTo, models.MailRuleFieldCC, models.MailRuleFieldRecipients,
		models.MailRuleFieldSubject, models.MailRuleFieldListID:
	default:
		return fmt.Errorf("unknown condition %q", condition.Field)
	}
	condition.Value = strings.TrimSpace(condition.Value)
	if condition.Value == "" {
		return errors.New("every condition needs something to compare with")
	}
	if utf8.RuneCountInString(condition.Value) > MaxValueLength {
		return fmt.Errorf("a condition can be at most %d characters", MaxValueLength)
	}
	switch condition.Operator {
	case models.MailRuleOpContains, models.MailRuleOpNotContains, models.MailRuleOpIs, models.MailRuleOpIsNot,
		models.MailRuleOpStartsWith, models.MailRuleOpEndsWith:
	case models.MailRuleOpMatches:
		if _, err := regexp.Compile("(?i)" + condition.Value); err != nil {
			return fmt.Errorf("%q is not a valid pattern", condition.Value)
		}
	default:
		return fmt.Errorf("unknown comparison %q", condition.Operator)
	}
	return nil
}

func validateAction(action *models.MailRuleAction, imported bool) error {
	action.Kind = strings.TrimSpace(action.Kind)
	if action.Kind != models.MailRuleActionMove {
		action.ForGood = false
	}
	if action.Kind != models.MailRuleActionSetFlagColor && action.Kind != models.MailRuleActionRemoveFlagColor {
		action.FlagColor = ""
	}
	switch action.Kind {
	case models.MailRuleActionMove:
		action.Label = ""
		if action.Folder == nil {
			return errors.New("choose the folder to move mail to")
		}
		if action.Folder.Role == "sent" || action.Folder.Role == "drafts" {
			return errors.New("mail can't be moved to Sent or Drafts")
		}
		if err := validateFolderTarget(action.Folder, imported); err != nil {
			return err
		}
		// A folder named by role is in the message's own account, where a
		// move is just a move.
		if action.Folder.Role != "" {
			action.ForGood = false
		}
		return nil
	case models.MailRuleActionCopy:
		action.Label = ""
		if action.Folder == nil {
			return errors.New("choose the folder to copy mail to")
		}
		// A folder named by role is in the message's own account.
		if action.Folder.Role != "" {
			return ErrCopyFolder
		}
		return validateFolderTarget(action.Folder, imported)
	case models.MailRuleActionLabel:
		action.Folder = nil
		action.Label = strings.TrimSpace(action.Label)
		if action.Label == "" {
			return errors.New("enter the label to add")
		}
		if utf8.RuneCountInString(action.Label) > MaxValueLength {
			return fmt.Errorf("a label can be at most %d characters", MaxValueLength)
		}
	case models.MailRuleActionArchive, models.MailRuleActionTrash, models.MailRuleActionSpam,
		models.MailRuleActionMarkRead, models.MailRuleActionStar:
		action.Folder, action.Label = nil, ""
	case models.MailRuleActionSetFlagColor, models.MailRuleActionRemoveFlagColor:
		action.Folder, action.Label = nil, ""
		if !keywords.ParseFlagColor(action.FlagColor).Valid() {
			return ErrFlagColor
		}
	default:
		return fmt.Errorf("unknown action %q", action.Kind)
	}
	return nil
}

func validateFolderTarget(target *models.MailRuleFolderTarget, imported bool) error {
	if target == nil {
		return errors.New("choose a folder")
	}
	target.Role = strings.TrimSpace(target.Role)
	target.FolderID = strings.TrimSpace(target.FolderID)
	target.Path = strings.TrimSpace(target.Path)
	target.AccountName = strings.TrimSpace(target.AccountName)
	if target.Role != "" {
		if target.Role == "spam" {
			target.Role = "junk"
		}
		valid := false
		for _, role := range TargetRoles {
			valid = valid || role == target.Role
		}
		if !valid {
			return fmt.Errorf("unknown folder %q", target.Role)
		}
		target.FolderID, target.Path, target.AccountID, target.AccountName = "", "", "", ""
		target.TurnOnWhenFound = false
		return nil
	}
	target.AccountID = strings.TrimSpace(target.AccountID)
	if target.FolderID != "" {
		target.AccountName, target.TurnOnWhenFound = "", false
		return nil
	}
	// A folder an import didn't find is kept by its name, to show it.
	if !imported || target.Path == "" {
		return errors.New("choose a folder")
	}
	// Only a folder of an account that is here can be found later.
	target.TurnOnWhenFound = target.TurnOnWhenFound && target.AccountID != ""
	return nil
}

// Match reports whether the rule's conditions hold for the message. Mail in
// Sent and Drafts is mail the owner wrote, and only matches a rule that names
// that folder in a folder condition, or, in Sent, a group that tests how old
// mail is.
func (r *Rule) Match(m Message) bool {
	for _, group := range r.groups() {
		if r.reaches(group, m) && r.groupHolds(group, m) {
			return true
		}
	}
	return false
}

// MatchAged is Match for the daily check of old mail: only groups with an age
// condition count, and mail in Spam and Trash is left alone unless the group
// names that folder.
func (r *Rule) MatchAged(m Message) bool {
	for _, group := range r.groups() {
		if r.tests(group, models.MailRuleFieldAge) && r.reaches(group, m) && !r.throwsAway(group, m) && r.groupHolds(group, m) {
			return true
		}
	}
	return false
}

// AgedIn reports whether the daily check looks at a folder for the rule, and
// how old mail there has to be at least: only mail from before the time it
// returns can match. The check looks in the folder a group names, or for a
// group that names none, in every folder but Spam, Trash and Drafts.
func (r *Rule) AgedIn(folder Folder, now time.Time) (before time.Time, ok bool) {
	alone := Message{Folders: []Folder{folder}}
	for _, group := range r.groups() {
		if !r.tests(group, models.MailRuleFieldAge) {
			continue
		}
		// Mail can be in several folders, so a group that names two is
		// looked for in the first.
		named, in, left := false, true, false
		oldest := time.Time{}
		for i := group.start; i < group.end; i++ {
			condition := r.Conditions[i]
			switch {
			case condition.Field == models.MailRuleFieldAge:
				if cutoff := r.ages[i].Before(now); oldest.IsZero() || cutoff.Before(oldest) {
					oldest = cutoff
				}
			case condition.Field == models.MailRuleFieldFolder && condition.Operator == models.MailRuleOpIs:
				if !named {
					named, in = true, inFolder(alone, *condition.Folder)
				}
			case condition.Field == models.MailRuleFieldFolder:
				left = left || inFolder(alone, *condition.Folder)
			}
		}
		if !named {
			in = !alone.InFolderRole("junk") && !alone.InFolderRole("trash")
		}
		if !in || left || alone.InFolderRole("drafts") {
			continue
		}
		if !ok || oldest.After(before) {
			before, ok = oldest, true
		}
	}
	return before, ok
}

// AgedNames reports whether a group with an age condition asks for mail to be
// in the folder.
func (r *Rule) AgedNames(folder Folder) bool {
	for _, group := range r.groups() {
		if r.tests(group, models.MailRuleFieldAge) && r.groupNames(group, folder) {
			return true
		}
	}
	return false
}

// conditionGroup is a group of a rule's conditions, from start up to end.
type conditionGroup struct{ start, end int }

// groups are the rule's groups; conditions come grouped, so each is a run of
// them.
func (r *Rule) groups() []conditionGroup {
	var groups []conditionGroup
	for i, condition := range r.Conditions {
		if i == 0 || condition.Group != r.Conditions[i-1].Group {
			groups = append(groups, conditionGroup{i, i})
		}
		groups[len(groups)-1].end = i + 1
	}
	return groups
}

func (r *Rule) groupHolds(group conditionGroup, m Message) bool {
	for i := group.start; i < group.end; i++ {
		if !r.holds(i, r.Conditions[i], m) {
			return false
		}
	}
	return true
}

// tests reports whether a condition of the group is on field.
func (r *Rule) tests(group conditionGroup, field string) bool {
	for i := group.start; i < group.end; i++ {
		if r.Conditions[i].Field == field {
			return true
		}
	}
	return false
}

// reaches reports whether the group may match mail in the message's folders:
// not mail the owner wrote, as Match says.
func (r *Rule) reaches(group conditionGroup, m Message) bool {
	if r.namesOwnMail() {
		return true
	}
	return !m.InFolderRole("drafts") && (!m.InFolderRole("sent") || r.tests(group, models.MailRuleFieldAge))
}

// throwsAway reports whether the message is in Spam or Trash without the
// group naming that folder.
func (r *Rule) throwsAway(group conditionGroup, m Message) bool {
	for _, folder := range m.Folders {
		if (sameRole(folder.Role, "junk") || sameRole(folder.Role, "trash")) && !r.groupNames(group, folder) {
			return true
		}
	}
	return false
}

func (r *Rule) groupNames(group conditionGroup, folder Folder) bool {
	for i := group.start; i < group.end; i++ {
		condition := r.Conditions[i]
		if condition.Field == models.MailRuleFieldFolder && condition.Operator == models.MailRuleOpIs && inFolder(Message{Folders: []Folder{folder}}, *condition.Folder) {
			return true
		}
	}
	return false
}

func (r *Rule) namesOwnMail() bool {
	for _, condition := range r.Conditions {
		if condition.Field == models.MailRuleFieldFolder && condition.Operator == models.MailRuleOpIs && condition.Folder != nil &&
			(condition.Folder.Role == "sent" || condition.Folder.Role == "drafts") {
			return true
		}
	}
	return false
}

func (r *Rule) holds(i int, condition models.MailRuleCondition, m Message) bool {
	if condition.Field == models.MailRuleFieldAge {
		return !m.Now.IsZero() && !m.Newest.IsZero() && m.Newest.Before(r.ages[i].Before(m.Now))
	}
	if condition.Field == models.MailRuleFieldFlagColor {
		if !m.SupportsFlagColor {
			return false
		}
		matches := m.FlagColor == keywords.ParseFlagColor(condition.Value)
		return matches == (condition.Operator == models.MailRuleOpIs)
	}
	if condition.Field == models.MailRuleFieldFolder {
		in := inFolder(m, *condition.Folder)
		if condition.Operator == models.MailRuleOpIsNot {
			return !in
		}
		return in
	}
	var values []string
	switch condition.Field {
	case models.MailRuleFieldFrom:
		values = []string{m.FromEmail, m.FromName}
	case models.MailRuleFieldTo:
		values = addressValues(m.To)
	case models.MailRuleFieldCC:
		values = addressValues(m.CC)
	case models.MailRuleFieldRecipients:
		values = append(addressValues(m.To), addressValues(m.CC)...)
	case models.MailRuleFieldSubject:
		values = []string{m.Subject}
	case models.MailRuleFieldListID:
		values = []string{m.ListID}
	}
	// A negative comparison holds when the positive one holds for none of
	// the values: "From doesn't contain x" means neither name nor address.
	operator, negate := condition.Operator, false
	switch operator {
	case models.MailRuleOpNotContains:
		operator, negate = models.MailRuleOpContains, true
	case models.MailRuleOpIsNot:
		operator, negate = models.MailRuleOpIs, true
	}
	want := strings.ToLower(condition.Value)
	for _, value := range values {
		if value == "" {
			continue
		}
		if compare(operator, strings.ToLower(value), want, r.patterns[i], value) {
			return !negate
		}
	}
	return negate
}

func compare(operator, value, want string, pattern *regexp.Regexp, original string) bool {
	switch operator {
	case models.MailRuleOpContains:
		return strings.Contains(value, want)
	case models.MailRuleOpIs:
		return value == want
	case models.MailRuleOpStartsWith:
		return strings.HasPrefix(value, want)
	case models.MailRuleOpEndsWith:
		return strings.HasSuffix(value, want)
	case models.MailRuleOpMatches:
		return pattern != nil && pattern.MatchString(original)
	}
	return false
}

func addressValues(addresses []Address) []string {
	values := make([]string, 0, len(addresses)*2)
	for _, address := range addresses {
		values = append(values, address.Email, address.Name)
	}
	return values
}

func inFolder(m Message, target models.MailRuleFolderTarget) bool {
	if target.Role != "" {
		return m.InFolderRole(target.Role)
	}
	for _, folder := range m.Folders {
		if folder.ID == target.FolderID {
			return true
		}
	}
	return false
}
