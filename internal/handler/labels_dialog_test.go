package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestLabelsDialogMarksLabelsOnAllSomeOrNoneOfTheEmails(t *testing.T) {
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, providers.ProviderIMAP); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	var ids []int64
	for i, subject := range []string{"Bake sale", "Choir rehearsal"} {
		messageID := "<notice-" + strconv.Itoa(i) + "@example.com>"
		if err := db.UpsertSyncMessages(ctx, []storage.SyncMessage{{
			AccountID: "acc", FolderID: "acc_inbox", RemoteUID: uint32(i + 1), MessageID: messageID,
			Subject: subject, FromEmail: "village@example.com", DateSent: time.Now(), IsRead: true,
			IsStarred: i == 0, KeywordSnapshot: []string{"$MailFlagBit2"},
		}}); err != nil {
			t.Fatalf("UpsertSyncMessages() error = %v", err)
		}
		id, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", messageID)
		if err != nil || id == 0 {
			t.Fatalf("message id = %d, %v", id, err)
		}
		ids = append(ids, id)
	}
	label := func(id int64, name string) {
		t.Helper()
		if _, err := db.AddMessageLabel(ctx, id, "acc", storage.LabelInput{AccountID: "acc", Name: name, ProviderType: storage.LabelProviderLocal}); err != nil {
			t.Fatalf("AddMessageLabel(%s) error = %v", name, err)
		}
	}
	label(ids[0], "Village")
	label(ids[1], "Village")
	label(ids[0], "Volunteering")
	label(ids[0], "Garden")
	label(ids[1], "Blue")
	if err := db.RemoveMessageLabel(ctx, ids[0], "acc", "Garden"); err != nil {
		t.Fatalf("RemoveMessageLabel() error = %v", err)
	}

	h := &Handler{db: db, syncer: mail.NewSyncOrchestrator(db, nil, nil, nil)}
	body := `{"targets":[{"id":"` + strconv.FormatInt(ids[0], 10) + `"},{"id":"` + strconv.FormatInt(ids[1], 10) + `"}],"folder_id":"acc_inbox"}`
	req := httptest.NewRequest(http.MethodPost, "/mail/labels-dialog", strings.NewReader(body))
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "default"}))
	rec := httptest.NewRecorder()

	h.handleLabelsDialog(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	html := rec.Body.String()
	for name, want := range map[string]string{"Village": "all", "Volunteering": "some", "Garden": "none"} {
		row := regexp.MustCompile(`data-mail-label-option="` + name + `"[\s\S]*?data-state="([a-z]+)"`).FindStringSubmatch(html)
		if row == nil {
			t.Fatalf("label %q missing from the dialog", name)
		}
		if row[1] != want {
			t.Fatalf("label %q state = %q, want %q", name, row[1], want)
		}
	}
	if row := regexp.MustCompile(`data-mail-flag-color-option="blue"[\s\S]*?data-state="([a-z]+)"`).FindStringSubmatch(html); len(row) != 2 || row[1] != "some" {
		t.Fatalf("managed Blue should be mixed: %v", row)
	}
	if row := regexp.MustCompile(`data-mail-label-option="Blue"[\s\S]*?data-state="([a-z]+)"`).FindStringSubmatch(html); len(row) != 2 || row[1] != "some" {
		t.Fatalf("ordinary Blue should be independent: %v", row)
	}
	flagRequest := func(path string, handler http.HandlerFunc) {
		t.Helper()
		payload := `{"flag_color":"blue","targets":[{"id":"` + strconv.FormatInt(ids[1], 10) + `","folder_id":"acc_inbox"}]}`
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(payload))
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "default"}))
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", path, rec.Code, rec.Body.String())
		}
	}
	flagRequest("/api/messages/label", h.handleLabelMessages)
	info, err := db.GetMessageMutationInfoInFolder(ctx, ids[1], "acc_inbox")
	if err != nil || info.FlagColor != keywords.FlagColorBlue || !info.IsStarred {
		t.Fatalf("setting Blue = %+v (%v)", info, err)
	}
	flagRequest("/api/messages/unlabel", h.handleUnlabelMessages)
	info, err = db.GetMessageMutationInfoInFolder(ctx, ids[1], "acc_inbox")
	if err != nil || info.FlagColor != 0 || !info.IsStarred {
		t.Fatalf("removing Blue = %+v (%v)", info, err)
	}
	labels, err := db.GetMessageLabels(ctx, []int64{ids[1]})
	if err != nil || len(labels[ids[1]]) != 2 {
		t.Fatalf("managed color removed a genuine label: %v (%v)", labels, err)
	}
	if _, err := db.Write().Exec(`INSERT INTO retired_keyword_labels (id, account_id, name, provider_id)
	VALUES ('old-blue', 'acc', 'Blue', '$MailFlagBit2')`); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		route   string
		retired bool
	}{
		{"/mail/search?scope=account&scope_account_id=acc&tag=Blue", false},
		{"/mail/search?scope=account&scope_account_id=acc&tag=Blue&tag_provider_id=old-blue", true},
	} {
		req := httptest.NewRequest(http.MethodGet, test.route, nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "default"}))
		rec := httptest.NewRecorder()
		h.handleMailSearch(rec, req)
		result := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(result, `data-mail-retired-flag-label="Blue"`) != test.retired ||
			strings.Contains(result, "Choir rehearsal") == test.retired {
			t.Fatalf("%s returned %d with an incorrect label result or warning", test.route, rec.Code)
		}
	}
}

