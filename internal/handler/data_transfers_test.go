package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// ownerExportImportTab is the owner's Export and import tab, as Settings
// swaps it in.
func ownerExportImportTab(t *testing.T, h *Handler) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/settings/export-import", nil)
	req.SetPathValue("tab", "export-import")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "settings-content")
	rec := httptest.NewRecorder()
	h.handleSettingsTab(rec, ownerRequest(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("Export and import tab = %d %q", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// ownerCall runs handler for the owner, with form sent when it's set.
func ownerCall(handler http.HandlerFunc, method, target string, form url.Values, path map[string]string) *httptest.ResponseRecorder {
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for name, value := range path {
		req.SetPathValue(name, value)
	}
	rec := httptest.NewRecorder()
	handler(rec, ownerRequest(req))
	return rec
}

// requireTurnedOff checks that a dialog shows why it's turned off, and
// nothing else.
func requireTurnedOff(t *testing.T, what string, rec *httptest.ResponseRecorder, message string) {
	t.Helper()
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `data-policy-note data-data-transfer-off="" role="alert"`) || !strings.Contains(body, escaped(message)) || strings.Contains(body, "<form") {
		t.Fatalf("%s while not allowed = %d %q", what, rec.Code, body)
	}
}

func escaped(text string) string { return strings.ReplaceAll(text, "'", "&#39;") }

const (
	mailExportOff = "Your Gofer administrator doesn't allow exporting mail."
	mailImportOff = "Your Gofer administrator doesn't allow importing mail."
	profileOff    = "Your Gofer administrator doesn't allow exporting or importing profiles."
)

// The Export and import tab turns off what the person's policies don't
// allow, says why, and leaves moving mail between accounts alone.
func TestExportImportTabTurnsOffWhatPoliciesDontAllow(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	opens := func(dialog string) string { return `data-open-data-dialog="` + dialog + `"` }
	off := func(dialog string) string { return `data-data-action-off="` + dialog + `"` }
	tab := ownerExportImportTab(t, h)
	for _, dialog := range []string{"profile-export-dialog", "profile-import-dialog", "mail-export-dialog", "mail-import-dialog", "mail-transfer-dialog"} {
		if !strings.Contains(tab, opens(dialog)) || strings.Contains(tab, off(dialog)) {
			t.Fatalf("with everything allowed, %s isn't offered: %q", dialog, tab)
		}
	}
	// What a policy turns off is said in a policy note, set apart from the
	// descriptions around it.
	note := func(dialog string) string { return `data-policy-note data-data-transfer-off-note="` + dialog + `"` }
	if strings.Contains(tab, "data-policy-note") {
		t.Fatalf("with everything allowed, the tab has a policy note: %q", tab)
	}

	setTestPolicyValue(t, db, policy.MailExport, `false`)
	tab = ownerExportImportTab(t, h)
	if strings.Contains(tab, opens("mail-export-dialog")) || !strings.Contains(tab, off("mail-export-dialog")) ||
		!strings.Contains(tab, `aria-describedby="mail-export-off"`) || !strings.Contains(tab, note("mail-export-dialog")) ||
		!strings.Contains(tab, escaped("Your Gofer administrator doesn't allow exporting mail. Finished exports can be downloaded once it's allowed again.")) {
		t.Fatalf("Export mail isn't turned off: %q", tab)
	}
	for _, dialog := range []string{"profile-export-dialog", "mail-import-dialog", "mail-transfer-dialog"} {
		if !strings.Contains(tab, opens(dialog)) {
			t.Fatalf("%s turned off with Export mail", dialog)
		}
	}

	setTestPolicyValue(t, db, policy.MailExport, `true`)
	setTestPolicyValue(t, db, policy.MailImport, `false`)
	setTestPolicyValue(t, db, policy.ProfileTransfer, `false`)
	tab = ownerExportImportTab(t, h)
	for _, dialog := range []string{"mail-import-dialog", "profile-export-dialog", "profile-import-dialog"} {
		if strings.Contains(tab, opens(dialog)) || !strings.Contains(tab, off(dialog)) {
			t.Fatalf("%s isn't turned off: %q", dialog, tab)
		}
	}
	// Both profile actions point to the one note that says why.
	if strings.Count(tab, `aria-describedby="profile-transfer-off"`) != 2 || strings.Count(tab, escaped(profileOff)) != 1 ||
		!strings.Contains(tab, `aria-describedby="mail-import-off"`) || !strings.Contains(tab, escaped(mailImportOff)) ||
		!strings.Contains(tab, note("mail-import-dialog")) || !strings.Contains(tab, note("profile")) || strings.Count(tab, "data-policy-note") != 2 {
		t.Fatalf("the tab doesn't say why: %q", tab)
	}
	if !strings.Contains(tab, opens("mail-export-dialog")) || !strings.Contains(tab, opens("mail-transfer-dialog")) {
		t.Fatalf("mail export or moving mail turned off too: %q", tab)
	}
}

// Exporting mail that isn't allowed is refused, a running export pauses
// saying why, and a finished one waits to be downloaded. Allowed again,
// it all goes on.
func TestMailExportKeepsToThePolicy(t *testing.T) {
	f := newMailExportFixture(t)
	finished, err := f.h.createMailExport(t.Context(), "owner", f.account, []string{f.folders["archive-2024"]}, false)
	if err != nil {
		t.Fatal(err)
	}
	if finished = f.waitFinished(t, finished.ID); finished.State != mailJobDone {
		t.Fatalf("export before the policy = %s (%s)", finished.State, finished.Error)
	}
	setTestPolicyValue(t, f.db, policy.MailExport, `false`)

	requireTurnedOff(t, "the Export mail dialog", ownerCall(f.h.handleMailExports, http.MethodGet, "/api/mail/exports", nil, nil), mailExportOff)
	requireTurnedOff(t, "choosing folders", ownerCall(f.h.handleNewMailExport, http.MethodGet, "/api/mail/exports/new?account="+f.account.ID, nil, nil), mailExportOff)
	start := url.Values{"account": {f.account.ID}, "folder": {f.folders["inbox"]}}
	requireTurnedOff(t, "starting an export", ownerCall(f.h.handleStartMailExport, http.MethodPost, "/api/mail/exports", start, nil), mailExportOff)
	if jobs, err := f.h.mailExports.jobs("owner"); err != nil || len(jobs) != 1 {
		t.Fatalf("an export started while not allowed: %d, %v", len(jobs), err)
	}
	if rec, _ := f.download(t, finished.ID, ownerRequest); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), mailExportOff) {
		t.Fatalf("download while not allowed = %d %q", rec.Code, rec.Body.String())
	}

	// An export already on its way pauses before its first batch.
	paused, err := f.h.createMailExport(t.Context(), "owner", f.account, []string{f.folders["inbox"]}, false)
	if err != nil {
		t.Fatal(err)
	}
	notAllowed := "Paused because your Gofer administrator doesn't allow exporting mail. Continue once it's allowed again."
	if paused = f.waitFinished(t, paused.ID); paused.State != mailJobPaused || paused.Error != notAllowed || paused.written() != 0 {
		t.Fatalf("export while not allowed = %s, %q, %d written", paused.State, paused.Error, paused.written())
	}
	if got := i18n.Stored(i18n.WithLocale(context.Background(), "es"), "jobs.", paused.Error); got != "En pausa porque tu administrador de Gofer no permite exportar correo. Continúa cuando se vuelva a permitir." {
		t.Fatalf("the reason in Spanish = %q", got)
	}
	list := ownerCall(f.h.handleResumeMailExport, http.MethodPost, "/api/mail/exports/"+paused.ID+"/resume", nil, map[string]string{"id": paused.ID})
	if body := list.Body.String(); list.Code != http.StatusOK || strings.Contains(body, "/resume") || strings.Contains(body, "data-mail-export-download") ||
		!strings.Contains(body, `data-mail-export-state="paused"`) || !strings.Contains(body, escaped(notAllowed)) {
		t.Fatalf("continuing while not allowed = %d %q", list.Code, body)
	}
	if job, err := f.h.mailExports.load(paused.ID); err != nil || job.State != mailJobPaused || f.h.mailExports.isRunning(paused.ID) {
		t.Fatalf("the export continued while not allowed: %v", err)
	}

	setTestPolicyValue(t, f.db, policy.MailExport, `true`)
	if body := ownerCall(f.h.handleMailExportJobs, http.MethodGet, "/api/mail/exports/jobs", nil, nil).Body.String(); !strings.Contains(body, "/resume") || !strings.Contains(body, "data-mail-export-download") {
		t.Fatalf("allowed again, the list = %q", body)
	}
	ownerCall(f.h.handleResumeMailExport, http.MethodPost, "/api/mail/exports/"+paused.ID+"/resume", nil, map[string]string{"id": paused.ID})
	if paused = f.waitFinished(t, paused.ID); paused.State != mailJobDone || paused.Error != "" {
		t.Fatalf("allowed again, the export = %s (%s)", paused.State, paused.Error)
	}
	if rec, files := f.download(t, finished.ID, ownerRequest); rec.Code != http.StatusOK || files["Archive/2024.mbox"] == "" {
		t.Fatalf("allowed again, the download = %d", rec.Code)
	}
}

