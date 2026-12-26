package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/themebuilder"
	"github.com/cristianadrielbraun/gofer/internal/themecolors"
)

func TestEffectiveIDLEFolderStatusKeepsConfiguredModeSeparateFromFallback(t *testing.T) {
	retryAt := time.Now().Add(2 * time.Minute).UTC().Truncate(time.Second)
	effective, reason, retry := effectiveIDLEFolderStatus(true, mail.IDLEFolderRuntimeStatus{
		Reason:  "the IDLE connection was closed",
		RetryAt: retryAt,
	}, true)
	if effective || reason != "the IDLE connection was closed" || retry != retryAt.Format(time.RFC3339) {
		t.Fatalf("fallback status = effective:%v reason:%q retry:%q", effective, reason, retry)
	}

	effective, reason, retry = effectiveIDLEFolderStatus(true, mail.IDLEFolderRuntimeStatus{Healthy: true}, true)
	if !effective || reason != "" || retry != "" {
		t.Fatalf("healthy status = effective:%v reason:%q retry:%q", effective, reason, retry)
	}

	effective, _, _ = effectiveIDLEFolderStatus(false, mail.IDLEFolderRuntimeStatus{Healthy: true}, true)
	if effective {
		t.Fatal("runtime health overrode the user's polling preference")
	}
}

func TestBuildSyncSettingsUsesRemoteFolderPaths(t *testing.T) {
	ctx := auth.ContextWithUser(context.Background(), &auth.User{ID: "default"})
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().Exec(`INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().Exec(`INSERT INTO accounts (id, user_id, email_address) VALUES ('acc', 'default', 'user@example.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true, SortOrder: 1},
		{ID: "acc_sent", AccountID: "acc", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true, SortOrder: 2},
		{ID: "acc_gmail_sent", AccountID: "acc", RemoteID: "[Gmail]/Sent Mail", Name: "Sent", Role: "sent", Selectable: true, SortOrder: 3},
		{ID: "acc_drafts", AccountID: "acc", RemoteID: "[Gmail]/Drafts", Name: "Drafts", Role: "drafts", Selectable: true, SortOrder: 4},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}

	h := &Handler{db: db}
	settings := h.buildSyncSettings(ctx, []models.Account{{
		ID:               "acc",
		Name:             "User",
		Email:            "user@example.com",
		EmailSyncEnabled: true,
	}})

	if len(settings.Accounts) != 1 {
		t.Fatalf("settings.Accounts = %#v, want one account", settings.Accounts)
	}
	got := make(map[string]string)
	for _, folder := range settings.Accounts[0].Folders {
		got[folder.ID] = folder.Name
	}
	for folderID, want := range map[string]string{
		"acc_inbox":      "INBOX",
		"acc_sent":       "Sent",
		"acc_gmail_sent": "[Gmail]/Sent Mail",
		"acc_drafts":     "[Gmail]/Drafts",
	} {
		if got[folderID] != want {
			t.Fatalf("folder %s name = %q, want %q (all names: %#v)", folderID, got[folderID], want, got)
		}
	}
}

// saveUISettings sends settings as the page does and returns the status.
func saveUISettings(t *testing.T, h *Handler, settings map[string]string) int {
	t.Helper()
	body, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPatch, "/api/settings/ui", strings.NewReader(string(body)))
	w := httptest.NewRecorder()
	h.handleSaveUISettings(w, r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: "owner"})))
	return w.Code
}

// One person's settings stay under a limit, whether they come in one request
// or a few at a time, and a refused change leaves them as they were.
func TestSavingUISettingsHasALimit(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	ctx := t.Context()
	if code := saveUISettings(t, h, map[string]string{"theme": "light"}); code != http.StatusOK {
		t.Fatalf("an ordinary change = %d", code)
	}
	if code := saveUISettings(t, h, map[string]string{"theme": "dark", "note": strings.Repeat("x", storage.MaxUISettingsBytes)}); code != http.StatusRequestEntityTooLarge {
		t.Errorf("one request over the limit = %d, want %d", code, http.StatusRequestEntityTooLarge)
	}
	part := strings.Repeat("x", storage.MaxUISettingsBytes/3)
	var codes []int
	for i := range 4 {
		codes = append(codes, saveUISettings(t, h, map[string]string{"theme": "light", fmt.Sprintf("note_%d", i): part}))
	}
	if want := []int{200, 200, 413, 413}; fmt.Sprint(codes) != fmt.Sprint(want) {
		t.Errorf("filling up in four requests = %v, want %v", codes, want)
	}
	stored, err := db.GetSetting(ctx, "owner", "ui_settings")
	if err != nil || len(stored) > storage.MaxUISettingsBytes {
		t.Errorf("stored settings take %d bytes, %v", len(stored), err)
	}
	if got := db.GetUISettings(ctx, "owner")["theme"]; got != "light" {
		t.Errorf("a refused request changed the theme to %q", got)
	}
}