func TestLabelsDialogOffersToArchiveUnlessTheEmailsAreInArchiveOrTrash(t *testing.T) {
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, providers.ProviderIMAP); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	ids := make(map[string]string)
	for _, role := range []string{"inbox", "sent", "archive", "trash"} {
		if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "acc_" + role, AccountID: "acc", RemoteID: role, Name: role, Role: role, Selectable: true}}); err != nil {
			t.Fatalf("UpsertFolders(%s) error = %v", role, err)
		}
		messageID := "<" + role + "@example.com>"
		if err := db.UpsertSyncMessages(ctx, []storage.SyncMessage{{
			AccountID: "acc", FolderID: "acc_" + role, RemoteUID: 1, MessageID: messageID,
			Subject: "Mail in " + role, FromEmail: "village@example.com", DateSent: time.Now(), IsRead: true,
		}}); err != nil {
			t.Fatalf("UpsertSyncMessages(%s) error = %v", role, err)
		}
		id, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", messageID)
		if err != nil || id == 0 {
			t.Fatalf("message in %s = %d, %v", role, id, err)
		}
		ids[role] = strconv.FormatInt(id, 10)
	}

	h := &Handler{db: db, syncer: mail.NewSyncOrchestrator(db, nil, nil, nil)}
	for _, test := range []struct {
		roles []string
		want  bool
	}{
		{[]string{"inbox"}, true},
		{[]string{"sent"}, true},
		{[]string{"archive"}, false},
		{[]string{"trash"}, false},
		{[]string{"archive", "trash"}, false},
		{[]string{"archive", "inbox"}, true},
	} {
		var targets []string
		for _, role := range test.roles {
			targets = append(targets, `{"id":"`+ids[role]+`","folder_id":"acc_`+role+`"}`)
		}
		req := httptest.NewRequest(http.MethodPost, "/mail/labels-dialog", strings.NewReader(`{"targets":[`+strings.Join(targets, ",")+`]}`))
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "default"}))
		rec := httptest.NewRecorder()
		h.handleLabelsDialog(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%v: status = %d; body=%s", test.roles, rec.Code, rec.Body.String())
		}
		html := rec.Body.String()
		if !strings.Contains(html, `data-mail-labels-apply=""`) && !strings.Contains(html, `data-mail-labels-apply `) {
			t.Fatalf("%v: the dialog has no Apply button", test.roles)
		}
		if got := strings.Contains(html, `data-mail-labels-apply="archive"`); got != test.want {
			t.Errorf("%v: Apply and archive shown = %v, want %v", test.roles, got, test.want)
		}
	}
}