// partsMbox is an mbox of count messages, each with its own Message-ID.
func partsMbox(count int) string {
	var mbox strings.Builder
	for i := 1; i <= count; i++ {
		fmt.Fprintf(&mbox, "From juno@example.test Mon Mar  3 10:00:00 2025\nSubject: Part %d\nMessage-ID: <part-%d@example.test>\n\nBody\n\n", i, i)
	}
	return mbox.String()
}

// Importing mail that isn't allowed is refused, from the upload on, and an
// import already on its way pauses before it signs in. Allowed again, it
// goes on.
func TestMailImportKeepsToThePolicy(t *testing.T) {
	f := newMailExportFixture(t)
	review, err := f.h.saveMailImportUpload("owner", mailImportUploadReader(t, mailImportUploadFile{"Parts.mbox", []byte(partsMbox(3))}))
	if err != nil {
		t.Fatal(err)
	}
	setTestPolicyValue(t, f.db, policy.MailImport, `false`)

	requireTurnedOff(t, "the Import mail dialog", ownerCall(f.h.handleMailImports, http.MethodGet, "/api/mail/imports", nil, nil), mailImportOff)
	var upload bytes.Buffer
	writer := multipart.NewWriter(&upload)
	part, _ := writer.CreateFormFile("files", "More.mbox")
	_, _ = part.Write([]byte(partsMbox(2)))
	_ = writer.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/mail/imports", &upload)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	f.h.handleUploadMailImport(rec, ownerRequest(req))
	requireTurnedOff(t, "uploading", rec, mailImportOff)
	if jobs, err := f.h.mailImports.jobs("owner"); err != nil || len(jobs) != 1 {
		t.Fatalf("an upload was kept while not allowed: %d, %v", len(jobs), err)
	}
	path := map[string]string{"id": review.ID}
	requireTurnedOff(t, "reviewing an upload", ownerCall(f.h.handleReviewMailImport, http.MethodGet, "/api/mail/imports/"+review.ID+"/review", nil, path), mailImportOff)
	start := url.Values{"account": {f.account.ID}}
	requireTurnedOff(t, "starting an import", ownerCall(f.h.handleStartMailImport, http.MethodPost, "/api/mail/imports/"+review.ID+"/start", start, path), mailImportOff)
	if job, err := f.h.mailImports.load(review.ID); err != nil || job.State != mailJobReview {
		t.Fatalf("an import started while not allowed: %v", err)
	}
	if body := ownerCall(f.h.handleMailImportJobs, http.MethodGet, "/api/mail/imports/jobs", nil, nil).Body.String(); strings.Contains(body, "/review") {
		t.Fatalf("the list offers to review an upload while not allowed: %q", body)
	}

	// An import on its way pauses before it signs in to the account.
	source := review.Sources[0]
	source.Target, source.TargetFolderID, source.TargetRemote, source.TargetName = f.folders["inbox"], f.folders["inbox"], "INBOX", "Inbox"
	review.AccountID, review.AccountEmail, review.Provider, review.State = f.account.ID, f.account.Email, "imap", mailJobRunning
	if err := f.h.mailImports.save(review); err != nil {
		t.Fatal(err)
	}
	f.h.runMailImport(t.Context(), review)
	notAllowed := "Paused because your Gofer administrator doesn't allow importing mail. Continue once it's allowed again."
	job, err := f.h.mailImports.load(review.ID)
	if _, _, imported, _, _ := job.totals(); err != nil || job.State != mailJobPaused || job.Error != notAllowed || imported != 0 {
		t.Fatalf("import while not allowed = %s, %q, %d imported, %v", job.State, job.Error, imported, err)
	}
	list := ownerCall(f.h.handleResumeMailImport, http.MethodPost, "/api/mail/imports/"+review.ID+"/resume", nil, path)
	if body := list.Body.String(); list.Code != http.StatusOK || strings.Contains(body, "/resume") || !strings.Contains(body, escaped(notAllowed)) {
		t.Fatalf("continuing while not allowed = %d %q", list.Code, body)
	}
	if job, err := f.h.mailImports.load(review.ID); err != nil || job.State != mailJobPaused {
		t.Fatalf("the import continued while not allowed: %v", err)
	}

	setTestPolicyValue(t, f.db, policy.MailImport, `true`)
	ownerCall(f.h.handleResumeMailImport, http.MethodPost, "/api/mail/imports/"+review.ID+"/resume", nil, path)
	job = f.waitImportFinished(t, review.ID)
	if _, _, imported, _, _ := job.totals(); job.State != mailJobDone || imported != 3 {
		t.Fatalf("allowed again, the import = %s, %d imported", job.State, imported)
	}
}

