package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// addMailTransferTarget adds a second account on the fake server, with an
// Inbox that already has one of the first account's messages.
func (f *mailExportFixture) addMailTransferTarget(t *testing.T) (models.Account, string) {
	t.Helper()
	ctx := t.Context()
	user := imapmemserver.NewUser("sky@example.test", "other-secret")
	f.mem.AddUser(user)
	client, err := imapclient.DialInsecure(f.imapAddr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.Login("sky@example.test", "other-secret").Wait(); err != nil {
		t.Fatal(err)
	}
	_ = client.Create("INBOX", nil).Wait()
	raw := mailExportTestMessage("Garden plans", "The tomatoes go by the fence.")
	command := client.Append("INBOX", int64(len(raw)), nil)
	_, _ = command.Write([]byte(raw))
	_ = command.Close()
	if _, err := command.Wait(); err != nil {
		t.Fatal(err)
	}
	created, err := f.h.accountStore.CreateAccount(ctx, "owner", &models.CreateAccountRequest{
		Provider: "imap", AuthMethod: "plain", EmailAddress: "sky@example.test", DisplayName: "Sky Example",
		IMAPHost: "127.0.0.1", IMAPPort: f.port, IMAPTLSMode: "plaintext",
		SMTPHost: "127.0.0.1", SMTPPort: 1, SMTPTLSMode: "plaintext",
		Username: "sky@example.test", Password: "other-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	inbox := created.ID + "-inbox"
	if _, err := f.db.Write().ExecContext(ctx, `INSERT INTO folders (id, account_id, remote_id, name, role, selectable) VALUES (?, ?, 'INBOX', 'Inbox', 'inbox', 1)`, inbox, created.ID); err != nil {
		t.Fatal(err)
	}
	result, err := f.db.Write().ExecContext(ctx, `INSERT INTO messages (account_id, subject, from_email, internet_message_id) VALUES (?, 'Garden plans', 'juno@example.test', '<garden-plans@example.test>')`, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := result.LastInsertId()
	if _, err := f.db.Write().ExecContext(ctx, `INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read) VALUES (?, ?, 1, 1)`, id, inbox); err != nil {
		t.Fatal(err)
	}
	account, found, err := f.h.mailExportAccount(ctx, "owner", created.ID)
	if err != nil || !found {
		t.Fatalf("second account not listed: %v", err)
	}
	return account, inbox
}

// holdBackgroundSync keeps the sync a transfer starts when it ends from
// running, so it doesn't rebuild the fixture's folders, which have no sync
// state, while the test looks at what the transfer did.
func (f *mailExportFixture) holdBackgroundSync(t *testing.T) {
	t.Helper()
	if _, err := f.db.Write().ExecContext(t.Context(), `UPDATE accounts SET email_sync_enabled = 0`); err != nil {
		t.Fatal(err)
	}
}

func (f *mailExportFixture) waitTransferFinished(t *testing.T, id string) *mailTransferJob {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		job, err := f.h.mailTransfers.load(id)
		if err != nil {
			t.Fatal(err)
		}
		if job.State != mailJobRunning && !f.h.mailTransfers.isRunning(id) {
			return job
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("transfer did not finish")
	return nil
}

func (f *mailExportFixture) serverMessagesAs(t *testing.T, user, password, mailbox string) []serverMessage {
	t.Helper()
	client, err := imapclient.DialInsecure(f.imapAddr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.Login(user, password).Wait(); err != nil {
		t.Fatal(err)
	}
	selected, err := client.Select(mailbox, nil).Wait()
	if err != nil {
		t.Fatalf("select %s: %v", mailbox, err)
	}
	if selected.NumMessages == 0 {
		return nil
	}
	var all goimap.SeqSet
	all.AddRange(1, selected.NumMessages)
	section := &goimap.FetchItemBodySection{Peek: true}
	fetched, err := client.Fetch(all, &goimap.FetchOptions{Flags: true, BodySection: []*goimap.FetchItemBodySection{section}}).Collect()
	if err != nil {
		t.Fatal(err)
	}
	var messages []serverMessage
	for _, message := range fetched {
		messages = append(messages, serverMessage{flags: message.Flags, raw: string(message.FindBodySection(section))})
	}
	return messages
}

// Moving a folder copies each message into the other account, keeps its
// state, skips the ones already there, and then deletes from the first
// account only the messages whose copies are saved.
func TestMailTransferMovesMessagesBetweenAccounts(t *testing.T) {
	f := newMailExportFixture(t)
	f.h.syncer = mail.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
	target, targetInbox := f.addMailTransferTarget(t)
	f.holdBackgroundSync(t)

	req := ownerRequest(httptest.NewRequest(http.MethodGet, "/api/mail/transfers/new?from="+f.account.ID+"&to="+target.ID, nil))
	rec := httptest.NewRecorder()
	f.h.handleNewMailTransfer(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, `name="target:`+f.folders["inbox"]+`" value="`+targetInbox+`" data-folder-field-value`) {
		t.Fatalf("form doesn't suggest the other Inbox:\n%s", body)
	}

	form := url.Values{
		"from": {f.account.ID}, "to": {target.ID}, "mode": {"move"},
		"folder":                              {f.folders["inbox"], f.folders["archive-2024"]},
		"target:" + f.folders["inbox"]:        {targetInbox},
		"target:" + f.folders["archive-2024"]: {mailImportTargetNew},
		"new:" + f.folders["archive-2024"]:    {"Old/2024"},
	}
	start := ownerRequest(httptest.NewRequest(http.MethodPost, "/api/mail/transfers", strings.NewReader(form.Encode())))
	start.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	started := httptest.NewRecorder()
	f.h.handleStartMailTransfer(started, start)
	if !strings.Contains(started.Header().Get("HX-Trigger"), `"mail-jobs-changed":true`) || !strings.Contains(started.Body.String(), "data-mail-transfer-form") {
		t.Fatalf("start = %s", started.Body.String())
	}
	jobs, err := f.h.mailTransfers.jobs("owner")
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %d, %v", len(jobs), err)
	}
	job := f.waitTransferFinished(t, jobs[0].ID)
	if job.State != mailJobDone {
		t.Fatalf("state = %s (%s)", job.State, job.Error)
	}
	_, _, copied, duplicates, failed, deleted := job.totals()
	// Inbox: two copied, Garden plans already there, one gone from the
	// server. Archive/2024: one copied.
	if copied != 3 || duplicates != 1 || failed != 1 || deleted != 4 {
		t.Fatalf("copied %d, duplicates %d, failed %d, deleted %d", copied, duplicates, failed, deleted)
	}

	statusURL := "/api/mail/transfers/status?id=" + job.ID + "&id=missing"
	status := httptest.NewRecorder()
	f.h.handleMailTransferStatus(status, ownerRequest(httptest.NewRequest(http.MethodGet, statusURL, nil)))
	var statuses []mailTransferStatus
	if err := json.Unmarshal(status.Body.Bytes(), &statuses); err != nil || len(statuses) != 1 || statuses[0].State != mailJobDone || statuses[0].Copied != 3 || statuses[0].Deleted != 4 {
		t.Fatalf("status = %s (%v)", status.Body.String(), err)
	}
	status = httptest.NewRecorder()
	f.h.handleMailTransferStatus(status, attackerRequest(httptest.NewRequest(http.MethodGet, statusURL, nil)))
	if strings.TrimSpace(status.Body.String()) != "[]" {
		t.Fatalf("another person sees the status: %s", status.Body.String())
	}

	inbox := f.serverMessagesAs(t, "sky@example.test", "other-secret", "INBOX")
	if len(inbox) != 3 {
		t.Fatalf("other Inbox has %d messages", len(inbox))
	}
	for _, message := range inbox {
		if strings.Contains(message.raw, "Subject: Quoted line") && (hasFlag(message.flags, goimap.FlagSeen) || !hasFlag(message.flags, goimap.FlagFlagged)) {
			t.Fatalf("Quoted line flags = %v", message.flags)
		}
	}
	if old := f.serverMessagesAs(t, "sky@example.test", "other-secret", "Old/2024"); len(old) != 1 || !strings.Contains(old[0].raw, "Paid in full.") {
		t.Fatalf("Old/2024 = %+v", old)
	}

	// The moved messages are in the first account's Trash now; the one that
	// couldn't be copied stayed in its Inbox.
	where := map[int64]string{}
	rows, err := f.db.Read().QueryContext(t.Context(), `SELECT message_id, folder_id FROM message_folder_state WHERE is_deleted = 0`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		var folder string
		if err := rows.Scan(&id, &folder); err != nil {
			t.Fatal(err)
		}
		where[id] = folder
	}
	_ = rows.Close()
	for _, key := range []string{"garden", "quoted", "saved", "receipt"} {
		if where[f.ids[key]] != f.folders["trash"] {
			t.Fatalf("%s is in %q, want Trash", key, where[f.ids[key]])
		}
	}
	if where[f.ids["missing"]] != f.folders["inbox"] {
		t.Fatalf("the message that wasn't copied is in %q", where[f.ids["missing"]])
	}

	if views, err := f.h.mailTransferJobViews(context.Background(), "attacker"); err != nil || len(views) != 0 {
		t.Fatalf("another person sees %d transfers (%v)", len(views), err)
	}
	attack := attackerRequest(httptest.NewRequest(http.MethodPost, "/api/mail/transfers", strings.NewReader(form.Encode())))
	attack.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	attacked := httptest.NewRecorder()
	f.h.handleStartMailTransfer(attacked, attack)
	if all, err := f.h.mailTransfers.jobs(""); err != nil || len(all) != 1 || attacked.Header().Get("HX-Trigger") != "" {
		t.Fatalf("another person started a transfer of someone else's accounts (%d transfers, %v)", len(all), err)
	}
}

func TestMailTransferCopyLeavesTheOriginals(t *testing.T) {
	f := newMailExportFixture(t)
	target, targetInbox := f.addMailTransferTarget(t)
	form := url.Values{"folder": {f.folders["archive-2024"]}, "target:" + f.folders["archive-2024"]: {targetInbox}}
	job, err := f.h.createMailTransfer(t.Context(), "owner", f.account, target, mailTransferCopy, form)
	if err != nil {
		t.Fatal(err)
	}
	job = f.waitTransferFinished(t, job.ID)
	_, _, copied, _, _, deleted := job.totals()
	if job.State != mailJobDone || copied != 1 || deleted != 0 {
		t.Fatalf("state %s, copied %d, deleted %d", job.State, copied, deleted)
	}
	var folder string
	if err := f.db.Read().QueryRow(`SELECT folder_id FROM message_folder_state WHERE message_id = ?`, f.ids["receipt"]).Scan(&folder); err != nil || folder != f.folders["archive-2024"] {
		t.Fatalf("copied message moved to %q (%v)", folder, err)
	}
	if _, err := f.h.createMailTransfer(t.Context(), "owner", f.account, f.account, mailTransferCopy, form); err != errMailTransferSameAccount {
		t.Fatalf("transfer into the same account = %v", err)
	}
}

// Emails chosen in the message list go into another account's folder after
// the dialog names both accounts; only those emails move.
func TestMessagesMoveToAnotherAccount(t *testing.T) {
	f := newMailExportFixture(t)
	f.h.syncer = mail.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
	_, targetInbox := f.addMailTransferTarget(t)
	f.holdBackgroundSync(t)

	query := url.Values{"folder_id": {targetInbox}, "accounts": {f.account.ID}, "count": {"2"}}
	req := ownerRequest(httptest.NewRequest(http.MethodGet, "/api/messages/to-account?"+query.Encode(), nil))
	rec := httptest.NewRecorder()
	f.h.handleMessagesToAccountDialog(rec, req)
	for _, want := range []string{"Move to another account?", "2 emails will go from robin@example.test to Inbox in sky@example.test, a different account.", "Move and delete permanently", `checked name="mail-to-account-mode" value="move"`, "data-mail-to-account-confirm"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("dialog lacks %q:\n%s", want, rec.Body.String())
		}
	}

	post := func(request func(*http.Request) *http.Request, body string) *httptest.ResponseRecorder {
		req := request(httptest.NewRequest(http.MethodPost, "/api/messages/to-account", strings.NewReader(body)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		f.h.handleMessagesToAccount(rec, req)
		return rec
	}
	body := `{"targets":[{"id":"` + strconv.FormatInt(f.ids["quoted"], 10) + `"},{"id":"` + strconv.FormatInt(f.ids["saved"], 10) + `"}],"folder_id":"` + targetInbox + `","source_folder_id":"` + f.folders["inbox"] + `","mode":"move"}`
	if rec := post(attackerRequest, body); rec.Code == http.StatusOK {
		t.Fatalf("another person moved the emails: %s", rec.Body.String())
	}
	rec = post(ownerRequest, body)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"messages":2`) {
		t.Fatalf("move = %d %s", rec.Code, rec.Body.String())
	}
	jobs, err := f.h.mailTransfers.jobs("owner")
	if err != nil || len(jobs) != 1 {
		t.Fatalf("transfers = %d, %v", len(jobs), err)
	}
	job := f.waitTransferFinished(t, jobs[0].ID)
	_, total, copied, _, failed, deleted := job.totals()
	if job.State != mailJobDone || total != 2 || copied != 2 || failed != 0 || deleted != 2 {
		t.Fatalf("state %s: total %d, copied %d, failed %d, deleted %d (%s)", job.State, total, copied, failed, deleted, job.Error)
	}
	if inbox := f.serverMessagesAs(t, "sky@example.test", "other-secret", "INBOX"); len(inbox) != 3 {
		t.Fatalf("other Inbox has %d messages", len(inbox))
	}
	var garden, quoted string
	_ = f.db.Read().QueryRow(`SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, f.ids["garden"]).Scan(&garden)
	_ = f.db.Read().QueryRow(`SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, f.ids["quoted"]).Scan(&quoted)
	if garden != f.folders["inbox"] || quoted != f.folders["trash"] {
		t.Fatalf("garden in %q, quoted in %q", garden, quoted)
	}

	// Emails already in the destination account aren't moved this way.
	var targetMessage int64
	_ = f.db.Read().QueryRow(`SELECT message_id FROM message_folder_state WHERE folder_id = ?`, targetInbox).Scan(&targetMessage)
	mixed := `{"targets":[{"id":"` + strconv.FormatInt(targetMessage, 10) + `"}],"folder_id":"` + targetInbox + `","mode":"move"}`
	if rec := post(ownerRequest, mixed); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "already in sky@example.test") {
		t.Fatalf("emails already there = %d %s", rec.Code, rec.Body.String())
	}
}

// Emails moved into Local folders and deleted for good leave their account
// at once, with nothing in its Trash, and are kept whole in Local folders.
func TestMessagesMoveToLocalFoldersForGood(t *testing.T) {
	f := newMailExportFixture(t)
	f.h.syncer = mail.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
	f.holdBackgroundSync(t)
	local, err := f.db.EnsureLocalFoldersAccount(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	archive := storage.LocalFolderID(local, "archive")

	query := url.Values{"folder_id": {archive}, "accounts": {f.account.ID}, "count": {"1"}}
	req := ownerRequest(httptest.NewRequest(http.MethodGet, "/api/messages/to-account?"+query.Encode(), nil))
	rec := httptest.NewRecorder()
	f.h.handleMessagesToAccountDialog(rec, req)
	for _, want := range []string{"to Archive in Local folders", `checked name="mail-to-account-mode" value="move-delete"`, "Move and delete"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("dialog lacks %q:\n%s", want, rec.Body.String())
		}
	}

	body := `{"targets":[{"id":"` + strconv.FormatInt(f.ids["garden"], 10) + `"}],"folder_id":"` + archive + `","source_folder_id":"` + f.folders["inbox"] + `","mode":"move-delete"}`
	req = ownerRequest(httptest.NewRequest(http.MethodPost, "/api/messages/to-account", strings.NewReader(body)))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	f.h.handleMessagesToAccount(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("move = %d %s", rec.Code, rec.Body.String())
	}
	jobs, err := f.h.mailTransfers.jobs("owner")
	if err != nil || len(jobs) != 1 {
		t.Fatalf("transfers = %d, %v", len(jobs), err)
	}
	job := f.waitTransferFinished(t, jobs[0].ID)
	_, total, copied, _, failed, deleted := job.totals()
	if job.State != mailJobDone || total != 1 || copied != 1 || failed != 0 || deleted != 1 || !job.ForGood {
		t.Fatalf("state %s: total %d, copied %d, failed %d, deleted %d (%s)", job.State, total, copied, failed, deleted, job.Error)
	}
	var inTrash, kept int
	_ = f.db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE message_id = ? AND folder_id = ? AND is_deleted = 0`, f.ids["garden"], f.folders["trash"]).Scan(&inTrash)
	_ = f.db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, f.ids["garden"]).Scan(&kept)
	if inTrash != 0 || kept != 0 {
		t.Fatalf("source copy left: %d in Trash, %d shown", inTrash, kept)
	}
	var subject, rawPath string
	if err := f.db.Read().QueryRow(`SELECT m.subject, COALESCE(m.raw_path, '') FROM messages m JOIN message_folder_state s ON s.message_id = m.id WHERE s.folder_id = ?`, archive).Scan(&subject, &rawPath); err != nil || rawPath == "" {
		t.Fatalf("local copy %q raw=%q %v", subject, rawPath, err)
	}
}

// A move a rule queued to another account's folder starts a transfer that
// moves the message there, and leaves the queue empty.
func TestQueuedMailRuleMoveBecomesTransfer(t *testing.T) {
	f := newMailExportFixture(t)
	f.h.syncer = mail.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
	f.holdBackgroundSync(t)
	local, err := f.db.EnsureLocalFoldersAccount(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	archive := storage.LocalFolderID(local, "archive")
	if _, err := f.db.Write().Exec(`INSERT INTO mail_rule_transfers (user_id, message_id, source_account_id, source_folder_id, target_folder_id, for_good)
		VALUES ('owner', ?, ?, ?, ?, 1)`, f.ids["garden"], f.account.ID, f.folders["inbox"], archive); err != nil {
		t.Fatal(err)
	}
	f.h.startQueuedMailRuleTransfers(t.Context(), "owner")
	jobs, err := f.h.mailTransfers.jobs("owner")
	if err != nil || len(jobs) != 1 {
		t.Fatalf("transfers = %d, %v", len(jobs), err)
	}
	job := f.waitTransferFinished(t, jobs[0].ID)
	_, total, copied, _, failed, deleted := job.totals()
	if job.State != mailJobDone || total != 1 || copied != 1 || failed != 0 || deleted != 1 || !job.ForGood {
		t.Fatalf("state %s: total %d, copied %d, failed %d, deleted %d (%s)", job.State, total, copied, failed, deleted, job.Error)
	}
	var left, inArchive int
	_ = f.db.Read().QueryRow(`SELECT COUNT(*) FROM mail_rule_transfers`).Scan(&left)
	_ = f.db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE folder_id = ? AND is_deleted = 0`, archive).Scan(&inArchive)
	if left != 0 || inArchive != 1 {
		t.Fatalf("queue %d, in Local folders %d", left, inArchive)
	}
}

// queueMailRuleTransfer queues a message as a rule does; original is 0 to
// move it, 1 to move it for good and 2 to copy it.
func (f *mailExportFixture) queueMailRuleTransfer(t *testing.T, message, folder, target string, original int) {
	t.Helper()
	if _, err := f.db.Write().Exec(`INSERT INTO mail_rule_transfers (user_id, message_id, source_account_id, source_folder_id, target_folder_id, for_good)
		VALUES ('owner', ?, ?, ?, ?, ?)`, f.ids[message], f.account.ID, f.folders[folder], target, original); err != nil {
		t.Fatal(err)
	}
}

// startQueued starts what is queued and returns the transfers there are
// then, newest first, and whether some mail stays in the queue.
func (f *mailExportFixture) startQueued(t *testing.T) ([]*mailTransferJob, bool) {
	t.Helper()
	left, err := f.h.startQueuedMailRuleTransfers(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := f.h.mailTransfers.jobs("owner")
	if err != nil {
		t.Fatal(err)
	}
	return jobs, left
}

func (f *mailExportFixture) subjectsIn(t *testing.T, folderID string) []string {
	t.Helper()
	rows, err := f.db.Read().Query(`SELECT m.subject FROM messages m JOIN message_folder_state s ON s.message_id = m.id WHERE s.folder_id = ? AND s.is_deleted = 0 ORDER BY m.subject`, folderID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var subjects []string
	for rows.Next() {
		var subject string
		if err := rows.Scan(&subject); err != nil {
			t.Fatal(err)
		}
		subjects = append(subjects, subject)
	}
	return subjects
}

// A copy a rule queued puts the message in Local folders and leaves the
// original alone. It is found when it has left the folder it arrived in,
// as when the same rule also archives it.
func TestQueuedMailRuleCopyKeepsTheOriginal(t *testing.T) {
	f := newMailExportFixture(t)
	f.h.syncer = mail.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
	f.holdBackgroundSync(t)
	local, err := f.db.EnsureLocalFoldersAccount(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	archive := storage.LocalFolderID(local, "archive")
	f.queueMailRuleTransfer(t, "garden", "inbox", archive, 2)
	// The receipt arrived in the Inbox and is in Archive/2024 by now.
	f.queueMailRuleTransfer(t, "receipt", "inbox", archive, 2)
	jobs, left := f.startQueued(t)
	if len(jobs) != 1 || left {
		t.Fatalf("transfers = %d, left %t", len(jobs), left)
	}
	job := f.waitTransferFinished(t, jobs[0].ID)
	_, total, copied, _, failed, deleted := job.totals()
	if job.State != mailJobDone || job.Move || job.ForGood || total != 2 || copied != 2 || failed != 0 || deleted != 0 {
		t.Fatalf("state %s: move %t, total %d, copied %d, failed %d, deleted %d (%s)", job.State, job.Move, total, copied, failed, deleted, job.Error)
	}
	if subjects := f.subjectsIn(t, archive); !slices.Equal(subjects, []string{"Garden plans", "Old receipt"}) {
		t.Fatalf("in Local folders: %q", subjects)
	}
	if !slices.Contains(f.subjectsIn(t, f.folders["inbox"]), "Garden plans") || !slices.Contains(f.subjectsIn(t, f.folders["archive-2024"]), "Old receipt") {
		t.Fatal("an original is gone")
	}
}

// Transfers run side by side, so a move of a message for good starts only
// once the message's copy is made: from the queue, and from a copy that
// runs or is paused.
func TestQueuedMailRuleMoveWaitsForTheCopy(t *testing.T) {
	f := newMailExportFixture(t)
	f.h.syncer = mail.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
	_, targetInbox := f.addMailTransferTarget(t)
	f.holdBackgroundSync(t)
	local, err := f.db.EnsureLocalFoldersAccount(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	archive := storage.LocalFolderID(local, "archive")
	f.queueMailRuleTransfer(t, "quoted", "inbox", targetInbox, 1)
	f.queueMailRuleTransfer(t, "quoted", "inbox", archive, 2)
	jobs, left := f.startQueued(t)
	if len(jobs) != 1 || jobs[0].Move || !left {
		t.Fatalf("first: %d transfers, left %t", len(jobs), left)
	}
	copied := f.waitTransferFinished(t, jobs[0].ID)
	if copied.State != mailJobDone || !slices.Equal(f.subjectsIn(t, archive), []string{"Quoted line"}) {
		t.Fatalf("copy: %s (%s), in Local folders %q", copied.State, copied.Error, f.subjectsIn(t, archive))
	}

	// A paused copy that hasn't read the message yet holds the move too.
	copied.State, copied.Folders[0].LastMessageID = mailJobPaused, 0
	if err := f.h.mailTransfers.save(copied); err != nil {
		t.Fatal(err)
	}
	if jobs, left = f.startQueued(t); len(jobs) != 1 || !left {
		t.Fatalf("with the copy paused: %d transfers, left %t", len(jobs), left)
	}
	copied.State = mailJobCanceled
	if err := f.h.mailTransfers.save(copied); err != nil {
		t.Fatal(err)
	}
	if jobs, left = f.startQueued(t); len(jobs) != 2 || left {
		t.Fatalf("after the copy: %d transfers, left %t", len(jobs), left)
	}
	moving := jobs[slices.IndexFunc(jobs, func(job *mailTransferJob) bool { return job.Move })]
	moved := f.waitTransferFinished(t, moving.ID)
	if _, _, count, _, _, deleted := moved.totals(); moved.State != mailJobDone || !moved.ForGood || count != 1 || deleted != 1 {
		t.Fatalf("move: %s, copied %d, deleted %d (%s)", moved.State, count, deleted, moved.Error)
	}
	if slices.Contains(f.subjectsIn(t, f.folders["inbox"]), "Quoted line") {
		t.Fatal("the moved original is still in the Inbox")
	}
}

// addSavedMessage gives the first account another message, whose original
// Gofer has saved. Its Message-ID is one another message has, so it is
// stored under one Gofer made up, as sync stores it.
func (f *mailExportFixture) addSavedMessage(t *testing.T, key, folder, subject, raw string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), key+".eml")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	uid := 500 + len(f.ids)
	result, err := f.db.Write().Exec(`INSERT INTO messages (account_id, subject, from_email, date_sent, date_received, raw_path, internet_message_id, message_id_normalized)
		VALUES (?, ?, 'juno@example.test', '2025-03-03 10:00:00', '2025-03-03 10:00:00', ?, ?, ?)`,
		f.account.ID, subject, path, "<made-up-"+key+"@sync.gofer>", "made-up-"+key+"@sync.gofer")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := result.LastInsertId()
	f.ids[key] = id
	if _, err := f.db.Write().Exec(`INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read) VALUES (?, ?, ?, 1)`, id, f.folders[folder], uid); err != nil {
		t.Fatal(err)
	}
}

// Two different messages can have the same Message-ID. Moving both for good
// copies both: the second isn't taken for a copy of the first, which would
// delete it with no copy anywhere. A second copy of a message moved with it
// is still left out.
func TestMoveKeepsMessagesThatShareAMessageID(t *testing.T) {
	f := newMailExportFixture(t)
	f.h.syncer = mail.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
	f.holdBackgroundSync(t)
	changed := mailExportTestMessage("Garden plans", "The tomatoes go by the shed after all.")
	f.addSavedMessage(t, "changed", "inbox", "Garden plans", changed)
	f.addSavedMessage(t, "again", "inbox", "Garden plans", "Received: by mail.example.test\r\n"+changed)
	local, err := f.db.EnsureLocalFoldersAccount(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	archive := storage.LocalFolderID(local, "archive")
	f.queueMailRuleTransfer(t, "garden", "inbox", archive, 1)
	f.queueMailRuleTransfer(t, "changed", "inbox", archive, 1)
	f.queueMailRuleTransfer(t, "again", "inbox", archive, 1)
	jobs, _ := f.startQueued(t)
	job := f.waitTransferFinished(t, jobs[0].ID)
	_, _, copied, duplicates, failed, deleted := job.totals()
	bodies := f.savedBodiesIn(t, archive)
	if !slices.Equal(bodies, []string{"The tomatoes go by the fence.", "The tomatoes go by the shed after all."}) {
		t.Fatalf("in Local folders: %q; copied %d, duplicates %d, failed %d, deleted %d", bodies, copied, duplicates, failed, deleted)
	}
	if job.State != mailJobDone || copied != 2 || duplicates != 1 || deleted != 3 {
		t.Fatalf("state %s: copied %d, duplicates %d, failed %d, deleted %d", job.State, copied, duplicates, failed, deleted)
	}
}

// savedBodiesIn returns the text of the messages Gofer has saved in a
// folder, sorted.
func (f *mailExportFixture) savedBodiesIn(t *testing.T, folderID string) []string {
	t.Helper()
	rows, err := f.db.Read().Query(`SELECT COALESCE(m.raw_path, '') FROM messages m JOIN message_folder_state s ON s.message_id = m.id WHERE s.folder_id = ? AND s.is_deleted = 0`, folderID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var bodies []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			t.Fatal(err)
		}
		raw, err := message.ReadSavedMessage(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		_, body, _ := strings.Cut(string(raw), "\r\n\r\n")
		bodies = append(bodies, strings.TrimSpace(body))
	}
	slices.Sort(bodies)
	return bodies
}

// A message is compared with the ones the destination folder has under its
// Message-ID. A different one doesn't keep it from being copied, and once its
// own copy is there, under an ID Gofer made up, it isn't copied again.
func TestTransferComparesMessagesInTheFolder(t *testing.T) {
	f := newMailExportFixture(t)
	f.h.syncer = mail.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
	target, targetInbox := f.addMailTransferTarget(t)
	f.holdBackgroundSync(t)
	f.addSavedMessage(t, "changed", "inbox", "Garden plans", mailExportTestMessage("Garden plans", "The tomatoes go by the shed after all."))
	transfer := func(original, wantCopied, wantDuplicates, wantDeleted int) {
		t.Helper()
		f.queueMailRuleTransfer(t, "changed", "inbox", targetInbox, original)
		jobs, _ := f.startQueued(t)
		job := f.waitTransferFinished(t, jobs[0].ID)
		_, _, copied, duplicates, _, deleted := job.totals()
		if job.State != mailJobDone || copied != wantCopied || duplicates != wantDuplicates || deleted != wantDeleted {
			t.Fatalf("state %s (%s): copied %d, duplicates %d, deleted %d", job.State, job.Error, copied, duplicates, deleted)
		}
		var bodies []string
		for _, message := range f.serverMessagesAs(t, "sky@example.test", "other-secret", "INBOX") {
			_, body, _ := strings.Cut(message.raw, "\r\n\r\n")
			bodies = append(bodies, strings.TrimSpace(body))
		}
		if !slices.Equal(bodies, []string{"The tomatoes go by the fence.", "The tomatoes go by the shed after all."}) {
			t.Fatalf("the other Inbox has %q", bodies)
		}
	}
	transfer(2, 1, 0, 0)

	// What sync stores for the copy.
	result, err := f.db.Write().Exec(`INSERT INTO messages (account_id, subject, from_email, date_sent, internet_message_id, message_id_normalized)
		VALUES (?, 'Garden plans', 'juno@example.test', '2025-03-03 10:00:00', '<other-inbox-2@sync.gofer>', 'other-inbox-2@sync.gofer')`, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := result.LastInsertId()
	if _, err := f.db.Write().Exec(`INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read) VALUES (?, ?, 2, 1)`, id, targetInbox); err != nil {
		t.Fatal(err)
	}
	transfer(1, 0, 1, 1)
}

// Mail with no sender can't be told apart by it when it is saved, so a
// message moved to Local folders doesn't take the place of another one there
// with the same Message-ID, subject and date.
func TestMoveKeepsTheLocalMessageWithTheSameMessageID(t *testing.T) {
	f := newMailExportFixture(t)
	f.h.syncer = mail.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
	f.holdBackgroundSync(t)
	local, err := f.db.EnsureLocalFoldersAccount(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	archive := storage.LocalFolderID(local, "archive")
	house, err := (&localImportWriter{h: f.h, owner: "owner", accountID: local}).ensureFolder(t.Context(), "House")
	if err != nil {
		t.Fatal(err)
	}
	for _, move := range []struct{ key, body, folder string }{{"first", "Door code 4417.", house}, {"second", "Door code 9026.", archive}} {
		_, raw, _ := strings.Cut(mailExportTestMessage("Door code", move.body), "\r\n")
		f.addSavedMessage(t, move.key, "inbox", "Door code", raw)
		f.queueMailRuleTransfer(t, move.key, "inbox", move.folder, 1)
		jobs, _ := f.startQueued(t)
		if job := f.waitTransferFinished(t, jobs[0].ID); job.State != mailJobDone {
			t.Fatalf("state %s: %s", job.State, job.Error)
		}
	}
	if first, second := f.savedBodiesIn(t, house), f.savedBodiesIn(t, archive); !slices.Equal(first, []string{"Door code 4417."}) || !slices.Equal(second, []string{"Door code 9026."}) {
		t.Fatalf("in the two folders: %q and %q", first, second)
	}
}

// refusingImportWriter answers every upload with an error.
type refusingImportWriter struct{ err error }

func (refusingImportWriter) ensureFolder(context.Context, string) (string, error) { return "", nil }
func (w refusingImportWriter) upload(context.Context, string, mailImportMessage) error {
	return w.err
}
func (refusingImportWriter) close() {}

// Messages the other account won't keep beside another with the same ID stay
// where they are, and don't stop the ones after them however many they are.
func TestMoveLeavesMessagesTheOtherAccountDoesNotKeep(t *testing.T) {
	f := newMailExportFixture(t)
	target, targetInbox := f.addMailTransferTarget(t)
	folder := &mailTransferFolder{FolderID: f.folders["inbox"], Path: "Inbox", Target: targetInbox, TargetFolderID: targetInbox, TargetRemote: "INBOX"}
	for i := range 2 * mailImportFailureStreak {
		key := "report-" + strconv.Itoa(i)
		f.addSavedMessage(t, key, "inbox", "Nightly report", mailExportTestMessage("Nightly report", "Run "+strconv.Itoa(i)))
		folder.MessageIDs = append(folder.MessageIDs, f.ids[key])
	}
	job := &mailTransferJob{mailJobInfo: mailJobInfo{ID: newMailJobID(), Owner: "owner", State: mailJobRunning},
		SourceAccountID: f.account.ID, TargetAccountID: target.ID, Move: true, ForGood: true, Folders: []*mailTransferFolder{folder}}
	if err := f.h.transferMailFolder(t.Context(), job, folder, refusingImportWriter{mail.ErrImportKeptOther}, mailTransferUploads{}); err != nil {
		t.Fatal(err)
	}
	if folder.Failed != 2*mailImportFailureStreak || folder.Copied != 0 || folder.Deleted != 0 || len(job.PendingDelete) != 0 {
		t.Fatalf("failed %d, copied %d, deleted %d, to delete %d", folder.Failed, folder.Copied, folder.Deleted, len(job.PendingDelete))
	}
	if reason := serverText(t.Context(), job.Skipped[0].Reason); reason != mail.ErrImportKeptOther.Error() {
		t.Fatalf("reason = %q", reason)
	}
	if text := serverText(i18n.WithLocale(t.Context(), "es"), job.Skipped[0].Reason); text == job.Skipped[0].Reason {
		t.Fatal("the reason isn't translated")
	}
}