func TestLabelsDialogListsLabelsOfOtherAccountsTheEmailCanHave(t *testing.T) {
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Write().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	for _, user := range []string{"default", "sam"} {
		exec(`INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES (?, ?, ?, ?)`, user, user, user, user)
	}
	ids := make(map[string]string)
	for _, account := range []struct{ id, user, provider string }{
		{"home", "default", providers.ProviderIMAP},
		{"work", "default", providers.ProviderIMAP},
		{"gmail", "default", providers.ProviderGmail},
		{"local", "default", providers.ProviderLocal},
		{"off", "default", providers.ProviderIMAP},
		{"sams", "sam", providers.ProviderIMAP},
	} {
		exec(`INSERT INTO accounts (id, user_id, provider, email_address, email_sync_enabled) VALUES (?, ?, ?, ?, ?)`,
			account.id, account.user, account.provider, account.id+"@example.com", account.id != "off")
		if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: account.id + "_inbox", AccountID: account.id, RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true}}); err != nil {
			t.Fatalf("UpsertFolders(%s) error = %v", account.id, err)
		}
		messageID := "<" + account.id + "@example.com>"
		if err := db.UpsertSyncMessages(ctx, []storage.SyncMessage{{
			AccountID: account.id, FolderID: account.id + "_inbox", RemoteUID: 1, MessageID: messageID,
			Subject: "Mail in " + account.id, FromEmail: "village@example.com", DateSent: time.Now(), IsRead: true,
		}}); err != nil {
			t.Fatalf("UpsertSyncMessages(%s) error = %v", account.id, err)
		}
		id, err := db.GetMessageLocalIDByInternetIDInternal(ctx, account.id, messageID)
		if err != nil || id == 0 {
			t.Fatalf("message in %s = %d, %v", account.id, id, err)
		}
		ids[account.id] = strconv.FormatInt(id, 10)
	}
	label := func(account, provider, name, keyword string) {
		t.Helper()
		id, _ := strconv.ParseInt(ids[account], 10, 64)
		if _, err := db.AddMessageLabel(ctx, id, account, storage.LabelInput{AccountID: account, Name: name, ProviderID: keyword, ProviderType: provider}); err != nil {
			t.Fatalf("AddMessageLabel(%s, %s) error = %v", account, name, err)
		}
	}
	label("home", storage.LabelProviderKeyword, "projects", "projects")
	label("home", storage.LabelProviderKeyword, "To Do", "$label4")
	label("work", storage.LabelProviderKeyword, "Projects", "Projects")
	label("work", storage.LabelProviderKeyword, "Invoices", "Invoices")
	label("gmail", storage.LabelProviderGmail, "Family trip", "Label_1")
	label("gmail", storage.LabelProviderGmail, "Travel", "Label_2")
	label("off", storage.LabelProviderKeyword, "Forgotten", "Forgotten")
	label("sams", storage.LabelProviderKeyword, "Private", "Private")

	h := &Handler{db: db, syncer: mail.NewSyncOrchestrator(db, nil, nil, nil)}
	for _, test := range []struct {
		name   string
		emails []string
		want   string
	}{
		{"home", []string{"home"}, "Invoices=none projects=all To Do=all Travel=none"},
		{"work keeps its own spelling", []string{"work"}, "Invoices=all Projects=all To Do=none Travel=none"},
		{"Gmail takes any name", []string{"gmail"}, "Family trip=all Invoices=none projects=none To Do=none Travel=all"},
		{"Gmail and IMAP together", []string{"gmail", "work"}, "Family trip=some Invoices=some Projects=some To Do=none Travel=some"},
		{"Local folders", []string{"local"}, "Family trip=none Invoices=none projects=none To Do=none Travel=none"},
	} {
		var targets []string
		for _, account := range test.emails {
			targets = append(targets, `{"id":"`+ids[account]+`","folder_id":"`+account+`_inbox"}`)
		}
		req := httptest.NewRequest(http.MethodPost, "/mail/labels-dialog", strings.NewReader(`{"targets":[`+strings.Join(targets, ",")+`]}`))
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "default"}))
		rec := httptest.NewRecorder()
		h.handleLabelsDialog(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d; body=%s", test.name, rec.Code, rec.Body.String())
		}
		var got []string
		for _, row := range regexp.MustCompile(`data-mail-label-option="([^"]+)"[\s\S]*?data-state="([a-z]+)"`).FindAllStringSubmatch(rec.Body.String(), -1) {
			got = append(got, row[1]+"="+row[2])
		}
		if strings.Join(got, " ") != test.want {
			t.Errorf("%s: labels = %q, want %q", test.name, strings.Join(got, " "), test.want)
		}
	}
}
