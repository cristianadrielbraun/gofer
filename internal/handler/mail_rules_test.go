package handler

import (
	"context"
	"github.com/cristianadrielbraun/gofer/internal/mailrules"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func newMailRulesTestHandler(t *testing.T) (*Handler, *storage.DB) {
	t.Helper()
	h, db := newAccountOwnershipTestHandler(t)
	h.syncer = mailpkg.NewSyncOrchestrator(db, nil, nil, nil)
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
		{ID: "owner-inbox", AccountID: "victim-account", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "owner-archive", AccountID: "victim-account", RemoteID: "Archive", Name: "Archive", Role: "archive", Selectable: true},
		{ID: "owner-receipts", AccountID: "victim-account", RemoteID: "Receipts", Name: "Receipts", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	messages := []storage.SyncMessage{
		{RemoteUID: 1, MessageID: "<offer@corner-shop.example>", Subject: "This week's offer", FromEmail: "deals@corner-shop.example"},
		{RemoteUID: 2, MessageID: "<order@corner-shop.example>", Subject: "Your order shipped", FromEmail: "orders@corner-shop.example"},
	}
	for i := range messages {
		messages[i].AccountID, messages[i].FolderID = "victim-account", "owner-inbox"
		messages[i].DateSent = time.Date(2026, 10, 1+i, 9, 0, 0, 0, time.UTC)
	}
	if err := db.UpsertSyncMessages(t.Context(), messages); err != nil {
		t.Fatal(err)
	}
	return h, db
}

func mailRuleForm(fields map[string]string) url.Values {
	form := url.Values{
		"name": {"Offers"}, "account_ids": {"victim-account"}, "match": {"all"}, "enabled": {"true"},
		"cond_field": {"subject"}, "cond_op": {"contains"}, "cond_value": {"offer"}, "cond_folder": {""},
		"act_kind": {"archive"}, "act_folder": {""}, "act_label": {""},
	}
	for key, value := range fields {
		form.Set(key, value)
	}
	return form
}

var mailRulePreviewIDs = regexp.MustCompile(`name="message_id" value="(\d+)"`)

func TestMailRuleSettingsRoutes(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	ctx := t.Context()

	rec := identityRequest(t, h, h.handleMailRulesPanel, http.MethodGet, "/api/settings/rules/panel", nil, nil, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No rules yet") {
		t.Fatalf("empty panel = %d %q", rec.Code, rec.Body.String())
	}
	rec = identityRequest(t, h, h.handleMailRuleDialog, http.MethodGet, "/api/settings/rules/dialog?add=1", nil, nil, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="mail-rule-dialog"`) || !strings.Contains(rec.Body.String(), "data-mail-rule-form") || !strings.Contains(rec.Body.String(), "New rule") {
		t.Fatalf("new rule dialog = %d %q", rec.Code, rec.Body.String())
	}

	// The form is shown again with a row added, or with a folder choice once
	// a condition tests the folder, and nothing is saved.
	// AND adds to the condition's group; OR starts a group of its own.
	rec = identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, mailRuleForm(map[string]string{"op": "add_condition", "group": "0"}), true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || strings.Count(body, "data-mail-rule-condition>") != 2 || strings.Count(body, "data-mail-rule-condition-group=") != 1 || !strings.Contains(body, `value="offer"`) {
		t.Fatalf("add AND condition = %d %q", rec.Code, body)
	}
	rec = identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, mailRuleForm(map[string]string{"op": "add_condition", "group": "-1"}), true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || strings.Count(body, "data-mail-rule-condition>") != 2 || strings.Count(body, "data-mail-rule-condition-group=") != 2 ||
		!strings.Contains(body, `name="cond_group" value="1"`) {
		t.Fatalf("add OR condition = %d %q", rec.Code, body)
	}
	rec = identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, mailRuleForm(map[string]string{"cond_field": "folder", "act_kind": "move"}), true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `name="cond_folder"`) || !strings.Contains(body, `data-folder-field-choice="id:owner-receipts"`) || !strings.Contains(body, `name="act_folder"`) {
		t.Fatalf("folder condition = %d %q", rec.Code, body)
	}
	// As in the account's Folders dialog: a new folder at the top, or inside
	// any folder.
	for _, want := range []string{`data-folder-picker-create-account="victim-account"`, `data-folder-picker-create-parent="owner-receipts"`, `data-folder-picker-create-parent="owner-inbox"`, "New folder in Receipts", "data-folder-field-create"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("move folder picker lacks %s: %q", want, rec.Body.String())
		}
	}
	// A rule for one account lists that account's folders, not the folders
	// every account has as well; a rule for all of them offers those first.
	if strings.Contains(rec.Body.String(), `data-folder-field-choice="role:`) {
		t.Fatalf("folder pickers of a rule for one account repeat its folders: %q", rec.Body.String())
	}
	rec = identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, mailRuleForm(map[string]string{"account_ids": "all", "cond_field": "folder", "act_kind": "move"}), true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `data-folder-field-choice="role:inbox"`) {
		t.Fatalf("folder pickers of a rule for every account = %d %q", rec.Code, body)
	}
	// Moving to a folder asks what happens to mail from another account,
	// unless the rule is for that folder's account alone.
	fromElsewhere := `aria-label="What happens to mail from another account"`
	rec = identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, mailRuleForm(map[string]string{"act_kind": "move", "act_folder": "id:owner-receipts"}), true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || strings.Contains(body, fromElsewhere) || !strings.Contains(body, `name="act_for_good" value=""`) {
		t.Fatalf("a move within the rule's only account asks about other accounts: %d %q", rec.Code, body)
	}
	rec = identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, mailRuleForm(map[string]string{"account_ids": "all", "act_kind": "move", "act_folder": "id:owner-receipts"}), true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, fromElsewhere) {
		t.Fatalf("a move for every account doesn't ask about other accounts: %d %q", rec.Code, body)
	}
	// Mail goes to one place: once an action moves it, an added action
	// offers no move, and nothing already there.
	form := mailRuleForm(map[string]string{"op": "add_action"})
	rec = identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, form, true)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Count(body, "data-mail-rule-action>") != 2 || strings.Count(body, `data-templ-value="trash"`) != 1 ||
		strings.Count(body, `data-templ-value="archive"`) != 1 || strings.Count(body, `data-templ-value="mark_read"`) != 1 {
		t.Fatalf("second action = %d %q", rec.Code, body)
	}
	form.Del("op")
	form["act_kind"] = []string{"archive", "mark_read"}
	form["act_folder"], form["act_label"] = []string{"", ""}, []string{"", ""}
	if rec = identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, form, true); !strings.Contains(rec.Body.String(), `data-templ-value="mark_read" data-selected aria-selected="true"`) {
		t.Fatalf("added action isn't Mark as read: %q", rec.Body.String())
	}
	// A rule for every account moves mail to any account's folders, and can
	// make a folder in one of them.
	rec = identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, mailRuleForm(map[string]string{"account_ids": "all", "act_kind": "move"}), true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-folder-picker-create-account="victim-account"`) || !strings.Contains(rec.Body.String(), "In the message&#39;s account") {
		t.Fatalf("move for every account = %d %q", rec.Code, rec.Body.String())
	}
	if rules, _ := db.ListMailRules(ctx, "owner"); len(rules) != 0 {
		t.Fatalf("redrawing the form saved %+v", rules)
	}

	rec = identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, mailRuleForm(map[string]string{"name": ""}), true)
	// A refused rule stays in the dialog; a saved one closes it and shows the
	// list.
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Give the rule a name.") || !strings.Contains(rec.Body.String(), `value="offer"`) || rec.Header().Get("HX-Retarget") != "" {
		t.Fatalf("nameless rule = %d %q", rec.Code, rec.Body.String())
	}
	rec = identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, mailRuleForm(nil), true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "owner@example.com · 1 condition · Archive") ||
		rec.Header().Get("HX-Retarget") != "#mail-rules-panel" || rec.Header().Get("HX-Trigger") != "mail-rule-dialog-done" {
		t.Fatalf("save = %d %v %q", rec.Code, rec.Header(), rec.Body.String())
	}
	rules, err := db.ListMailRules(ctx, "owner")
	if err != nil || len(rules) != 1 {
		t.Fatalf("rules = %+v, %v", rules, err)
	}
	rec = identityRequest(t, h, h.handleMailRuleDialog, http.MethodGet, "/api/settings/rules/dialog?edit="+rules[0].ID, nil, nil, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Edit rule") || !strings.Contains(rec.Body.String(), `value="`+rules[0].ID+`"`) {
		t.Fatalf("edit dialog = %d %q", rec.Code, rec.Body.String())
	}
	// (From contains orders and Subject contains order) or Subject contains
	// shipped.
	grouped := mailRuleForm(map[string]string{"name": "Orders", "act_kind": "star"})
	grouped["cond_group"] = []string{"0", "1", "0"}
	grouped["cond_field"] = []string{"from", "subject", "subject"}
	grouped["cond_op"] = []string{"contains", "contains", "contains"}
	grouped["cond_value"] = []string{"orders", "shipped", "order"}
	grouped["cond_folder"] = []string{"", "", ""}
	rec = identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, grouped, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "owner@example.com · 3 conditions in 2 groups · Star") {
		t.Fatalf("save grouped = %d %q", rec.Code, rec.Body.String())
	}
	rules, err = db.ListMailRules(ctx, "owner")
	if err != nil || len(rules) != 2 {
		t.Fatalf("rules = %+v, %v", rules, err)
	}
	offers, orders := rules[0], rules[1]
	route := map[string]string{"id": offers.ID}

	// Another user sees none of it and can change none of it.
	rec = identityRequest(t, h, h.handleMailRulesPanel, http.MethodGet, "/api/settings/rules/panel", nil, nil, false)
	if strings.Contains(rec.Body.String(), "Offers") {
		t.Fatalf("attacker panel = %q", rec.Body.String())
	}
	for name, rec := range map[string]interface{ Result() *http.Response }{
		"edit":    identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, mailRuleForm(map[string]string{"id": offers.ID, "account_ids": "all"}), false),
		"enabled": identityRequest(t, h, h.handleMailRuleEnabled, http.MethodPost, "/api/settings/rules/"+offers.ID+"/enabled", route, url.Values{}, false),
		"delete":  identityRequest(t, h, h.handleDeleteMailRule, http.MethodDelete, "/api/settings/rules/"+offers.ID, route, nil, false),
		"run":     identityRequest(t, h, h.handleMailRuleRunDialog, http.MethodGet, "/api/settings/rules/"+offers.ID+"/run", route, nil, false),
	} {
		if code := rec.Result().StatusCode; code != http.StatusNotFound {
			t.Fatalf("attacker %s = %d", name, code)
		}
	}
	if got, err := db.GetMailRule(ctx, "owner", offers.ID); err != nil || !got.Enabled || !slices.Equal(got.AccountIDs, []string{"victim-account"}) {
		t.Fatalf("after attacker = %+v, %v", got, err)
	}

	rec = identityRequest(t, h, h.handleMailRuleOrder, http.MethodPost, "/api/settings/rules/order", nil, url.Values{"rule_id": {orders.ID, offers.ID}}, true)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("order = %d %q", rec.Code, rec.Body.String())
	}
	if rules, _ = db.ListMailRules(ctx, "owner"); rules[0].ID != orders.ID {
		t.Fatalf("after order = %+v", rules)
	}
	rec = identityRequest(t, h, h.handleMailRuleOrder, http.MethodPost, "/api/settings/rules/order", nil, url.Values{"rule_id": {orders.ID}}, true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale order = %d", rec.Code)
	}
	rec = identityRequest(t, h, h.handleMailRuleEnabled, http.MethodPost, "/api/settings/rules/"+orders.ID+"/enabled", map[string]string{"id": orders.ID}, url.Values{}, true)
	if got, _ := db.GetMailRule(ctx, "owner", orders.ID); rec.Code != http.StatusNoContent || got.Enabled {
		t.Fatalf("turn off = %d, %+v", rec.Code, got)
	}
	rec = identityRequest(t, h, h.handleDeleteMailRule, http.MethodDelete, "/api/settings/rules/"+orders.ID, map[string]string{"id": orders.ID}, nil, true)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "Orders") {
		t.Fatalf("delete = %d %q", rec.Code, rec.Body.String())
	}

	// Running by hand counts in the background what the rule would change,
	// and changes nothing until started; then it changes it, queues the
	// changes, wakes the queue and tells pages, and records a summary.
	events := h.syncer.Events().Subscribe()
	defer h.syncer.Events().Unsubscribe(events)
	rec = identityRequest(t, h, h.handleMailRuleRunDialog, http.MethodGet, "/api/settings/rules/"+offers.ID+"/run", route, nil, true)
	job := mailRuleRunJobID.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="mail-rule-dialog"`) || job == nil ||
		!strings.Contains(rec.Body.String(), "owner@example.com · 1 condition · Archive") {
		t.Fatalf("run dialog = %d %q", rec.Code, rec.Body.String())
	}
	jobRoute := map[string]string{"job": job[1]}
	run := waitMailRuleRun(t, h, "owner", job[1], models.MailRuleRunCounted)
	if run.Matches != 1 || run.Scanned != 2 || run.Total != 2 {
		t.Fatalf("counted = %+v", run)
	}
	rec = identityRequest(t, h, h.handleMailRuleRunJob, http.MethodGet, "/api/settings/rule-runs/"+job[1], jobRoute, nil, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-mail-rule-run-total="1"`) || !strings.Contains(rec.Body.String(), "Run on 1 message") {
		t.Fatalf("counted panel = %d %q", rec.Code, rec.Body.String())
	}
	var pending int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM message_mutations`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("counting queued %d changes, %v", pending, err)
	}
	// Another user can't see or start it.
	for name, handle := range map[string]func(http.ResponseWriter, *http.Request){"show": h.handleMailRuleRunJob, "start": h.handleStartMailRuleRun, "stop": h.handleStopMailRuleRun} {
		if rec := identityRequest(t, h, handle, http.MethodPost, "/api/settings/rule-runs/"+job[1], jobRoute, url.Values{}, false); rec.Code != http.StatusNotFound {
			t.Fatalf("attacker %s = %d", name, rec.Code)
		}
	}

	rec = identityRequest(t, h, h.handleStartMailRuleRun, http.MethodPost, "/api/settings/rule-runs/"+job[1]+"/start", jobRoute, url.Values{}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("start = %d %q", rec.Code, rec.Body.String())
	}
	run = waitMailRuleRun(t, h, "owner", job[1], models.MailRuleRunDone)
	if run.Changed != 1 || run.Processed != 1 {
		t.Fatalf("done = %+v", run)
	}
	rec = identityRequest(t, h, h.handleMailRuleRunJob, http.MethodGet, "/api/settings/rule-runs/"+job[1], jobRoute, nil, true)
	if !strings.Contains(rec.Body.String(), "Changed 1 message in Inbox.") {
		t.Fatalf("done panel = %q", rec.Body.String())
	}
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM message_mutations WHERE kind = 'move'`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("queued moves = %d, %v", pending, err)
	}
	select {
	case <-h.messageMutationWake:
	default:
		t.Fatal("the queued-changes worker wasn't woken")
	}
	refreshed, states := map[string]bool{}, []string{}
	for len(events) > 0 {
		switch event := <-events; event.Type {
		case mailpkg.EventMutation:
			refreshed[event.FolderID] = true
		case mailpkg.EventMailRuleRun:
			if event.UserID != "owner" {
				t.Fatalf("run event for %q", event.UserID)
			}
			if state := event.Payload["state"].(string); len(states) == 0 || states[len(states)-1] != state {
				states = append(states, state)
			}
		}
	}
	if !refreshed["owner-inbox"] || !refreshed["owner-archive"] {
		t.Fatalf("refreshed folders = %v", refreshed)
	}
	if strings.Join(states, ",") != "counted,running,done" {
		t.Fatalf("run events = %v", states)
	}
	runs, err := db.ListMailRuleRuns(ctx, "owner", 0)
	if err != nil || len(runs) != 1 || runs[0].Trigger != models.MailRuleTriggerManual || mailrules.DetailText(context.Background(), runs[0].Detail) != "Run by hand on Inbox: changed 1 message" {
		t.Fatalf("activity = %+v, %v", runs, err)
	}

	// A second run finds nothing; a change of folder counts again there.
	rec = identityRequest(t, h, h.handleMailRuleRunScope, http.MethodPost, "/api/settings/rules/"+offers.ID+"/run/scope", route, url.Values{"scope": {"role:inbox"}}, true)
	again := mailRuleRunJobID.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || again == nil || again[1] == job[1] {
		t.Fatalf("count again = %d %q", rec.Code, rec.Body.String())
	}
	if run = waitMailRuleRun(t, h, "owner", again[1], models.MailRuleRunCounted); run.Matches != 0 {
		t.Fatalf("second count = %+v", run)
	}
	if h.mailRuleRuns.job("owner", job[1]) != nil {
		t.Fatal("the earlier run of the rule was kept")
	}

	// The activity shows the run's summary to its owner only, filters, and
	// clears.
	rec = identityRequest(t, h, h.handleMailRuleActivity, http.MethodGet, "/api/settings/rules/activity", nil, nil, true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `id="mail-rule-activity-dialog"`) || !strings.Contains(body, "Run by hand on Inbox: changed 1 message") {
		t.Fatalf("activity = %d %q", rec.Code, body)
	}
	rec = identityRequest(t, h, h.handleMailRuleActivityList, http.MethodGet, "/api/settings/rules/activity/list?failed=1", nil, nil, true)
	if !strings.Contains(rec.Body.String(), "Nothing here matches.") {
		t.Fatalf("failures only = %q", rec.Body.String())
	}
	rec = identityRequest(t, h, h.handleMailRuleActivity, http.MethodGet, "/api/settings/rules/activity", nil, nil, false)
	if strings.Contains(rec.Body.String(), "Run by hand on Inbox") {
		t.Fatalf("attacker activity = %q", rec.Body.String())
	}
	rec = identityRequest(t, h, h.handleClearMailRuleActivity, http.MethodPost, "/api/settings/rules/activity/clear", nil, url.Values{}, false)
	if runs, _ := db.ListMailRuleRuns(ctx, "owner", 0); len(runs) != 1 {
		t.Fatalf("attacker cleared the activity: %+v", runs)
	}
	rec = identityRequest(t, h, h.handleClearMailRuleActivity, http.MethodPost, "/api/settings/rules/activity/clear", nil, url.Values{}, true)
	if runs, _ := db.ListMailRuleRuns(ctx, "owner", 0); rec.Code != http.StatusOK || len(runs) != 0 || !strings.Contains(rec.Body.String(), "Nothing yet.") {
		t.Fatalf("clear = %d %q, %+v", rec.Code, rec.Body.String(), runs)
	}
}

var mailRuleRunJobID = regexp.MustCompile(`data-mail-rule-run="([0-9a-f]+)"`)

// waitMailRuleRun waits for the owner's run to reach state.
func waitMailRuleRun(t *testing.T, h *Handler, owner, id, state string) models.MailRuleRunData {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		job := h.mailRuleRuns.job(owner, id)
		if job == nil {
			t.Fatalf("run %s is gone", id)
		}
		run := h.mailRuleRuns.snapshot(job)
		if run.State == state {
			return run
		}
		if run.Finished() || time.Now().After(deadline) {
			t.Fatalf("run = %+v, want %s", run, state)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Stopping a count leaves nothing to run.
func TestStopMailRuleCount(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	rule, err := db.SaveMailRuleGuarded(t.Context(), "owner", models.MailRule{Name: "Offers", AccountsChosen: true, AccountIDs: []string{"victim-account"}, Enabled: true,
		Conditions: []models.MailRuleCondition{{Field: "subject", Operator: "contains", Value: "o"}},
		Actions:    []models.MailRuleAction{{Kind: models.MailRuleActionStar}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.mailRuleRuns.scanBatch, h.mailRuleRuns.pause = 1, time.Hour

	rec := identityRequest(t, h, h.handleMailRuleRunDialog, http.MethodGet, "/api/settings/rules/"+rule.ID+"/run", map[string]string{"id": rule.ID}, nil, true)
	job := mailRuleRunJobID.FindStringSubmatch(rec.Body.String())
	if job == nil {
		t.Fatalf("run dialog = %q", rec.Body.String())
	}
	deadline := time.Now().Add(10 * time.Second)
	for h.mailRuleRuns.snapshot(h.mailRuleRuns.job("owner", job[1])).Scanned == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the count didn't start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	rec = identityRequest(t, h, h.handleStopMailRuleRun, http.MethodPost, "/api/settings/rule-runs/"+job[1]+"/stop", map[string]string{"job": job[1]}, url.Values{}, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Stopped. Nothing was changed.") {
		t.Fatalf("stop = %d %q", rec.Code, rec.Body.String())
	}
	rec = identityRequest(t, h, h.handleStartMailRuleRun, http.MethodPost, "/api/settings/rule-runs/"+job[1]+"/start", map[string]string{"job": job[1]}, url.Values{}, true)
	if run := h.mailRuleRuns.snapshot(h.mailRuleRuns.job("owner", job[1])); run.State != models.MailRuleRunStopped {
		t.Fatalf("started a stopped count: %+v", run)
	}
}

// Rules selected in the list are turned on or off, or deleted, together,
// and the list says how many changed. Another person's selection changes
// none of the owner's rules.
func TestChangeSelectedMailRules(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	ctx := t.Context()
	var ids []string
	for _, name := range []string{"Offers", "Orders", "Lunch on Friday"} {
		rule, err := db.SaveMailRuleGuarded(ctx, "owner", models.MailRule{Name: name, Enabled: true,
			Conditions: []models.MailRuleCondition{{Field: "subject", Operator: "contains", Value: "o"}},
			Actions:    []models.MailRuleAction{{Kind: models.MailRuleActionStar}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, rule.ID)
	}
	selected := url.Values{"rule_ids": {ids[0] + "," + ids[1]}}
	enabledRules := func() (on []string) {
		t.Helper()
		rules, err := db.ListMailRules(ctx, "owner")
		if err != nil {
			t.Fatal(err)
		}
		for _, rule := range rules {
			if rule.Enabled {
				on = append(on, rule.Name)
			}
		}
		return on
	}

	rec := identityRequest(t, h, h.handleMailRulesEnabled, http.MethodPost, "/api/settings/rules/selected/enabled", nil, url.Values{"rule_ids": selected["rule_ids"], "enabled": {""}}, false)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "Offers") || len(enabledRules()) != 3 {
		t.Fatalf("someone else's selection = %d %q, on %v", rec.Code, rec.Body.String(), enabledRules())
	}
	rec = identityRequest(t, h, h.handleMailRulesEnabled, http.MethodPost, "/api/settings/rules/selected/enabled", nil, url.Values{"rule_ids": selected["rule_ids"], "enabled": {""}}, true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "2 rules turned off.") || strings.Join(enabledRules(), ",") != "Lunch on Friday" {
		t.Fatalf("turn off = %d %q, on %v", rec.Code, body, enabledRules())
	}
	rec = identityRequest(t, h, h.handleMailRulesEnabled, http.MethodPost, "/api/settings/rules/selected/enabled", nil, url.Values{"rule_ids": {ids[0]}, "enabled": {"1"}}, true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "1 rule turned on.") || len(enabledRules()) != 2 {
		t.Fatalf("turn on = %d %q", rec.Code, body)
	}

	rec = identityRequest(t, h, h.handleDeleteMailRules, http.MethodPost, "/api/settings/rules/selected/delete", nil, selected, true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "2 rules deleted.") || !strings.Contains(body, "Lunch on Friday") || strings.Contains(body, ">Offers<") {
		t.Fatalf("delete = %d %q", rec.Code, body)
	}
	if rules, err := db.ListMailRules(ctx, "owner"); err != nil || len(rules) != 1 || rules[0].ID != ids[2] {
		t.Fatalf("rules left = %+v, %v", rules, err)
	}
	if rec = identityRequest(t, h, h.handleDeleteMailRules, http.MethodPost, "/api/settings/rules/selected/delete", nil, url.Values{"rule_ids": {""}}, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("nothing selected = %d", rec.Code)
	}
}

// Opened from a folder's menu in the sidebar, the rules list says which
// folder it shows the rules of, and every rule carries the folders it moves
// mail into, which the list is filtered by.
func TestMailRulesPanelForFolder(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	ctx := t.Context()
	for _, rule := range []models.MailRule{
		{Name: "Receipts", Actions: []models.MailRuleAction{{Kind: models.MailRuleActionMove, Folder: &models.MailRuleFolderTarget{FolderID: "owner-receipts"}}}},
		{Name: "Old offers", Actions: []models.MailRuleAction{{Kind: models.MailRuleActionArchive}}},
		{Name: "Lunch on Friday", Actions: []models.MailRuleAction{{Kind: models.MailRuleActionStar}}},
	} {
		rule.Enabled = true
		rule.Conditions = []models.MailRuleCondition{{Field: "subject", Operator: "contains", Value: "o"}}
		if _, err := db.SaveMailRuleGuarded(ctx, "owner", rule, nil); err != nil {
			t.Fatal(err)
		}
	}

	rec := identityRequest(t, h, h.handleMailRulesPanel, http.MethodGet, "/api/settings/rules/panel?filter_folder=owner-receipts", nil, nil, true)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `data-filter-folder="owner-receipts"`) ||
		!strings.Contains(body, "Puts mail in Receipts in owner@example.com") || !strings.Contains(body, `data-mail-rules-filter-remove="folder"`) {
		t.Fatalf("panel for a folder = %d %q", rec.Code, body)
	}
	for _, want := range []string{`data-mail-rule-folders="[&#34;owner-receipts&#34;]"`, `data-mail-rule-folders="[&#34;owner-archive&#34;]"`, `data-mail-rule-folders="[]"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("panel lacks %s: %q", want, body)
		}
	}
	// A special folder is named as the sidebar names it.
	rec = identityRequest(t, h, h.handleMailRulesPanel, http.MethodGet, "/api/settings/rules/panel?filter_folder=owner-archive", nil, nil, true)
	if body := rec.Body.String(); !strings.Contains(body, "Puts mail in Archive in owner@example.com") {
		t.Fatalf("panel for Archive = %d %q", rec.Code, body)
	}
	// A folder that isn't the user's, or no folder, shows every rule.
	for _, path := range []string{"/api/settings/rules/panel?filter_folder=someone-elses", "/api/settings/rules/panel"} {
		rec = identityRequest(t, h, h.handleMailRulesPanel, http.MethodGet, path, nil, nil, true)
		if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `data-filter-folder=""`) || mailRulesPillShown.MatchString(body) || !strings.Contains(body, `data-mail-rule-folders="[&#34;owner-receipts&#34;]"`) {
			t.Fatalf("%s = %d %q", path, rec.Code, body)
		}
	}

	// A folder's menu shows how many rules the list would show for it, a
	// rule turned off included.
	if _, err := db.SaveMailRuleGuarded(ctx, "owner", models.MailRule{Name: "Old receipts",
		Conditions: []models.MailRuleCondition{{Field: "subject", Operator: "contains", Value: "receipt"}},
		Actions:    []models.MailRuleAction{{Kind: models.MailRuleActionMove, Folder: &models.MailRuleFolderTarget{FolderID: "owner-receipts"}}}}, nil); err != nil {
		t.Fatal(err)
	}
	for folder, want := range map[string]string{"owner-receipts": `{"count":2}`, "owner-archive": `{"count":1}`, "owner-inbox": `{"count":0}`, "someone-elses": `{"count":0}`, "": `{"count":0}`} {
		rec = identityRequest(t, h, h.handleMailRuleFolderCount, http.MethodGet, "/api/settings/rules/folder-count?folder="+folder, nil, nil, true)
		if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
			t.Errorf("count for %q = %d %s, want %s", folder, rec.Code, got, want)
		}
	}
}