// policyChangingWriter uploads nothing, and stops allowing imports once
// it has taken some messages.
type policyChangingWriter struct {
	uploads, after int
	change         func()
}

func (w *policyChangingWriter) ensureFolder(context.Context, string) (string, error) {
	return "INBOX", nil
}

func (w *policyChangingWriter) upload(context.Context, string, mailImportMessage) error {
	if w.uploads++; w.uploads == w.after {
		w.change()
	}
	return nil
}

func (w *policyChangingWriter) close() {}

// An import a policy stops allowing partway pauses where it next saves its
// place, so it continues from there.
func TestMailImportPausesWhereItSavesOnceNotAllowed(t *testing.T) {
	f := newMailExportFixture(t)
	job, err := f.h.saveMailImportUpload("owner", mailImportUploadReader(t, mailImportUploadFile{"Parts.mbox", []byte(partsMbox(3 * mailImportSaveEvery))}))
	if err != nil {
		t.Fatal(err)
	}
	source := job.Sources[0]
	source.Target, source.TargetFolderID, source.TargetRemote, source.TargetName = f.folders["inbox"], f.folders["inbox"], "INBOX", "Inbox"
	job.AccountID, job.State = f.account.ID, mailJobRunning
	writer := &policyChangingWriter{after: 10, change: func() { setTestPolicyValue(t, f.db, policy.MailImport, `false`) }}
	err = f.h.importMailSource(t.Context(), job, source, writer)
	var off *dataTransferOffError
	if !errors.As(err, &off) || writer.uploads != mailImportSaveEvery || source.Done != mailImportSaveEvery {
		t.Fatalf("import stopped with %v after %d uploads, %d done", err, writer.uploads, source.Done)
	}
	saved, err := f.h.mailImports.load(job.ID)
	if err != nil || saved.Sources[0].Done != mailImportSaveEvery || saved.Sources[0].Offset != source.Offset {
		t.Fatalf("the place it stopped wasn't saved: %v", err)
	}
}

