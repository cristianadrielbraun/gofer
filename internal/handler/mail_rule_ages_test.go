package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailrules"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// agedMail puts a message of the owner's from a number of days ago in their
// Inbox.
func agedMail(t *testing.T, db *storage.DB, uid uint32, subject string, days int) int64 {
	t.Helper()
	id := fmt.Sprintf("<aged-%d@corner-shop.example>", uid)
	if err := db.UpsertSyncMessages(t.Context(), []storage.SyncMessage{{AccountID: "victim-account", FolderID: "owner-inbox", RemoteUID: uid, MessageID: id,
		Subject: subject, FromEmail: "news@corner-shop.example", DateSent: time.Now().AddDate(0, 0, -days)}}); err != nil {
		t.Fatal(err)
	}
	var message int64
	if err := db.Read().QueryRow(`SELECT id FROM messages WHERE internet_message_id = ?`, id).Scan(&message); err != nil {
		t.Fatal(err)
	}
	return message
}

func inFolder(t *testing.T, db *storage.DB, message int64) string {
	t.Helper()
	var folder string
	if err := db.Read().QueryRow(`SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, message).Scan(&folder); err != nil {
		t.Fatal(err)
	}
	return folder
}

// ageRuleForm is the form of a rule that archives mail older than a year.
func ageRuleForm(fields map[string]string) url.Values {
	form := mailRuleForm(map[string]string{"name": "Old mail", "cond_field": "age", "cond_op": "older_than", "cond_value": "1", "cond_unit": "years"})
	for key, value := range fields {
		form.Set(key, value)
	}
	return form
}

func ownerRule(t *testing.T, db *storage.DB, name string) models.MailRule {
	t.Helper()
	rules, err := db.ListMailRules(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range rules {
		if rule.Name == name {
			return rule
		}
	}
	t.Fatalf("no rule named %s", name)
	return models.MailRule{}
}

// turnsOn reads the rule an answer has the page open the turn-on dialog for,
// and whether it closes the rule's own dialog first.
func turnsOn(t *testing.T, header http.Header) (id string, done bool) {
	t.Helper()
	var events map[string]json.RawMessage
	if err := json.Unmarshal([]byte(header.Get("HX-Trigger")), &events); err != nil {
		return "", header.Get("HX-Trigger") == "mail-rule-dialog-done"
	}
	var rule struct{ ID string }
	if event, ok := events[mailRuleTurnOn]; ok {
		if err := json.Unmarshal(event, &rule); err != nil {
			t.Fatal(err)
		}
	}
	_, done = events["mail-rule-dialog-done"]
	return rule.ID, done
}

// openTurnOn opens the dialog that turns a rule on, and waits for its count.
func openTurnOn(t *testing.T, h *Handler, ruleID string) (models.MailRuleRunData, map[string]string) {
	t.Helper()
	rec := identityRequest(t, h, h.handleMailRuleRunDialog, http.MethodGet, "/api/settings/rules/"+ruleID+"/run?turn_on=1", map[string]string{"id": ruleID}, nil, true)
	job := mailRuleRunJobID.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || job == nil || strings.Contains(rec.Body.String(), "data-mail-rule-run-scope") {
		t.Fatalf("turn-on dialog = %d %q", rec.Code, rec.Body.String())
	}
	return waitMailRuleRun(t, h, "owner", job[1], models.MailRuleRunCounted), map[string]string{"job": job[1]}
}

// A rule on the age of mail is saved turned off, and turns on once its owner
// saw how much of the mail that is here it changes, which it then does.
func TestTurnOnRuleOnAge(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	ctx := t.Context()
	old := []int64{agedMail(t, db, 11, "Summer hours", 400), agedMail(t, db, 12, "Winter hours", 800)}
	young := agedMail(t, db, 13, "Lunch on Friday?", 30)

	rec := identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, ageRuleForm(nil), true)
	rule := ownerRule(t, db, "Old mail")
	if id, done := turnsOn(t, rec.Header()); rec.Code != http.StatusOK || id != rule.ID || !done || rule.Enabled {
		t.Fatalf("save = %d, turns on %q (closing the form: %v), saved %+v", rec.Code, id, done, rule)
	}
	if got := rule.Conditions[0]; got.Value != "years:1" || got.Operator != models.MailRuleOpOlderThan {
		t.Fatalf("condition = %+v", got)
	}

	counted, route := openTurnOn(t, h, rule.ID)
	if counted.Matches != 2 || counted.Total != 2 {
		t.Fatalf("counted = %+v", counted)
	}
	rec = identityRequest(t, h, h.handleMailRuleRunJob, http.MethodGet, "/api/settings/rule-runs/"+route["job"], route, nil, true)
	if body := rec.Body.String(); !strings.Contains(body, `data-mail-rule-run-total="2"`) || !strings.Contains(body, "messages will change when you turn it on.") || !strings.Contains(body, "data-mail-rule-turn-on>") {
		t.Fatalf("counted = %q", body)
	}
	if ownerRule(t, db, "Old mail").Enabled || inFolder(t, db, old[0]) != "owner-inbox" {
		t.Fatal("counting changed something")
	}
	if rec := identityRequest(t, h, h.handleStartMailRuleRun, http.MethodPost, "/api/settings/rule-runs/"+route["job"]+"/start", route, url.Values{}, false); rec.Code != http.StatusNotFound {
		t.Fatalf("someone else = %d", rec.Code)
	}
	rec = identityRequest(t, h, h.handleStartMailRuleRun, http.MethodPost, "/api/settings/rule-runs/"+route["job"]+"/start", route, url.Values{}, true)
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Trigger") != mailRulesRefresh || !ownerRule(t, db, "Old mail").Enabled {
		t.Fatalf("turn on = %d %v", rec.Code, rec.Header())
	}
	if done := waitMailRuleRun(t, h, "owner", route["job"], models.MailRuleRunDone); done.Changed != 2 || done.Failed != 0 {
		t.Fatalf("done = %+v", done)
	}
	if inFolder(t, db, old[0]) != "owner-archive" || inFolder(t, db, old[1]) != "owner-archive" || inFolder(t, db, young) != "owner-inbox" {
		t.Fatal("the wrong mail moved")
	}
	rec = identityRequest(t, h, h.handleMailRuleRunJob, http.MethodGet, "/api/settings/rule-runs/"+route["job"], route, nil, true)
	if body := rec.Body.String(); !strings.Contains(body, "The rule is on. It changed 2 messages.") {
		t.Fatalf("done = %q", body)
	}
	waitForText(t, func() string {
		return identityRequest(t, h, h.handleMailRuleActivity, http.MethodGet, "/api/settings/rules/activity", nil, nil, true).Body.String()
	}, "Changed 2 messages when it was turned on")

	// A new name leaves it on; another age has to be seen first again, and so
	// does turning it on once it's off.
	edit := func(fields map[string]string) (string, bool) {
		t.Helper()
		fields["id"] = rule.ID
		rec := identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, ageRuleForm(fields), true)
		if rec.Code != http.StatusOK {
			t.Fatalf("edit = %d %q", rec.Code, rec.Body.String())
		}
		id, _ := turnsOn(t, rec.Header())
		saved, err := db.GetMailRule(ctx, "owner", rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		return id, saved.Enabled
	}
	if id, on := edit(map[string]string{"name": "Older mail", "stop_processing": "true"}); id != "" || !on {
		t.Fatalf("a new name: turns on %q, on %v", id, on)
	}
	if id, on := edit(map[string]string{"enabled": ""}); id != "" || on {
		t.Fatalf("turned off: turns on %q, on %v", id, on)
	}
	if id, on := edit(map[string]string{}); id != rule.ID || on {
		t.Fatalf("turned on again: turns on %q, on %v", id, on)
	}
	if err := db.SetMailRuleEnabledGuarded(ctx, "owner", rule.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	if id, on := edit(map[string]string{"cond_value": "20", "cond_unit": "days"}); id != rule.ID || on {
		t.Fatalf("another age: turns on %q, on %v", id, on)
	}
}

func waitForText(t *testing.T, read func() string, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		body := read()
		if strings.Contains(body, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %q in %q", want, body)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The list's switch leaves a rule on age off until its dialog confirms it. One
// that has nothing to change yet turns on right there.
func TestMailRuleOnAgeSwitch(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	saveOwnerRule(t, db, models.MailRule{Name: "Old mail", Conditions: []models.MailRuleCondition{{Field: "age", Operator: "older_than", Value: "years:30"}},
		Actions: []models.MailRuleAction{{Kind: "archive"}}})
	saveOwnerRule(t, db, models.MailRule{Name: "Offers", Conditions: []models.MailRuleCondition{{Field: "subject", Operator: "contains", Value: "offer"}},
		Actions: []models.MailRuleAction{{Kind: "archive"}}})
	rule, offers := ownerRule(t, db, "Old mail"), ownerRule(t, db, "Offers")
	flip := func(id, on string) (string, int) {
		t.Helper()
		rec := identityRequest(t, h, h.handleMailRuleEnabled, http.MethodPost, "/api/settings/rules/"+id+"/enabled", map[string]string{"id": id}, url.Values{"enabled": {on}}, true)
		opened, _ := turnsOn(t, rec.Header())
		if opened != "" && (rec.Header().Get("HX-Retarget") != "#mail-rules-panel" || !strings.Contains(rec.Body.String(), "data-mail-rules-panel")) {
			t.Fatalf("the list isn't drawn again: %v", rec.Header())
		}
		return opened, rec.Code
	}
	if opened, code := flip(offers.ID, "true"); opened != "" || code != http.StatusNoContent || !ownerRule(t, db, "Offers").Enabled {
		t.Fatalf("another rule: opens %q, %d", opened, code)
	}
	if opened, code := flip(rule.ID, "true"); opened != rule.ID || code != http.StatusOK || ownerRule(t, db, "Old mail").Enabled {
		t.Fatalf("switch: opens %q, %d", opened, code)
	}
	// Turned on together with others, it stays off, and the list says why.
	rec := identityRequest(t, h, h.handleMailRulesEnabled, http.MethodPost, "/api/settings/rules/selected/enabled", nil, url.Values{"rule_ids": {rule.ID + "," + offers.ID}, "enabled": {"1"}}, true)
	if body := rec.Body.String(); !strings.Contains(body, "1 rule turned on. 1 stays off because it acts on mail already here.") || ownerRule(t, db, "Old mail").Enabled {
		t.Fatalf("turned on together = %q", body)
	}

	counted, route := openTurnOn(t, h, rule.ID)
	if counted.Matches != 0 {
		t.Fatalf("counted = %+v", counted)
	}
	rec = identityRequest(t, h, h.handleStartMailRuleRun, http.MethodPost, "/api/settings/rule-runs/"+route["job"]+"/start", route, url.Values{}, true)
	if _, done := turnsOn(t, rec.Header()); rec.Code != http.StatusNoContent || !done || !strings.Contains(rec.Header().Get("HX-Trigger"), mailRulesRefresh) || !ownerRule(t, db, "Old mail").Enabled {
		t.Fatalf("turn on = %d %v", rec.Code, rec.Header())
	}
	if opened, code := flip(rule.ID, ""); opened != "" || code != http.StatusNoContent || ownerRule(t, db, "Old mail").Enabled {
		t.Fatalf("switched off: opens %q, %d", opened, code)
	}
}

// What was counted is what turning the rule on changes: a rule edited since
// then is counted again, and one turned off again stops.
func TestTurnOnRuleOnAgeAsCounted(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	ctx := t.Context()
	agedMail(t, db, 11, "Summer hours", 400)
	agedMail(t, db, 12, "Winter hours", 800)
	saveOwnerRule(t, db, models.MailRule{Name: "Old mail", Conditions: []models.MailRuleCondition{{Field: "age", Operator: "older_than", Value: "years:2"}},
		Actions: []models.MailRuleAction{{Kind: "archive"}}})
	rule := ownerRule(t, db, "Old mail")
	start := func(route map[string]string) string {
		t.Helper()
		rec := identityRequest(t, h, h.handleStartMailRuleRun, http.MethodPost, "/api/settings/rule-runs/"+route["job"]+"/start", route, url.Values{}, true)
		job := mailRuleRunJobID.FindStringSubmatch(rec.Body.String())
		if rec.Code != http.StatusOK || job == nil {
			t.Fatalf("start = %d %q", rec.Code, rec.Body.String())
		}
		return job[1]
	}

	counted, route := openTurnOn(t, h, rule.ID)
	if counted.Matches != 1 {
		t.Fatalf("counted = %+v", counted)
	}
	rule.Conditions[0].Value = "years:1"
	if _, err := db.SaveMailRuleGuarded(ctx, "owner", rule, nil); err != nil {
		t.Fatal(err)
	}
	again := start(route)
	if again == route["job"] || ownerRule(t, db, "Old mail").Enabled {
		t.Fatal("turned on a rule that isn't the one counted")
	}
	if counted = waitMailRuleRun(t, h, "owner", again, models.MailRuleRunCounted); counted.Matches != 2 {
		t.Fatalf("counted again = %+v", counted)
	}

	// With every worker busy, the run waits; meanwhile the rule is turned off.
	for range mailRuleRunWorkers {
		h.mailRuleRuns.slots <- struct{}{}
	}
	start(map[string]string{"job": again})
	if !h.mailRuleRuns.turningOn("owner") || h.mailRuleRuns.turningOn("victim") {
		t.Fatal("the run isn't known to be turning a rule on")
	}
	if err := db.SetMailRuleEnabledGuarded(ctx, "owner", rule.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	for range mailRuleRunWorkers {
		<-h.mailRuleRuns.slots
	}
	if run := waitMailRuleRun(t, h, "owner", again, models.MailRuleRunStopped); run.Changed != 0 {
		t.Fatalf("run of a rule turned off = %+v", run)
	}
	rec := identityRequest(t, h, h.handleMailRuleRunJob, http.MethodGet, "/api/settings/rule-runs/"+again, map[string]string{"job": again}, nil, true)
	if !strings.Contains(rec.Body.String(), "While the rule is on, Gofer changes the rest at its daily check.") {
		t.Fatalf("stopped = %q", rec.Body.String())
	}
}

// The form's age is a number and a unit, which start at a year, and an age
// that can't be is shown as it was typed.
func TestMailRuleAgeForm(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	draw := func(form url.Values) string {
		t.Helper()
		rec := identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, form, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("form = %d", rec.Code)
		}
		return rec.Body.String()
	}
	const note = "data-mail-rule-age-note"
	body := draw(mailRuleForm(map[string]string{"cond_field": "age", "cond_unit": ""}))
	if !strings.Contains(body, `name="cond_value" value="12"`) || !strings.Contains(body, `name="cond_unit" value="months"`) || !strings.Contains(body, `name="cond_op" value="older_than"`) || !strings.Contains(body, note) {
		t.Fatalf("a condition turned into one on age = %q", body)
	}
	if body = draw(ageRuleForm(map[string]string{"cond_field": "subject"})); strings.Contains(body, note) || !strings.Contains(body, `name="cond_unit" value=""`) || strings.Contains(body, `name="cond_value" value="1"`) {
		t.Fatalf("a condition on age turned into another = %q", body)
	}

	// Rows line up whatever they test.
	form := ageRuleForm(nil)
	form["cond_field"], form["cond_op"], form["cond_group"] = []string{"subject", "age", "folder"}, []string{"contains", "older_than", "is"}, []string{"0", "0", "0"}
	form["cond_value"], form["cond_unit"], form["cond_folder"] = []string{"hours", " 6 ", ""}, []string{"", "months", ""}, []string{"", "", "role:inbox"}
	if rec := identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, form, true); rec.Code != http.StatusOK {
		t.Fatalf("save = %d", rec.Code)
	}
	if got := ownerRule(t, db, "Old mail").Conditions; len(got) != 3 || got[0].Value != "hours" || got[1].Value != "months:6" || got[2].Folder.Role != "inbox" {
		t.Fatalf("conditions = %+v", got)
	}

	for _, count := range []string{"0", "101", "-3", "", "1.5"} {
		rec := identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, ageRuleForm(map[string]string{"name": "Refused", "cond_value": count}), true)
		if body := rec.Body.String(); !strings.Contains(body, "Choose how old mail has to be, up to 100 years.") || (count != "" && !strings.Contains(body, `name="cond_value" value="`+count+`"`)) || rec.Header().Get("HX-Trigger") != "" {
			t.Errorf("age %q = %q", count, body)
		}
	}
	if names := ownerRuleNames(t, db); len(names) != 1 {
		t.Fatalf("saved %v", names)
	}
}

// Rules on age from a file come in turned off, which the preview and the
// notice say.
func TestImportRulesOnAge(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	saveOwnerRule(t, db, models.MailRule{Name: "Old mail", Enabled: true, Conditions: []models.MailRuleCondition{{Field: "age", Operator: "older_than", Value: "years:1"}},
		Actions: []models.MailRuleAction{{Kind: "archive"}}})
	file := identityRequest(t, h, h.handleExportMailRules, http.MethodGet, "/api/settings/rules/export", nil, nil, true).Body.Bytes()
	if err := db.DeleteMailRuleGuarded(t.Context(), "owner", ownerRule(t, db, "Old mail").ID, nil); err != nil {
		t.Fatal(err)
	}
	if rec := uploadMailRulesFile(t, h, file); !strings.Contains(rec.Body.String(), "data-mail-rules-import-stays-off") {
		t.Fatalf("preview = %d %q", rec.Code, rec.Body.String())
	}
	rec := identityRequest(t, h, h.handleImportMailRules, http.MethodPost, "/api/settings/rules/import", nil, url.Values{"file": {string(file)}}, true)
	if body := rec.Body.String(); !strings.Contains(body, "1 rule imported. 1 stays off until you turn it on") || ownerRule(t, db, "Old mail").Enabled {
		t.Fatalf("import = %d %q", rec.Code, body)
	}
}

// After an account syncs, its mail is checked against the rules on age once a
// day. Mail a transfer still has to move is left alone, and so is everything
// while turning a rule on goes through it.
func TestDailyMailRuleCheck(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	ctx := t.Context()
	old, moving := agedMail(t, db, 11, "Summer hours", 400), agedMail(t, db, 12, "Winter hours", 800)
	saveOwnerRule(t, db, models.MailRule{Name: "Old mail", Enabled: true, Conditions: []models.MailRuleCondition{{Field: "age", Operator: "older_than", Value: "years:1"}},
		Actions: []models.MailRuleAction{{Kind: "archive"}}})
	h.mailTransfers = newMailJobManager(ctx, "mail transfer", t.TempDir(), func() *mailTransferJob { return &mailTransferJob{} }, nil, nil)
	job := &mailTransferJob{mailJobInfo: mailJobInfo{ID: newMailJobID(), Owner: "owner", State: mailJobPaused, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		Move: true, Folders: []*mailTransferFolder{{FolderID: "owner-inbox", MessageIDs: []int64{moving}, LastMessageID: moving}}}
	if err := h.mailTransfers.save(job); err != nil {
		t.Fatal(err)
	}
	check := func(now time.Time) {
		t.Helper()
		if err := h.checkMailRuleAges(ctx, "owner", "victim-account", now); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	check(now)
	if inFolder(t, db, old) != "owner-inbox" {
		t.Fatal("checked an account's mail the first time it synced")
	}
	turning := &mailRuleRunJob{owner: "owner", data: models.MailRuleRunData{JobID: "turning", TurnOn: true, State: models.MailRuleRunRunning}}
	h.mailRuleRuns.add(turning)
	check(now.Add(25 * time.Hour))
	if inFolder(t, db, old) != "owner-inbox" {
		t.Fatal("checked mail that turning a rule on goes through")
	}
	h.updateMailRuleRun(turning, func(job *mailRuleRunJob) { job.data.State = models.MailRuleRunDone })

	check(now.Add(25 * time.Hour))
	if inFolder(t, db, old) != "owner-archive" || inFolder(t, db, moving) != "owner-inbox" {
		t.Fatalf("after a day: old mail in %s, mail a transfer moves in %s", inFolder(t, db, old), inFolder(t, db, moving))
	}
	job.State = mailJobDone
	if err := h.mailTransfers.save(job); err != nil {
		t.Fatal(err)
	}
	check(now.Add(26 * time.Hour))
	if inFolder(t, db, moving) != "owner-inbox" {
		t.Fatal("checked twice in a day")
	}

	// The worker does the same for an account that synced, asked twice or not.
	if _, err := db.Write().Exec(`UPDATE mail_rule_age_checks SET checked_at = '2026-01-04 08:00:00'`); err != nil {
		t.Fatal(err)
	}
	h.mailRuleAges.add("owner", "victim-account")
	h.mailRuleAges.add("owner", "victim-account")
	if len(h.mailRuleAges.waiting) != 1 {
		t.Fatalf("waiting = %v", h.mailRuleAges.waiting)
	}
	h.StartMailRuleAgeChecks(ctx)
	for deadline := time.Now().Add(10 * time.Second); inFolder(t, db, moving) != "owner-archive"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the worker didn't check the account")
		}
	}
	rec := identityRequest(t, h, h.handleMailRuleActivity, http.MethodGet, "/api/settings/rules/activity", nil, nil, true)
	if body := rec.Body.String(); !strings.Contains(body, "Summer hours") || !strings.Contains(body, "Daily check") {
		t.Fatalf("activity = %q", body)
	}
}

func TestMailRuleAgeTexts(t *testing.T) {
	summary := mailrules.EncodeNotes(mailrules.CountNote("more_checked", 7))
	if text := mailrules.DetailText(t.Context(), summary); text != "also changed 7 messages not listed here" {
		t.Fatalf("summary = %q", text)
	}
}

// In the open and personal modes, a sync asks for the account's check.
func TestSyncAsksForMailRuleCheck(t *testing.T) {
	f := newSharedKeepMail(t)
	if account, waiting := f.h.mailRuleAges.next(); waiting {
		t.Fatalf("%+v waits before any sync", account)
	}
	f.sync(t)
	account, waiting := f.h.mailRuleAges.next()
	if want := (mailRuleAgeAccount{"owner", f.account}); !waiting || account != want {
		t.Fatalf("waiting after a sync: %+v %t, want %+v", account, waiting, want)
	}
}