// A rule's categories are set in its form, shown in the list, and added to
// or taken off several rules at once in their own dialog, which says what
// is wrong with a category it can't add.
func TestMailRuleCategories(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	ctx := t.Context()

	// The form sends its categories, and drawing it again keeps them.
	form := mailRuleForm(nil)
	form["tags"] = []string{"#Shopping", "Receipts"}
	rec := identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, form, true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `name="tags" value="#Shopping"`) || !strings.Contains(body, `name="tags" value="Receipts"`) ||
		// The chosen categories are chips with items, though no rule has them yet, and a new one can be added.
		!strings.Contains(body, `data-slot="combobox-item" data-templ-value="#Shopping" data-selected="true"`) || !strings.Contains(body, `data-templ-create="Add “{value}”"`) {
		t.Fatalf("form drawn again = %d %q", rec.Code, body)
	}
	rec = identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, form, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d %q", rec.Code, rec.Body.String())
	}
	form = mailRuleForm(map[string]string{"name": "Orders"})
	form["tags"] = []string{"shopping"}
	if rec = identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, form, true); rec.Code != http.StatusOK {
		t.Fatalf("save another = %d %q", rec.Code, rec.Body.String())
	}
	if rec = identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, mailRuleForm(map[string]string{"name": "Lunch on Friday"}), true); rec.Code != http.StatusOK {
		t.Fatalf("save a third = %d %q", rec.Code, rec.Body.String())
	}
	rules, err := db.ListMailRules(ctx, "owner")
	if err != nil || len(rules) != 3 || strings.Join(rules[0].Tags, ",") != "Receipts,Shopping" || strings.Join(rules[1].Tags, ",") != "Shopping" || len(rules[2].Tags) != 0 {
		t.Fatalf("saved rules = %+v, %v", rules, err)
	}
	ids := []string{rules[0].ID, rules[1].ID, rules[2].ID}

	// The list shows each rule's categories, and the form suggests them.
	rec = identityRequest(t, h, h.handleMailRulesPanel, http.MethodGet, "/api/settings/rules/panel", nil, nil, true)
	if body := rec.Body.String(); !strings.Contains(body, `data-mail-rule-tags="[&#34;Receipts&#34;,&#34;Shopping&#34;]"`) || !strings.Contains(body, `aria-label="Categories"`) {
		t.Fatalf("list = %q", body)
	}
	rec = identityRequest(t, h, h.handleMailRuleDialog, http.MethodGet, "/api/settings/rules/dialog?edit="+ids[2], nil, nil, true)
	if body := rec.Body.String(); !strings.Contains(body, `data-slot="combobox-item" data-templ-value="Receipts"`) || !strings.Contains(body, `data-slot="combobox-item" data-templ-value="Shopping"`) {
		t.Fatalf("form suggestions = %q", rec.Body.String())
	}

	// Taking categories off lists only those the selected rules have, with
	// how many of them have each.
	rec = identityRequest(t, h, h.handleMailRuleTagDialog, http.MethodGet, "/api/settings/rules/selected/tags?remove=1&rule_ids="+ids[1]+","+ids[2], nil, nil, true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "Remove categories") || !strings.Contains(body, "From the 2 selected rules.") ||
		!strings.Contains(body, `value="Shopping"`) || strings.Contains(body, `value="Receipts"`) || !strings.Contains(body, "on 1 rule") {
		t.Fatalf("remove dialog = %d %q", rec.Code, body)
	}
	rec = identityRequest(t, h, h.handleMailRuleTagDialog, http.MethodGet, "/api/settings/rules/selected/tags?rule_ids="+ids[2], nil, nil, true)
	if body := rec.Body.String(); !strings.Contains(body, "Add categories") || !strings.Contains(body, "To the selected rule.") || !strings.Contains(body, `data-slot="combobox-item" data-templ-value="Receipts"`) {
		t.Fatalf("add dialog = %q", body)
	}

	selected := func(tags ...string) url.Values {
		return url.Values{"rule_ids": {ids[1] + "," + ids[2]}, "tags": tags}
	}
	rec = identityRequest(t, h, h.handleMailRulesTags, http.MethodPost, "/api/settings/rules/selected/tags", nil, selected("Travel", "bills"), true)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "Categories added to 2 rules.") || rec.Header().Get("HX-Trigger") != "mail-rule-dialog-done" {
		t.Fatalf("add = %d %q", rec.Code, body)
	}
	// What can't be a category keeps the dialog open, saying why, with
	// what was typed.
	for tag, want := range map[string]string{"a,b": "A category can&#39;t contain a comma.", "  ": "Enter the category to add."} {
		rec = identityRequest(t, h, h.handleMailRulesTags, http.MethodPost, "/api/settings/rules/selected/tags", nil, selected(tag), true)
		if body := rec.Body.String(); !strings.Contains(body, want) || !strings.Contains(body, "data-mail-rule-tag-change") || rec.Header().Get("HX-Trigger") != "" {
			t.Errorf("add %q = %q, want %q", tag, body, want)
		}
	}
	rec = identityRequest(t, h, h.handleMailRulesTags, http.MethodPost, "/api/settings/rules/selected/tags", nil, selected("1", "2", "3", "4", "5", "6", "7", "8", "9"), true)
	if body := rec.Body.String(); !strings.Contains(body, "A rule can have at most 10 categories.") || !strings.Contains(body, `name="tags" value="9"`) {
		t.Fatalf("too many = %q", body)
	}
	remove := selected()
	remove.Set("remove", "1")
	rec = identityRequest(t, h, h.handleMailRulesTags, http.MethodPost, "/api/settings/rules/selected/tags", nil, remove, true)
	if body := rec.Body.String(); !strings.Contains(body, "Choose the categories to remove.") {
		t.Fatalf("remove nothing = %q", body)
	}
	remove["tags"] = []string{"Travel", "Shopping"}
	rec = identityRequest(t, h, h.handleMailRulesTags, http.MethodPost, "/api/settings/rules/selected/tags", nil, remove, true)
	if body := rec.Body.String(); !strings.Contains(body, "Categories removed from 2 rules.") {
		t.Fatalf("remove = %q", body)
	}
	rules, err = db.ListMailRules(ctx, "owner")
	if err != nil || strings.Join(rules[0].Tags, ",") != "Receipts,Shopping" || strings.Join(rules[1].Tags, ",") != "bills" || strings.Join(rules[2].Tags, ",") != "bills" {
		t.Fatalf("rules after the changes = %+v, %v", rules, err)
	}
	// Another person's rules change neither way.
	rec = identityRequest(t, h, h.handleMailRulesTags, http.MethodPost, "/api/settings/rules/selected/tags", nil, selected("Travel"), false)
	if rules, err = db.ListMailRules(ctx, "owner"); err != nil || strings.Join(rules[1].Tags, ",") != "bills" {
		t.Fatalf("someone else's change = %d, %+v, %v", rec.Code, rules, err)
	}
}

