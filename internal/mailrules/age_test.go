package mailrules

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func olderThan(value string) models.MailRuleCondition {
	return condition(models.MailRuleFieldAge, models.MailRuleOpOlderThan, value)
}

func inRole(role string) models.MailRuleCondition {
	return models.MailRuleCondition{Field: models.MailRuleFieldFolder, Operator: models.MailRuleOpIs, Folder: &models.MailRuleFolderTarget{Role: role}}
}

func inGroup(group int, conditions ...models.MailRuleCondition) []models.MailRuleCondition {
	for i := range conditions {
		conditions[i].Group = group
	}
	return conditions
}

func TestParseAge(t *testing.T) {
	for value, want := range map[string]Age{"days:30": {30, AgeDays}, " months:6 ": {6, AgeMonths}, "years:100": {100, AgeYears}, "days: 7": {7, AgeDays}} {
		if age, err := ParseAge(value); err != nil || age != want {
			t.Errorf("ParseAge(%q) = %v, %v", value, age, err)
		}
	}
	for _, value := range []string{"", "years", "years:", "years:0", "years:-1", "years:101", "months:1201", "days:36501", "weeks:2", "days:1.5", "30"} {
		if _, err := ParseAge(value); !errors.Is(err, ErrAge) {
			t.Errorf("ParseAge(%q) = %v, want ErrAge", value, err)
		}
	}
}