// Exporting or importing a profile that isn't allowed is refused.
func TestProfileTransferKeepsToThePolicy(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	source := newProfileTestHandler(t)
	seedProfileSource(t, source)
	profile := exportProfileForTest(t, source, false)
	accounts := func() int {
		t.Helper()
		var count int
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM accounts WHERE user_id = 'owner'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	before := accounts()
	setTestPolicyValue(t, db, policy.ProfileTransfer, `false`)

	if rec := ownerCall(h.handleExportProfile, http.MethodGet, "/api/profile/export", nil, nil); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), profileOff) {
		t.Fatalf("exporting while not allowed = %d %q", rec.Code, rec.Body.String())
	}
	requireTurnedOff(t, "the Import profile dialog", ownerCall(h.handleProfileImportUpload, http.MethodGet, "/api/profile/import/upload", nil, nil), profileOff)
	var upload bytes.Buffer
	writer := multipart.NewWriter(&upload)
	part, _ := writer.CreateFormFile("profile", "profile.json")
	_, _ = part.Write(profile)
	_ = writer.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/profile/import/preview", &upload)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	h.handlePreviewProfileImport(rec, ownerRequest(req))
	requireTurnedOff(t, "previewing a profile", rec, profileOff)
	importing := url.Values{"profile": {string(profile)}, "settings": {"1"}}
	requireTurnedOff(t, "importing a profile", ownerCall(h.handleImportProfile, http.MethodPost, "/api/profile/import", importing, nil), profileOff)
	if after := accounts(); after != before {
		t.Fatalf("accounts went from %d to %d while not allowed", before, after)
	}

	setTestPolicyValue(t, db, policy.ProfileTransfer, `true`)
	if rec := ownerCall(h.handleExportProfile, http.MethodGet, "/api/profile/export", nil, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"format"`) {
		t.Fatalf("allowed again, exporting = %d %q", rec.Code, rec.Body.String())
	}
	if rec := ownerCall(h.handleProfileImportUpload, http.MethodGet, "/api/profile/import/upload", nil, nil); strings.Contains(rec.Body.String(), "data-data-transfer-off") {
		t.Fatalf("allowed again, the Import profile dialog = %q", rec.Body.String())
	}
}

// With an account store for each person, the Export and import tab and
// the Accounts tab follow the person's own policies.
func TestSettingsTabsFollowEachPersonsPolicies(t *testing.T) {
	f := newUserOAuthFixture(t, nil)
	db := f.h.mailAllowlistDB()
	tab := func(owner, name string) string {
		t.Helper()
		req := f.request(owner, http.MethodGet, "/settings/"+name, "")
		req.SetPathValue("tab", name)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", "settings-content")
		rec := httptest.NewRecorder()
		f.h.auth.Middleware(http.HandlerFunc(f.h.handleSettingsTab)).ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s's %s tab = %d %q", owner, name, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	if _, err := f.h.userAccounts.CreateAccount(t.Context(), "alice", &models.CreateAccountRequest{
		Provider: providers.ProviderDAV, DisplayName: "Family calendar", Username: "alice", Password: "secret", AuthMethod: "plain", EmailSyncDisabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	allowOnlyAccountTypesFor(t, db, "alice", `["imap"]`)
	setTestPolicyValue(t, db, policy.MailImport, `false`)
	setTestPolicyValue(t, db, policy.MailMaxAccounts, `1`)
	if body := tab("alice", "export-import"); !strings.Contains(body, `data-data-action-off="mail-import-dialog"`) || strings.Contains(body, `data-data-action-off="mail-export-dialog"`) {
		t.Fatalf("alice's Export and import tab = %q", body)
	}
	if body := tab("alice", "accounts"); !strings.Contains(body, "data-account-add-full") || strings.Contains(body, `"gmail-account-dialog"]'`) ||
		!strings.Contains(body, `data-on-click='["openAddAccountWizard",""]'`) {
		t.Fatalf("alice's Accounts tab = %q", body)
	}
	// Bob has no account, and his policies leave him every type. A policy
	// of his own lets him import mail.
	if body := tab("bob", "accounts"); strings.Contains(body, "data-account-add-full") || !strings.Contains(body, `"gmail-account-dialog"]'`) {
		t.Fatalf("bob's Accounts tab = %q", body)
	}
	inTestPolicyTx(t, db, func(ctx context.Context, tx *sql.Tx) error {
		created, err := policy.Create(ctx, tx, policy.NewPolicy{ID: "p-importers", Name: "Importers", At: time.Now()})
		if err != nil {
			return err
		}
		if _, err := policy.SetValues(ctx, tx, created.ID, created.Version, []policy.ValueChange{{Key: policy.MailImport.Key, JSON: json.RawMessage(`true`)}}, "", time.Now()); err != nil {
			return err
		}
		_, err = policy.Assign(ctx, tx, created.ID, []policy.Target{{Kind: policy.TargetUser, ID: "bob"}}, "", time.Now())
		return err
	})
	if body := tab("bob", "export-import"); strings.Contains(body, `data-data-action-off="mail-import-dialog"`) || !strings.Contains(body, `data-open-data-dialog="mail-import-dialog"`) {
		t.Fatalf("bob's Export and import tab = %q", body)
	}
	if err := f.h.checkDataTransfer(t.Context(), "bob", policy.MailImport); err != nil {
		t.Fatalf("bob may not import: %v", err)
	}
	var off *dataTransferOffError
	if err := f.h.checkDataTransfer(t.Context(), "alice", policy.MailImport); !errors.As(err, &off) {
		t.Fatalf("alice may import: %v", err)
	}
}