// The rules list's filters come with each request and the list is drawn
// with them: the categories some rule has, as a pill and in the Filters
// menu. A rule just added that they would hide clears them.
func TestMailRulesListFilters(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	ctx := t.Context()
	for _, rule := range []models.MailRule{
		{Name: "Receipts", Tags: []string{"Finance"}, Actions: []models.MailRuleAction{{Kind: models.MailRuleActionMove, Folder: &models.MailRuleFolderTarget{FolderID: "owner-receipts"}}}},
		{Name: "Bank", Tags: []string{"Finance", "Bills"}, Actions: []models.MailRuleAction{{Kind: models.MailRuleActionStar}}},
	} {
		rule.Enabled = true
		rule.Conditions = []models.MailRuleCondition{{Field: "subject", Operator: "contains", Value: "o"}}
		if _, err := db.SaveMailRuleGuarded(ctx, "owner", rule, nil); err != nil {
			t.Fatal(err)
		}
	}

	rec := identityRequest(t, h, h.handleMailRulesPanel, http.MethodGet, "/api/settings/rules/panel?filter_tag=finance,Travel&filter_folder=owner-receipts", nil, nil, true)
	body := rec.Body.String()
	for _, want := range []string{
		`data-filter-tags="[&#34;Finance&#34;]"`, // spelled as the rules spell it; Travel is no category
		"Category: Finance",
		`data-mail-rules-filter-remove="tags"`,
		`data-filter-folder="owner-receipts"`,
		`data-active="true" data-mail-rules-filters-trigger=""`,
		`data-templ-value="Bills"`,
		`data-mail-rule-category-filter="Bills"`,
		`aria-label="Show only rules in Finance"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("filtered list lacks %s", want)
		}
	}
	if t.Failed() {
		t.Fatalf("filtered list = %d %q", rec.Code, body)
	}
	// Changes to the rules draw the list again with the filters they carry.
	ids := []string{}
	rules, err := db.ListMailRules(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range rules {
		ids = append(ids, rule.ID)
	}
	rec = identityRequest(t, h, h.handleMailRulesEnabled, http.MethodPost, "/api/settings/rules/selected/enabled", nil, url.Values{"rule_ids": {ids[0]}, "enabled": {""}, "filter_tag": {"Bills"}}, true)
	if body := rec.Body.String(); !strings.Contains(body, `data-filter-tags="[&#34;Bills&#34;]"`) || !strings.Contains(body, "Category: Bills") {
		t.Fatalf("list after a change = %q", body)
	}

	// A rule added in a category being shown keeps the filters; one they
	// would hide clears them, so it shows.
	form := mailRuleForm(map[string]string{"name": "Card"})
	form["tags"] = []string{"Bills"}
	form["filter_tag"] = []string{"Bills"}
	rec = identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, form, true)
	if body := rec.Body.String(); !strings.Contains(body, `data-filter-tags="[&#34;Bills&#34;]"`) {
		t.Fatalf("a new rule the filters show = %q", body)
	}
	form = mailRuleForm(map[string]string{"name": "Lunch on Friday"})
	form["filter_tag"] = []string{"Bills"}
	form["filter_folder"] = []string{"owner-receipts"}
	rec = identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, form, true)
	if body := rec.Body.String(); !strings.Contains(body, `data-filter-tags="[]"`) || !strings.Contains(body, `data-filter-folder=""`) || mailRulesPillShown.MatchString(body) {
		t.Fatalf("a new rule the filters hide = %q", body)
	}
}

// The list's filters by account, on or off, and kind of action come with
// each request too, dropping what names nothing, and draw as pills.
func TestMailRulesListMoreFilters(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	ctx := t.Context()
	if _, err := db.SaveMailRuleGuarded(ctx, "owner", models.MailRule{Name: "Receipts", Enabled: true, AccountsChosen: true, AccountIDs: []string{"victim-account"},
		Conditions: []models.MailRuleCondition{{Field: "subject", Operator: "contains", Value: "o"}},
		Actions:    []models.MailRuleAction{{Kind: models.MailRuleActionStar}, {Kind: models.MailRuleActionArchive}}}, nil); err != nil {
		t.Fatal(err)
	}

	rec := identityRequest(t, h, h.handleMailRulesPanel, http.MethodGet, "/api/settings/rules/panel?filter_account=victim-account,someone-elses&filter_status=off&filter_action=star,erase", nil, nil, true)
	body := rec.Body.String()
	for _, want := range []string{
		`data-filter-accounts="[&#34;victim-account&#34;]"`,
		`data-filter-status="off"`,
		`data-filter-actions="[&#34;star&#34;]"`,
		"Account: owner@example.com",
		"Turned off",
		"Action: Star",
		`data-mail-rules-filter-remove="accounts"`,
		`data-mail-rules-filter-remove="status"`,
		`data-mail-rules-filter-remove="actions"`,
		`data-mail-rule-accounts="[&#34;victim-account&#34;]"`,
		`data-mail-rule-on="true"`,
		`data-mail-rule-actions="[&#34;star&#34;,&#34;archive&#34;]"`,
		`data-templ-value="mark_read"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("list lacks %s", want)
		}
	}
	if t.Failed() {
		t.Fatalf("list = %q", body)
	}
	// With one account to choose from there's no account to pick.
	if strings.Contains(body, `name="filter_account"`) {
		t.Errorf("one account still offers accounts to filter by")
	}
	rec = identityRequest(t, h, h.handleMailRulesPanel, http.MethodGet, "/api/settings/rules/panel?filter_status=maybe", nil, nil, true)
	if body := rec.Body.String(); !strings.Contains(body, `data-filter-status=""`) || mailRulesPillShown.MatchString(body) {
		t.Fatalf("an unknown status = %q", body)
	}

	// A rule added turned on, while the list shows rules turned off, clears
	// the filters so it shows.
	form := mailRuleForm(map[string]string{"name": "Lunch on Friday"})
	form["filter_status"] = []string{"off"}
	rec = identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, form, true)
	if body := rec.Body.String(); !strings.Contains(body, `data-filter-status=""`) {
		t.Fatalf("a new rule the status filter hides = %q", body)
	}
}