func TestAgeCountsBackInCalendarMonths(t *testing.T) {
	day := func(text string) time.Time {
		at, err := time.Parse("2006-01-02 15:04", text)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	for _, tc := range []struct{ now, age, want string }{
		{"2027-03-31 09:30", "days:30", "2027-03-01 09:30"},
		{"2027-03-31 09:30", "months:1", "2027-02-28 09:30"},
		{"2028-03-31 09:30", "months:1", "2028-02-29 09:30"},
		{"2028-02-29 09:30", "years:1", "2027-02-28 09:30"},
		{"2027-06-15 09:30", "years:2", "2025-06-15 09:30"},
	} {
		age, err := ParseAge(tc.age)
		if err != nil {
			t.Fatal(err)
		}
		if got := age.Before(day(tc.now)); !got.Equal(day(tc.want)) {
			t.Errorf("%s before %s = %s, want %s", tc.age, tc.now, got, tc.want)
		}
	}
}

func TestValidateAge(t *testing.T) {
	rule := models.MailRule{Name: "Old mail", MatchAll: true, Conditions: []models.MailRuleCondition{olderThan(" years:01 ")}, Actions: []models.MailRuleAction{{Kind: "archive"}}}
	if err := Validate(&rule); err != nil || rule.Conditions[0].Value != "years:1" || !rule.HasAge() {
		t.Fatalf("rule = %+v, %v", rule, err)
	}
	rule.Conditions = []models.MailRuleCondition{olderThan("years:0")}
	if err := Validate(&rule); !errors.Is(err, ErrAge) {
		t.Fatalf("an age of nothing: %v", err)
	}
	rule.Conditions = []models.MailRuleCondition{condition(models.MailRuleFieldAge, models.MailRuleOpIs, "years:1")}
	if err := Validate(&rule); err == nil {
		t.Fatal("an age compared with is was taken")
	}
}

// Mail that just arrived has no age yet, so a group on age waits for the
// daily check, and one without is left to arrivals.
func TestMatchAge(t *testing.T) {
	now := time.Date(2027, 6, 15, 9, 0, 0, 0, time.UTC)
	rule := compileRule(t, models.MailRule{MatchAll: true, Conditions: append(
		inGroup(0, inRole("inbox"), olderThan("years:1")),
		inGroup(1, condition("subject", "contains", "rye"))...)})
	arrived := newsletter
	arrived.Subject = "Weekly loaves"
	if rule.Match(arrived) || rule.MatchAged(arrived) {
		t.Fatal("an age condition held for mail that just arrived")
	}
	old := arrived
	old.Now, old.Newest = now, now.AddDate(-1, 0, -1)
	if !rule.Match(old) || !rule.MatchAged(old) {
		t.Fatal("mail older than a year did not match")
	}
	young := old
	young.Newest = now.AddDate(-1, 0, 1)
	if rule.Match(young) || rule.MatchAged(young) {
		t.Fatal("mail from within the year matched")
	}
	undated := old
	undated.Newest = time.Time{}
	if rule.Match(undated) || rule.MatchAged(undated) {
		t.Fatal("mail without a date matched")
	}
	rye := young
	rye.Subject = "Rye is back"
	if !rule.Match(rye) || rule.MatchAged(rye) {
		t.Fatal("the daily check counted a group without an age condition")
	}
}

func TestDailyCheckFolders(t *testing.T) {
	now := time.Date(2027, 6, 15, 9, 0, 0, 0, time.UTC)
	year, month := now.AddDate(-1, 0, 0), now.AddDate(0, -1, 0)
	folder := func(role string) Folder { return Folder{ID: "f_" + role, Role: role} }
	anywhere := compileRule(t, models.MailRule{MatchAll: true, Conditions: []models.MailRuleCondition{olderThan("years:1")}})
	inTrash := compileRule(t, models.MailRule{MatchAll: true, Conditions: []models.MailRuleCondition{olderThan("months:1"), inRole("trash")}})
	notArchive := compileRule(t, models.MailRule{MatchAll: true, Conditions: []models.MailRuleCondition{olderThan("years:1"),
		{Field: "folder", Operator: "is_not", Folder: &models.MailRuleFolderTarget{Role: "archive"}}}})
	twice := compileRule(t, models.MailRule{MatchAll: true, Conditions: append(
		inGroup(0, olderThan("years:1")), inGroup(1, olderThan("months:1"), inRole("inbox"))...)})
	arrivals := compileRule(t, models.MailRule{MatchAll: true, Conditions: []models.MailRuleCondition{inRole("inbox")}})
	for _, tc := range []struct {
		name   string
		rule   *Rule
		role   string
		before time.Time
	}{
		{"every folder", anywhere, "inbox", year},
		{"every folder", anywhere, "custom", year},
		{"every folder", anywhere, "sent", year},
		{"every folder", anywhere, "spam", time.Time{}},
		{"every folder", anywhere, "trash", time.Time{}},
		{"every folder", anywhere, "drafts", time.Time{}},
		{"Trash named", inTrash, "trash", month},
		{"Trash named", inTrash, "inbox", time.Time{}},
		{"Archive left out", notArchive, "archive", time.Time{}},
		{"Archive left out", notArchive, "inbox", year},
		{"the younger group", twice, "inbox", month},
		{"the younger group", twice, "sent", year},
		{"no age", arrivals, "inbox", time.Time{}},
	} {
		before, ok := tc.rule.AgedIn(folder(tc.role), now)
		if ok != !tc.before.IsZero() || !before.Equal(tc.before) {
			t.Errorf("%s in %s: %v, %v; want %v", tc.name, tc.role, before, ok, tc.before)
		}
		message := Message{Now: now, Newest: now.AddDate(-3, 0, 0), Folders: []Folder{folder(tc.role)}}
		if got := tc.rule.MatchAged(message); got != ok {
			t.Errorf("%s in %s matches: %v, while it looks there: %v", tc.name, tc.role, got, ok)
		}
	}
	if !inTrash.AgedNames(folder("trash")) || anywhere.AgedNames(folder("inbox")) || arrivals.AgedNames(folder("inbox")) {
		t.Error("the folders the rules' age groups name are wrong")
	}
}

// A rule on age from a file comes in turned off, whatever else it is missing,
// and says that is for the person importing it to change.
func TestImportLeavesRulesOnAgeOff(t *testing.T) {
	rules := homeRules()[:2]
	age := models.MailRuleCondition{Group: 1, Field: models.MailRuleFieldAge, Operator: models.MailRuleOpOlderThan, Value: "months:18"}
	rules[1].Conditions = append(rules[1].Conditions, age)
	off := rules[1]
	off.ID, off.Name, off.Enabled = "r9", "Off already", false
	unfound := rules[1]
	unfound.ID, unfound.Name = "r10", "To Trips"
	unfound.AccountsChosen, unfound.AccountIDs = true, []string{"acc-robin"}
	unfound.Actions = []models.MailRuleAction{{Kind: "move", Folder: &models.MailRuleFolderTarget{FolderID: "f-gone", AccountID: "acc-robin", Path: "Gone"}}}
	home := slices.Clone(homeAccounts)
	home[0].Folders = append(slices.Clone(home[0].Folders), models.MailRuleFolderChoice{ID: "f-gone", Name: "Gone", Path: "Gone", Role: "custom"})
	plans := PlanImport(exportAndRead(t, append(rules, off, unfound), home), workAccounts, nil)
	for i, want := range []ImportRule{{StaysOff: false}, {StaysOff: true}, {StaysOff: false}, {StaysOff: false}} {
		plan := plans[i]
		if plan.Err != nil || plan.StaysOff != want.StaysOff || plan.TurnsOn || plan.Rule.Enabled != (i == 0) {
			t.Errorf("%s: on %v, stays off %v, turns on %v, %v", plan.Rule.Name, plan.Rule.Enabled, plan.StaysOff, plan.TurnsOn, plan.Err)
		}
	}
	if got := plans[1].Rule.Conditions[1]; got != age {
		t.Errorf("condition = %+v", got)
	}
	if missing := plans[3]; !missing.Missing() || missing.Rule.Actions[0].Folder.TurnOnWhenFound {
		t.Errorf("rule with a missing folder = %+v", missing)
	}
}

func TestChangesSameMail(t *testing.T) {
	rule := homeRules()[0]
	same := rule
	same.Name, same.Enabled, same.StopProcessing, same.Tags = "Another name", false, !rule.StopProcessing, []string{"other"}
	if !ChangesSameMail(rule, same) {
		t.Error("a name, a category or stopping later rules counts")
	}
	for what, change := range map[string]func(*models.MailRule){
		"conditions": func(r *models.MailRule) { r.Conditions = r.Conditions[:1] },
		"actions":    func(r *models.MailRule) { r.Actions = r.Actions[:1] },
		"accounts":   func(r *models.MailRule) { r.AccountsChosen, r.AccountIDs = false, nil },
	} {
		other := rule
		change(&other)
		if ChangesSameMail(rule, other) {
			t.Errorf("other %s don't count", what)
		}
	}
}