// The limit leaves room for a full list of Custom themes with every color
// changed, and for hundreds of folders with columns of their own.
func TestUISettingsLimitLeavesRoomForLargeRealSettings(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	colors := themecolors.Overrides{}
	for _, mode := range themecolors.Modes {
		colors[mode] = map[string]string{}
		for _, group := range themecolors.Groups {
			for _, v := range group.Variables {
				colors[mode][v.Name] = "#a1b2c3"
			}
		}
	}
	theme, ok := themebuilder.Parse(`{"mode":"dark","seed":"#16a34a","secondary":"#2563eb","tint":"primary","sidebar":"darker","depth":"flat","corners":"square"}`)
	if !ok {
		t.Fatal("the theme doesn't parse")
	}
	var themes []themebuilder.Saved
	for i := range themebuilder.MaxThemes {
		themes = append(themes, themebuilder.Saved{ID: fmt.Sprintf("theme%018d", i), Name: strings.Repeat("ß", themebuilder.MaxNameLength), Theme: theme, Colors: colors})
	}
	columns, collapsed := map[string]map[string]string{}, map[string]bool{}
	for i := range 500 {
		folder := fmt.Sprintf("acc_alex_example_com_Projects/2026/Customer %04d", i)
		columns["folder:"+folder] = map[string]string{"columns": "accountMarker,starred,flagColor,attachment,thread,from,to,subject,date", "widths": "0.8,2,0.8,0.8,0.8,1,3,3,5,2"}
		collapsed[folder] = true
	}
	columnsJSON, _ := json.Marshal(columns)
	collapsedJSON, _ := json.Marshal(collapsed)
	settings := map[string]string{themebuilder.ListKey: themebuilder.EncodeList(themes), "mail_table_place_columns": string(columnsJSON), "sidebar_folder_collapsed": string(collapsedJSON)}
	for _, style := range themecolors.Styles {
		settings[themecolors.SettingKey(style)] = colors.Encode()
	}
	if code := saveUISettings(t, h, settings); code != http.StatusOK {
		t.Fatalf("large real settings = %d", code)
	}
	saved := db.GetUISettings(t.Context(), "owner")
	if got, _ := themebuilder.ParseList(saved[themebuilder.ListKey]); len(got) != themebuilder.MaxThemes {
		t.Fatalf("%d Custom themes saved, want %d", len(got), themebuilder.MaxThemes)
	}
	// The page sends everything back with its next change.
	if code := saveUISettings(t, h, saved); code != http.StatusOK {
		t.Fatalf("sending everything back = %d", code)
	}
	if raw, err := db.GetSetting(t.Context(), "owner", "ui_settings"); err != nil || len(raw) > storage.MaxUISettingsBytes/2 {
		t.Fatalf("large real settings take %d bytes, more than half the limit (%v)", len(raw), err)
	}
}

// Showing a message's remote content takes one word, so a request to do it
// has a limit too.
func TestAllowRemoteContentHasALimit(t *testing.T) {
	h, _ := newAccountOwnershipTestHandler(t)
	post := func(body string) int {
		r := httptest.NewRequest(http.MethodPost, "/api/remote-content/7/allow", strings.NewReader(body))
		r.SetPathValue("id", "7")
		w := httptest.NewRecorder()
		h.handleAllowRemoteContent(w, r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: "owner"})))
		return w.Code
	}
	if code := post(`{"mode":"email"}`); code != http.StatusNotFound {
		t.Fatalf("a message that isn't there = %d", code)
	}
	if code := post(`{"note":"` + strings.Repeat("x", 1<<20) + `","mode":"email"}`); code != http.StatusBadRequest {
		t.Fatalf("a request of a megabyte = %d, want %d", code, http.StatusBadRequest)
	}
}