// mailRulesPillShown finds a pill of the rules list's filters; the pill the
// page draws others from names no filter.
var mailRulesPillShown = regexp.MustCompile(`data-mail-rules-filter-remove="[a-z]`)

// TestMailRuleFormAccounts reads every account the rule form's accounts
// field sends, one value per choice, and the comma lists older pages sent.
func TestMailRuleFormAccounts(t *testing.T) {
	for name, tc := range map[string]struct {
		values []string
		chosen bool
		ids    []string
	}{
		"all accounts":      {values: []string{"all"}, chosen: false},
		"one account":       {values: []string{"work"}, chosen: true, ids: []string{"work"}},
		"two accounts":      {values: []string{"work", "home"}, chosen: true, ids: []string{"work", "home"}},
		"a list of two":     {values: []string{"work,home"}, chosen: true, ids: []string{"work", "home"}},
		"nothing sent back": {values: nil, chosen: true},
	} {
		t.Run(name, func(t *testing.T) {
			form := mailRuleForm(nil)
			form["account_ids"] = tc.values
			r, err := http.NewRequest(http.MethodPost, "/api/settings/rules", strings.NewReader(form.Encode()))
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			rule, _ := mailRuleFromForm(r)
			if rule.AccountsChosen != tc.chosen || !slices.Equal(rule.AccountIDs, tc.ids) {
				t.Fatalf("accounts = chosen %t %q, want chosen %t %q", rule.AccountsChosen, rule.AccountIDs, tc.chosen, tc.ids)
			}
		})
	}
}

// Copy to folder is offered once there is another account to copy to. Its
// folders are those of the other accounts, a rule for every account says
// whose mail isn't copied, and what is saved copies to the folder chosen.
func TestMailRuleCopyForm(t *testing.T) {
	h, db := newMailRulesTestHandler(t)
	form := func(fields map[string]string) string {
		t.Helper()
		rec := identityRequest(t, h, h.handleMailRuleForm, http.MethodPost, "/api/settings/rules/form", nil, mailRuleForm(fields), true)
		if rec.Code != http.StatusOK {
			t.Fatalf("form = %d %q", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	const offered = `data-templ-value="copy"`
	if strings.Contains(form(nil), offered) {
		t.Fatal("copying is offered with nowhere to copy to")
	}
	local, err := db.EnsureLocalFoldersAccount(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	archive := storage.LocalFolderID(local, "archive")
	if !strings.Contains(form(nil), offered) {
		t.Fatal("copying isn't offered beside Local folders")
	}

	// Changing a move to a copy keeps a folder that takes copies, and drops
	// one that doesn't.
	body := form(map[string]string{"act_kind": "copy", "act_folder": "id:owner-receipts"})
	if !strings.Contains(body, `data-folder-field-choice="id:`+archive+`"`) || strings.Contains(body, `data-folder-field-choice="id:owner-receipts"`) || strings.Contains(body, `data-folder-field-choice="role:`) ||
		!strings.Contains(body, "The message stays where it is.") || strings.Contains(body, `value="id:owner-receipts"`) {
		t.Fatalf("copy folders of a rule for one account: %q", body)
	}
	if body = form(map[string]string{"act_kind": "copy", "act_folder": "id:" + archive}); !strings.Contains(body, `value="id:`+archive+`"`) || strings.Contains(body, "copied, because") {
		t.Fatalf("copy to Local folders: %q", body)
	}

	// With a second mail account, either one's folders take the other's mail.
	if _, err := db.Write().Exec(`INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('second-account', 'owner', 'imap', 'sky@example.org')`); err != nil {
		t.Fatal(err)
	}
	if body = form(map[string]string{"account_ids": "all", "act_kind": "copy", "act_folder": "id:owner-receipts"}); !strings.Contains(body, `value="id:owner-receipts"`) ||
		!strings.Contains(body, "Mail that arrives in owner@example.com isn&#39;t copied, because the folder is in that account.") {
		t.Fatalf("copy for every account: %q", body)
	}

	save := func(fields map[string]string) string {
		t.Helper()
		rec := identityRequest(t, h, h.handleSaveMailRule, http.MethodPost, "/api/settings/rules", nil, mailRuleForm(fields), true)
		if rec.Code != http.StatusOK {
			t.Fatalf("save = %d %q", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	if body = save(map[string]string{"act_kind": "copy"}); !strings.Contains(body, "Choose the folder to copy mail to.") {
		t.Fatalf("copy with no folder: %q", body)
	}
	if body = save(map[string]string{"act_kind": "copy", "act_folder": "id:owner-receipts"}); !strings.Contains(body, "Choose a folder of another account to copy mail to.") {
		t.Fatalf("copy within the rule's only account: %q", body)
	}
	if body = save(map[string]string{"act_kind": "copy", "act_folder": "id:" + archive}); !strings.Contains(body, "Copy to Archive in Local folders") {
		t.Fatalf("saved copy in the list: %q", body)
	}
	rules, err := db.ListMailRules(t.Context(), "owner")
	if err != nil || len(rules) != 1 {
		t.Fatalf("rules = %+v, %v", rules, err)
	}
	if action := rules[0].Actions[0]; action.Kind != models.MailRuleActionCopy || action.Folder.FolderID != archive || action.Folder.AccountID != local {
		t.Fatalf("saved action = %+v, folder %+v", action, action.Folder)
	}
}
