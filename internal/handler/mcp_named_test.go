package handler

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/calendar"
	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpDeleteScopes let a token delete everything these tests make, and read
// none of it.
var mcpDeleteScopes = []string{MCPScopeMailOrganize, MCPScopeMailSend, MCPScopeSettings, MCPScopeAccounts, MCPScopeContactsManage}

type mcpCaller func(tool string, args map[string]any) (map[string]any, bool, string)

// mcpWith is args with name set to value.
func mcpWith(args map[string]any, name string, value any) map[string]any {
	changed := maps.Clone(args)
	changed[name] = value
	return changed
}

func mcpWithout(args map[string]any, name string) map[string]any {
	changed := maps.Clone(args)
	delete(changed, name)
	return changed
}

func mcpAddAccount(t *testing.T, db *storage.DB, id, provider, address string) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO accounts (id, user_id, provider, email_address, display_name, smtp_host, smtp_port, username, sort_order) VALUES (?, 'owner', ?, ?, ?, '127.0.0.1', 1, ?, 9)`,
		id, provider, address, id, address); err != nil {
		t.Fatal(err)
	}
}

func mcpAddLabels(t *testing.T, db *storage.DB, accountID string, names ...string) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for _, name := range names {
		if err := db.UpsertLabels(t.Context(), []storage.LabelInput{{AccountID: accountID, Name: name, ProviderID: "Label " + name, ProviderType: storage.LabelProviderGmail}}); err != nil {
			t.Fatal(err)
		}
		var id string
		if err := db.Read().QueryRowContext(t.Context(), `SELECT id FROM labels WHERE account_id = ? AND name = ?`, accountID, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[name] = id
	}
	return ids
}

// mcpAnswerFor signs account in with OAuth and answers its provider's API with
// "done".
func mcpAnswerFor(t *testing.T, h *Handler, db *storage.DB, accountID, provider, scopes string, baseURL *string) {
	t.Helper()
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET provider_account_id = 'subject' WHERE id = ?`, accountID); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, accountID, provider, "subject", "token", "refresh", "Bearer", &expires, scopes); err != nil {
		t.Fatal(err)
	}
	h.mailboxAuth = manager
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	previous := *baseURL
	*baseURL = api.URL
	t.Cleanup(func() { *baseURL = previous; api.Close() })
}

// mcpNamedSession is mcpWriteSession with Local folders holding a folder in a
// folder, and a Gmail account.
func mcpNamedSession(t *testing.T, scopes ...string) (*Handler, *storage.DB, mcpCaller) {
	t.Helper()
	h, db, _, call := mcpWriteSession(t, scopes...)
	if err := db.CreateLocalFoldersAccount(t.Context(), "owner", "local"); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
		{ID: "local-receipts", AccountID: "local", RemoteID: "Receipts", Name: "Receipts", Role: "custom", Selectable: true},
		{ID: "local-old", AccountID: "local", RemoteID: "Receipts/Old", ParentID: "local-receipts", Name: "Old", Role: "custom", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	mcpAddAccount(t, db, "google", providers.ProviderGmail, "me@gmail.example")
	mcpAnswerFor(t, h, db, "google", providers.OAuthGoogle, "https://mail.google.com/", &gmailAPIBaseURL)
	return h, db, call
}

func mcpSaveDraft(t *testing.T, db *storage.DB, folderID, internetID, subject string) {
	t.Helper()
	if _, err := db.SaveDraftMessage(t.Context(), storage.DraftMessageInput{AccountID: "victim-account", FolderID: folderID, InternetMessageID: internetID, FromEmail: "owner@example.com", Subject: subject, Snippet: "See you."}); err != nil {
		t.Fatal(err)
	}
}

// mcpNamedState is everything the tools that delete may change.
func mcpNamedState(t *testing.T, db *storage.DB) string {
	t.Helper()
	var out strings.Builder
	for _, query := range []string{
		`SELECT id || ' ' || name || ' ' || COALESCE(parent_id, '') || ' ' || COALESCE(discovery_state, '') FROM folders ORDER BY 1`,
		`SELECT message_id || ' ' || folder_id || ' ' || is_deleted FROM message_folder_state ORDER BY 1`,
		`SELECT id || ' ' || name FROM labels ORDER BY 1`,
		`SELECT id || ' ' || name FROM signatures ORDER BY 1`,
		`SELECT id || ' ' || email FROM account_identities ORDER BY 1`,
		`SELECT id || ' ' || COALESCE(is_deleting, 0) FROM accounts ORDER BY 1`,
		`SELECT id || ' ' || is_deleted FROM contact_profiles ORDER BY 1`,
		`SELECT id || ' ' || summary || ' ' || is_deleted FROM calendar_events ORDER BY 1`,
		`SELECT kind || ' ' || COUNT(*) FROM message_mutations GROUP BY kind ORDER BY 1`,
	} {
		rows, err := db.Read().QueryContext(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			out.WriteString(line + "\n")
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
	return out.String()
}

// mcpRefused checks that a call is refused in words that have every one of
// want and, in any case, none of secret, and that it changed nothing.
func mcpRefused(t *testing.T, db *storage.DB, call mcpCaller, tool string, args map[string]any, want, secret []string) {
	t.Helper()
	before := mcpNamedState(t, db)
	_, isErr, text := call(tool, args)
	if !isErr {
		t.Fatalf("%s %v isn't refused: %s", tool, args, text)
	}
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s %v: the refusal lacks %q: %s", tool, args, w, text)
		}
	}
	for _, s := range secret {
		if strings.Contains(strings.ToLower(text), strings.ToLower(s)) {
			t.Errorf("%s %v: the refusal gives %q away: %s", tool, args, s, text)
		}
	}
	if after := mcpNamedState(t, db); after != before {
		t.Fatalf("%s %v is refused but changed something:\n%s\nwas:\n%s", tool, args, after, before)
	}
}

// mcpNamed is an argument that names something: the tool that shows it, the
// real value, the same as Gofer lets it differ, and wrong ones.
type mcpNamed struct {
	argument, lister, real, loose string
	wrong                         []string
}

func mcpNamedAs(argument, lister, real, loose string, wrong ...string) mcpNamed {
	return mcpNamed{argument, lister, real, loose, append(wrong, "Other", strings.ToUpper(real), real+"\u200b")}
}

// Case doesn't count in an address.
func mcpNamedAddress(argument, lister, real string) mcpNamed {
	return mcpNamed{argument, lister, real, " " + strings.ToUpper(real) + "\n", []string{"", "other@example.com", real + "\u200b", "Me <" + real + ">"}}
}

// mcpDeletesOnlyByName checks that tool refuses args with each of names wrong,
// missing or null, and without confirm when args has it, and that it does its
// work once they are right.
func mcpDeletesOnlyByName(t *testing.T, db *storage.DB, call mcpCaller, tool string, args map[string]any, names ...mcpNamed) {
	t.Helper()
	right, loose := maps.Clone(args), maps.Clone(args)
	var secret []string
	for _, n := range names {
		right[n.argument], loose[n.argument] = n.real, n.loose
		if n.real != "(no subject)" && n.real != "(no title)" && n.real != "(no name)" {
			secret = append(secret, n.real)
		}
	}
	for _, n := range names {
		for _, wrong := range n.wrong {
			mcpRefused(t, db, call, tool, mcpWith(right, n.argument, wrong), []string{"nothing was changed: " + n.argument + " isn't ", n.lister}, secret)
		}
		mcpRefused(t, db, call, tool, mcpWithout(right, n.argument), []string{"missing properties", `"` + n.argument + `"`}, secret)
		mcpRefused(t, db, call, tool, mcpWith(right, n.argument, nil), []string{n.argument}, secret)
	}
	if _, needed := args["confirm"]; needed {
		mcpRefused(t, db, call, tool, mcpWithout(right, "confirm"), []string{"confirm: true"}, nil)
	}
	before := mcpNamedState(t, db)
	if _, isErr, text := call(tool, loose); isErr {
		t.Fatalf("%s with the right names: %s", tool, text)
	}
	if mcpNamedState(t, db) == before {
		t.Fatalf("%s with the right names changed nothing", tool)
	}
}

// The token here may read nothing: it can still delete what it can name.
func TestMCPDeletionsNameWhatTheyDelete(t *testing.T) {
	_, db, call := mcpNamedSession(t, mcpDeleteScopes...)
	ctx := t.Context()
	mcpSaveDraft(t, db, "own-trash", "<offer@example.com>", "Old offer")
	mcpSaveDraft(t, db, "own-drafts", "<monday@example.com>", "Plan for Monday")
	mcpSaveDraft(t, db, "own-drafts", "<blank@example.com>", "")
	tags := mcpAddLabels(t, db, "google", "Invoices 2025")
	identity, err := db.SaveAccountIdentityGuarded(ctx, "owner", models.Identity{AccountID: "victim-account", Name: "Sales", Email: "sales@example.com"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := db.SaveSignature(ctx, "owner", models.Signature{Name: "Work signature", TextBody: "Ana"})
	if err != nil {
		t.Fatal(err)
	}
	mcpAddAccount(t, db, "family", "imap", "family@example.com")

	owner := mcpNamedAddress("account", "list_accounts", "owner@example.com")
	for _, tc := range []struct {
		name, tool string
		args       map[string]any
		names      []mcpNamed
	}{
		{"Trash", "empty_folder", map[string]any{"folder_id": "own-trash", "confirm": true},
			[]mcpNamed{mcpNamedAs("folder", "list_folders", "Trash", "Trash ", "", "support@example.com/Trash"), owner}},
		{"a folder in a folder, of an account without an address", "delete_folder", map[string]any{"folder_id": "local-old", "confirm": true},
			[]mcpNamed{mcpNamedAs("folder", "list_folders", "Receipts/Old", " Receipts/Old ", "", "Old", "Receipts"), mcpNamedAs("account", "list_accounts", "Local folders", "Local   folders", "")}},
		{"a draft", "discard_draft", map[string]any{"account_id": "victim-account", "draft_id": "<monday@example.com>"},
			[]mcpNamed{mcpNamedAs("subject", "read_message", "Plan for Monday", " Plan  for\r\n Monday ", "", "(no subject)"), owner}},
		{"a draft without a subject", "discard_draft", map[string]any{"account_id": "victim-account", "draft_id": "<blank@example.com>"},
			[]mcpNamed{mcpNamedAs("subject", "read_message", "(no subject)", ""), owner}},
		{"a tag", "delete_tag", map[string]any{"tag_id": tags["Invoices 2025"], "confirm": true},
			[]mcpNamed{mcpNamedAs("name", "list_tags", "Invoices 2025", "Invoices  2025", ""), mcpNamedAddress("account", "list_accounts", "me@gmail.example")}},
		{"a From address", "delete_identity", map[string]any{"account_id": "victim-account", "identity_id": identity.ID},
			[]mcpNamed{mcpNamedAddress("email", "list_identities", "sales@example.com"), owner}},
		{"a signature", "delete_signature", map[string]any{"signature_id": signature.ID},
			[]mcpNamed{mcpNamedAs("name", "list_signatures", "Work signature", "\tWork signature", "")}},
		{"an account", "remove_account", map[string]any{"account_id": "family", "confirm": true},
			[]mcpNamed{mcpNamedAddress("account", "list_accounts", "family@example.com")}},
	} {
		t.Run(tc.name, func(t *testing.T) { mcpDeletesOnlyByName(t, db, call, tc.tool, tc.args, tc.names...) })
	}
}

// What is no draft of the account, or no longer one, is refused in words.
func TestMCPDiscardDraftNeedsADraft(t *testing.T) {
	_, db, call := mcpNamedSession(t, MCPScopeMailSend)
	mcpSaveDraft(t, db, "own-drafts", "<monday@example.com>", "Plan for Monday")
	args := map[string]any{"account_id": "victim-account", "draft_id": "<monday@example.com>", "subject": "Plan for Monday", "account": "owner@example.com"}
	if _, isErr, text := call("discard_draft", args); isErr {
		t.Fatalf("discard_draft: %s", text)
	}
	for _, draftID := range []string{"", "12", "<none@example.com>", "<monday@example.com>"} {
		mcpRefused(t, db, call, "discard_draft", mcpWith(args, "draft_id", draftID), []string{"no draft with that ID"}, nil)
	}
}

// A contact without a name goes by what stands for it, which search_contacts
// shows, and of two with one name the ID says which goes.
func TestMCPDeleteContactNamesTheContact(t *testing.T) {
	_, db, call := mcpNamedSession(t, MCPScopeContactsRead, MCPScopeContactsManage)
	ctx := t.Context()
	for _, tc := range []struct {
		name    string
		contact models.Contact
		unnamed bool // a sync can save one so, the web app doesn't
		named   mcpNamed
	}{
		{"a name", models.Contact{Name: "Blake Rivera", Email: "blake@example.com"}, false, mcpNamedAs("name", "search_contacts", "Blake Rivera", " Blake  Rivera", "", "blake@example.com", "(no name)")},
		{"only an address", models.Contact{Email: "casey@example.com", Phone: "+39 055 0100"}, false, mcpNamedAs("name", "search_contacts", "casey@example.com", "casey@example.com ", "", "(no name)", "+39 055 0100")},
		// A number has no case, so its capitals aren't wrong.
		{"only a number", models.Contact{Phone: "+39 055 0101"}, false, mcpNamed{"name", "search_contacts", "+39 055 0101", "+39  055 0101", []string{"", "(no name)", "+39 055 0101\u200b"}}},
		{"only a company", models.Contact{Organization: "Example Bakery"}, false, mcpNamedAs("name", "search_contacts", "Example Bakery", "Example Bakery", "", "(no name)")},
		{"nothing", models.Contact{Name: "Blank", Notes: "Met on Friday"}, true, mcpNamedAs("name", "search_contacts", "(no name)", "", "Met on Friday")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved, err := db.SaveContact(ctx, "owner", tc.contact)
			if err != nil {
				t.Fatal(err)
			}
			if tc.unnamed {
				if _, err := db.Write().ExecContext(ctx, `UPDATE contact_profiles SET display_name = '' WHERE id = ?`, saved.ID); err != nil {
					t.Fatal(err)
				}
			} else if _, _, shown := call("read_contact", map[string]any{"contact_id": saved.ID}); !strings.Contains(shown, tc.named.real) || (tc.contact.Email != "" && !strings.Contains(shown, `"name":"`+tc.named.real+`"`)) {
				t.Fatalf("read_contact doesn't show %q: %s", tc.named.real, shown)
			}
			mcpDeletesOnlyByName(t, db, call, "delete_contact", map[string]any{"contact_id": saved.ID, "confirm": true}, tc.named)
		})
	}

	first, err := db.SaveContact(ctx, "owner", models.Contact{Name: "Sam Lee", Email: "sam@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.SaveContact(ctx, "owner", models.Contact{Name: "Sam Lee", Email: "sam@example.net"})
	if err != nil || first.ID == second.ID {
		t.Fatalf("the second Sam: %q, %v", second.ID, err)
	}
	if _, isErr, text := call("delete_contact", map[string]any{"contact_id": second.ID, "name": "Sam Lee", "confirm": true}); isErr {
		t.Fatalf("one of two: %s", text)
	}
	if left, err := db.GetContact(ctx, "owner", first.ID); err != nil || left == nil || left.IsDeleted {
		t.Fatalf("the other Sam is gone too: %+v, %v", left, err)
	}
}

// Several folders can have one name, so a folder goes by its path and account.
// Two wrong values are told at once.
func TestMCPFoldersOfOneNameAreToldApart(t *testing.T) {
	_, db, call := mcpNamedSession(t, MCPScopeMailRead, MCPScopeMailOrganize)
	localTrash := storage.LocalFolderID("local", "trash")
	args := func(folderID, folder, account string) map[string]any {
		return map[string]any{"folder_id": folderID, "folder": folder, "account": account, "confirm": true}
	}
	mcpRefused(t, db, call, "empty_folder", args("own-trash", "support@example.com/Trash", "owner@example.com"), []string{"folder isn't"}, nil)
	mcpRefused(t, db, call, "empty_folder", args("support-trash", "Trash", "owner@example.com"), []string{"folder isn't"}, []string{"support@"})
	mcpRefused(t, db, call, "empty_folder", args("own-trash", "Trash", "Local folders"), []string{"account isn't"}, []string{"owner@"})
	mcpRefused(t, db, call, "empty_folder", args(localTrash, "Trash", "owner@example.com"), []string{"account isn't"}, []string{"local folders"})
	mcpRefused(t, db, call, "empty_folder", args("own-trash", "x", "y"), []string{"folder isn't", "list_folders", "account isn't", "list_accounts"}, []string{"owner@"})
	for _, right := range []map[string]any{
		args("own-trash", "Trash", "owner@example.com"), args("support-trash", "support@example.com/Trash", "owner@example.com"), args(localTrash, "Trash", "Local folders"),
	} {
		if _, isErr, text := call("empty_folder", right); isErr {
			t.Errorf("%v: %s", right, text)
		}
	}
}

// Gofer shows Local folders and its Trash in the language of the request, and
// they are compared as the listing tools show them there.
func TestMCPFoldersAreNamedInTheRequestsLanguage(t *testing.T) {
	h, db, _ := mcpNamedSession(t, MCPScopeMailRead)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	localized := h.LocaleMiddleware(mux)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Accept-Language", "it")
		localized.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeMailRead, MCPScopeMailOrganize}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	call := func(tool string, args map[string]any) (map[string]any, bool, string) {
		t.Helper()
		out, r := mcpCall[map[string]any](t, session, tool, args)
		return out, r.IsError, mcpResultText(r)
	}
	accounts, _ := mcpCall[mcpListAccountsOut](t, session, "list_accounts", nil)
	folders, _ := mcpCall[mcpListFoldersOut](t, session, "list_folders", map[string]any{"account_id": "local"})
	trash := storage.LocalFolderID("local", "trash")
	i := slices.IndexFunc(accounts.Accounts, func(a mcpAccount) bool { return a.ID == "local" })
	j := slices.IndexFunc(folders.Folders, func(f mcpFolder) bool { return f.ID == trash })
	if i < 0 || j < 0 || accounts.Accounts[i].Name == "Local folders" || folders.Folders[j].Path == "Trash" {
		t.Fatalf("not in Italian: %+v %+v", accounts.Accounts, folders.Folders)
	}
	account, folder := accounts.Accounts[i].Name, folders.Folders[j].Path
	args := map[string]any{"folder_id": trash, "folder": "Trash", "account": "Local folders", "confirm": true}
	mcpRefused(t, db, call, "empty_folder", args, []string{"folder isn't", "account isn't"}, []string{account, folder})
	args["folder"], args["account"] = folder, account
	if _, isErr, text := call("empty_folder", args); isErr {
		t.Fatalf("by the names shown: %s", text)
	}
}

// Another person's things answer like an ID of nothing, whether the name given
// is theirs or not, so a guess learns nothing. For mailboxes a token may not
// reach, TestMCPLimitedTokenCannotTellOtherMailboxesIDsApart does the same.
func TestMCPDeletionsDontTellAnotherPersonsThingsApart(t *testing.T) {
	_, db, call := mcpNamedSession(t, mcpDeleteScopes...)
	ctx := t.Context()
	tag := mcpAddLabels(t, db, "attacker-account", "Private plans")["Private plans"]
	identity, err := db.SaveAccountIdentityGuarded(ctx, "attacker", models.Identity{AccountID: "attacker-account", Name: "Private", Email: "private@example.com"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := db.SaveSignature(ctx, "attacker", models.Signature{Name: "Private signature", TextBody: "Private"})
	if err != nil {
		t.Fatal(err)
	}
	contact, err := db.SaveContact(ctx, "attacker", models.Contact{Name: "Private contact", Email: "contact@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	var address string
	if err := db.Read().QueryRowContext(ctx, `SELECT email_address FROM accounts WHERE id = 'attacker-account'`).Scan(&address); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tool, idArgument, id string
		args                 map[string]any
		names                []string
	}{
		{"delete_folder", "folder_id", "attacker-inbox", map[string]any{"folder": "Inbox", "account": address, "confirm": true}, []string{"folder", "account"}},
		{"empty_folder", "folder_id", "attacker-inbox", map[string]any{"folder": "Inbox", "account": address, "confirm": true}, []string{"folder", "account"}},
		{"discard_draft", "account_id", "attacker-account", map[string]any{"draft_id": "<secret@example.com>", "subject": "Not yours", "account": address}, []string{"subject", "account"}},
		{"delete_tag", "tag_id", tag, map[string]any{"name": "Private plans", "account": address, "confirm": true}, []string{"name", "account"}},
		{"delete_identity", "account_id", "attacker-account", map[string]any{"identity_id": identity.ID, "email": "private@example.com", "account": address}, []string{"email", "account"}},
		{"delete_identity", "identity_id", identity.ID, map[string]any{"account_id": "victim-account", "email": "private@example.com", "account": "owner@example.com"}, []string{"email", "account"}},
		{"delete_signature", "signature_id", signature.ID, map[string]any{"name": "Private signature"}, []string{"name"}},
		{"remove_account", "account_id", "attacker-account", map[string]any{"account": address, "confirm": true}, []string{"account"}},
		{"delete_contact", "contact_id", contact.ID, map[string]any{"name": "Private contact", "confirm": true}, []string{"name"}},
	} {
		wrong := maps.Clone(tc.args)
		for _, name := range tc.names {
			wrong[name] = "x"
		}
		for _, args := range []map[string]any{tc.args, wrong} {
			_, isErr, want := call(tc.tool, mcpWith(args, tc.idArgument, "nothing"))
			if !isErr {
				t.Fatalf("%s of nothing: %s", tc.tool, want)
			}
			mcpRefused(t, db, call, tc.tool, mcpWith(args, tc.idArgument, tc.id), []string{want}, []string{"private", "isn't", address})
		}
	}
}

// Two accounts can each have a tag of one name: the account says whose goes.
func TestMCPDeleteTagNamesItsAccount(t *testing.T) {
	_, db, call := mcpNamedSession(t, MCPScopeSettings)
	mcpAddAccount(t, db, "google-work", providers.ProviderGmail, "work@gmail.example")
	mine := mcpAddLabels(t, db, "google", "Invoices")["Invoices"]
	work := mcpAddLabels(t, db, "google-work", "Invoices")["Invoices"]
	args := map[string]any{"tag_id": work, "name": "Invoices", "account": "me@gmail.example", "confirm": true}
	mcpRefused(t, db, call, "delete_tag", args, []string{"account isn't"}, []string{"work@"})
	args["tag_id"] = mine
	if _, isErr, text := call("delete_tag", args); isErr {
		t.Fatalf("by its own account: %s", text)
	}
	if state := mcpNamedState(t, db); strings.Contains(state, mine+" Invoices") || !strings.Contains(state, work+" Invoices") {
		t.Fatalf("the other account's went:\n%s", state)
	}
}

// Deleting a Gmail label deletes those nested in it, so the call names them.
func TestMCPDeleteTagNamesTheTagsNestedInIt(t *testing.T) {
	_, db, call := mcpNamedSession(t, MCPScopeSettings)
	tags := mcpAddLabels(t, db, "google", "Clients", "Clients/North", "Clients/North/2025", "Clients and friends")
	args := map[string]any{"tag_id": tags["Clients"], "name": "Clients", "account": "me@gmail.example", "confirm": true}
	refused := func(args map[string]any) {
		t.Helper()
		mcpRefused(t, db, call, "delete_tag", args, []string{"nothing was deleted: nested_tags has to give", "list_tags"}, []string{"North", "Clients"})
	}
	refused(args)
	for _, nested := range [][]string{
		{}, {""}, {"Clients/North"}, {"Clients/North", "Clients/South"}, {"North", "North/2025"}, {"clients/north", "Clients/North/2025"},
		{"Clients/North", "Clients/North"}, {"Clients/North", "Clients/North/2025", "Clients/North"}, {"Clients", "Clients/North", "Clients/North/2025"},
	} {
		refused(mcpWith(args, "nested_tags", nested))
	}
	// One made since the client looked is asked for too.
	mcpAddLabels(t, db, "google", "Clients/South")
	refused(mcpWith(args, "nested_tags", []string{"Clients/North", "Clients/North/2025"}))

	if _, isErr, text := call("delete_tag", mcpWith(args, "nested_tags", []string{" Clients/South", "Clients/North/2025", "Clients/North"})); isErr {
		t.Fatalf("with every nested tag: %s", text)
	}
	if state := mcpNamedState(t, db); strings.Contains(state, "Clients/") || !strings.Contains(state, "Clients and friends") {
		t.Fatalf("after the deletion:\n%s", state)
	}
	// With none inside there is nothing to give.
	refused(map[string]any{"tag_id": tags["Clients and friends"], "name": "Clients and friends", "account": "me@gmail.example", "confirm": true, "nested_tags": []string{"Clients/North"}})
}

// The folders inside a folder go with it, to Trash or for good, so the call
// names them either way.
func TestMCPDeleteFolderNamesTheFoldersInside(t *testing.T) {
	_, db, call := mcpNamedSession(t, MCPScopeMailRead, MCPScopeSettings)
	// A folder that can't hold mail isn't listed, so it isn't asked for. What
	// is in it is, by the path list_folders gives it.
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
		{ID: "local-group", AccountID: "local", RemoteID: "Receipts/Group", ParentID: "local-receipts", Name: "Group", Role: "custom"},
		{ID: "local-travel", AccountID: "local", RemoteID: "Receipts/Group/Travel", ParentID: "local-group", Name: "Travel", Role: "custom", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, shown := call("list_folders", map[string]any{"account_id": "local"}); !strings.Contains(shown, `"path":"Receipts/Old"`) || !strings.Contains(shown, `"path":"Travel"`) || strings.Contains(shown, "Group") {
		t.Fatalf("list_folders = %s", shown)
	}
	args := map[string]any{"folder_id": "local-receipts", "folder": "Receipts", "account": "Local folders", "confirm": true}
	refused := func(args map[string]any) {
		t.Helper()
		mcpRefused(t, db, call, "delete_folder", args, []string{"nothing was deleted: subfolders has to give", "list_folders"}, []string{"Receipts", "/Old", "Travel", "Group"})
	}
	for _, permanent := range []bool{false, true} {
		args := mcpWith(args, "permanent", permanent)
		refused(args)
		for _, subfolders := range [][]string{
			{}, {"Receipts/Old"}, {"Old", "Travel"}, {"receipts/old", "Travel"}, {"Receipts/Old", "Travel", "Receipts/Old"}, {"Receipts/Old", "Travel", "Receipts/Group"}, {"Receipts/Old", "Travel", ""},
		} {
			refused(mcpWith(args, "subfolders", subfolders))
		}
	}
	if _, isErr, text := call("delete_folder", mcpWith(args, "subfolders", []string{"Travel", "Receipts/Old"})); isErr {
		t.Fatalf("to Trash with every folder inside: %s", text)
	}
	// In Trash now, from where they go for good.
	args["folder"], args["permanent"] = "Trash/Receipts", true
	refused(args)
	if _, isErr, text := call("delete_folder", mcpWith(args, "subfolders", []string{"Trash/Receipts/Old", "Travel"})); isErr {
		t.Fatalf("for good with every folder inside: %s", text)
	}
	var left int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM folders WHERE id IN ('local-receipts', 'local-old', 'local-group', 'local-travel') AND discovery_state = 'active'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d folders left, %v", left, err)
	}
}

// A folder made between the check of the names and the deletion is on the
// route's list only, so nothing the call gives covers it.
func TestMCPSubfoldersMadeMeanwhileAreRefused(t *testing.T) {
	inside := []storage.ManagedFolder{{ID: "old", Name: "Old", Selectable: true}, {ID: "new", Name: "New", Selectable: true}, {ID: "group", Name: "Group"}}
	paths := map[string]string{"old": "Receipts/Old"}
	for _, given := range [][]string{{"Receipts/Old"}, {"Receipts/Old", ""}, {"Receipts/Old", "Receipts/New"}} {
		if err := mcpCheckSubfolders(given, inside, paths); err == nil || strings.Contains(err.Error(), "New") {
			t.Errorf("%q: %v", given, err)
		}
	}
	if err := mcpCheckSubfolders([]string{"Receipts/Old"}, slices.Delete(inside, 1, 2), paths); err != nil {
		t.Errorf("without the new one: %v", err)
	}
}

// Over IMAP nothing reaches the server until every folder is named.
func TestMCPDeleteFolderNamesTheFoldersOnTheMailServer(t *testing.T) {
	f := newMailExportFixture(t)
	ctx := t.Context()
	parent := ""
	for _, folder := range []struct{ id, remote, name string }{{"projects", "Projects", "Projects"}, {"projects-2025", "Projects/2025", "2025"}} {
		f.createServerFolder(t, folder.remote)
		if err := f.db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: folder.id, AccountID: f.account.ID, ParentID: parent, RemoteID: folder.remote, Name: folder.name, Role: "custom", Selectable: true}}); err != nil {
			t.Fatal(err)
		}
		parent = folder.id
	}
	f.h.syncer = mailpkg.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
	f.h.auth = auth.NewManager(&auth.Config{Enabled: true, BaseURL: "https://gofer.example"}, f.db)
	mux := http.NewServeMux()
	f.h.RegisterRoutes(mux)
	f.h.SetMCPDispatch(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, secret, err := f.db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeSettings}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	call := func(tool string, args map[string]any) (map[string]any, bool, string) {
		t.Helper()
		out, r := mcpCall[map[string]any](t, session, tool, args)
		return out, r.IsError, mcpResultText(r)
	}
	args := map[string]any{"folder_id": "projects", "folder": "Projects", "account": "robin@example.test", "permanent": true, "confirm": true}
	mcpRefused(t, f.db, call, "delete_folder", args, []string{"subfolders"}, []string{"2025"})
	mcpRefused(t, f.db, call, "delete_folder", mcpWith(args, "folder", "Project"), []string{"folder isn't"}, []string{"Projects"})
	if !slices.Contains(f.serverFolders(t), "Projects/2025") {
		t.Fatalf("a refused call deleted on the server: %v", f.serverFolders(t))
	}
	if _, isErr, text := call("delete_folder", mcpWith(args, "subfolders", []string{"Projects/2025"})); isErr {
		t.Fatalf("with every folder inside: %s", text)
	}
	if left := f.serverFolders(t); slices.Contains(left, "Projects") || slices.Contains(left, "Projects/2025") {
		t.Fatalf("the server still has %v", left)
	}
}

// With a store for each user, the names are read from the caller's own, and the
// route there checks what goes with a folder too.
func TestManagedMCPDeletionsNameWhatTheyDelete(t *testing.T) {
	f := newManagedMCPFixture(t)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?")
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		return db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
			{ID: "alex-projects", AccountID: mailbox.accountID, RemoteID: "Projects", Name: "Projects", Role: "custom", Selectable: true},
			{ID: "alex-garden", AccountID: mailbox.accountID, RemoteID: "Projects/Garden", ParentID: "alex-projects", Name: "Garden", Role: "custom", Selectable: true},
		})
	})
	session := f.session(t, managedMCPAlex)
	refused := func(tool string, args map[string]any, want, secret string) {
		t.Helper()
		_, r := mcpCall[mcpChangeOut](t, session, tool, args)
		if text := mcpResultText(r); !r.IsError || !strings.Contains(text, want) || strings.Contains(text, secret) {
			t.Errorf("%s %v: %v %s", tool, args, r.IsError, text)
		}
	}
	folder := map[string]any{"folder_id": "alex-projects", "folder": "Projects", "account": "me@example.org", "permanent": true, "confirm": true}
	refused("delete_folder", mcpWith(folder, "folder", "Garden"), "folder isn't", "Projects")
	refused("delete_folder", folder, "subfolders has to give", "Garden")
	draft := map[string]any{"account_id": mailbox.accountID, "draft_id": mailbox.draftID, "subject": "Notes for Friday", "account": "me@example.org"}
	refused("discard_draft", mcpWith(draft, "subject", "Notes"), "subject isn't", "Friday")
	if _, r := mcpCall[mcpChangeOut](t, session, "discard_draft", draft); r.IsError {
		t.Errorf("discard_draft by its subject: %s", mcpResultText(r))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		if draft, err := db.GetDraftProviderInfoInternal(t.Context(), mailbox.accountID, mailbox.draftID); err != nil || draft != nil {
			t.Errorf("the draft is still there: %+v, %v", draft, err)
		}
		_, err := db.ManagedFolderForUser(t.Context(), managedMCPAlex, "alex-garden")
		return err
	})
}

// delete_event names its event by the title list_events shows for its ID, one
// date of a series by its own. A wrong one never reaches the provider.
func TestMCPDeleteEventNamesTheEvent(t *testing.T) {
	for _, tc := range []struct {
		name, stored string
		recurring    bool
		series       bool
		title        mcpNamed
	}{
		{"a title", "Lunch\r\n on  Friday?", false, false, mcpNamedAs("summary", "list_events", "Lunch on Friday?", "Lunch  on Friday? ", "", "(no title)")},
		{"a character that doesn't show", "Lunch\u200b", false, false, mcpNamed{"summary", "list_events", "Lunch\u200b", "Lunch\u200b ", []string{"", "Lunch"}}},
		{"no title", "", false, false, mcpNamedAs("summary", "list_events", "(no title)", "", "(no subject)", "Untitled event")},
		{"a title of spaces", " \t", false, false, mcpNamedAs("summary", "list_events", "(no title)", " ")},
		{"one date of a series", "Original", true, false, mcpNamedAs("summary", "list_events", "Original", "Original ", "", "Original series")},
		{"a whole series", "Original", true, true, mcpNamedAs("summary", "list_events", "Original", "Original ", "", "Original series")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, reached := calendarUpdateFixture(t), 0
			if tc.recurring {
				var master calendar.RemoteEvent
				h, master = calendarSeriesFixture(t)
				// A series is deleted at the version Gofer holds for the date.
				master.ETag = `"occurrence-v1"`
				h.calendarReadSeries = func(context.Context, storage.CalendarSource, string) (calendar.RemoteEvent, error) {
					reached++
					return master, nil
				}
			}
			h.calendarDeleteEvent = func(context.Context, storage.CalendarSource, storage.CalendarEvent) error {
				reached++
				return nil
			}
			// The other event of the fixture has the same title on the same day.
			if _, err := h.db.Write().Exec(`UPDATE calendar_events SET summary = ?`, tc.stored); err != nil {
				t.Fatal(err)
			}
			session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
			call := func(tool string, args map[string]any) (map[string]any, bool, string) {
				t.Helper()
				if args["summary"] != tc.title.loose && reached != 0 {
					t.Fatalf("the provider was asked %d times by a refused call", reached)
				}
				out, r := mcpCall[map[string]any](t, session, tool, args)
				return out, r.IsError, mcpResultText(r)
			}
			args := map[string]any{"event_id": "edit-event", "confirm": true}
			if tc.series {
				args["series"] = true
			}
			mcpDeletesOnlyByName(t, h.db, call, "delete_event", args, tc.title)
			if reached == 0 {
				t.Error("the provider was never asked")
			}
			if _, err := h.db.GetCalendarEvent(t.Context(), "one", "untouched"); err != nil {
				t.Errorf("the other event of that title is gone: %v", err)
			}
		})
	}
}

// An event of another person, or of a mailbox the token may not reach, answers
// like an ID of nothing, by its title or not.
func TestMCPDeleteEventDoesntTellOthersEventsApart(t *testing.T) {
	h := mcpCalendarFixture(t)
	for _, tc := range []struct {
		eventID, title string
		mailboxes      []string
	}{
		{"two-event", "Not yours", nil},
		{"edit-event", "Original", []string{mcpOwnMailboxKey("other-account")}},
	} {
		session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage}, tc.mailboxes...)
		for _, title := range []string{tc.title, "x", ""} {
			answer := func(eventID string) string {
				_, r := mcpCall[mcpChangeOut](t, session, "delete_event", map[string]any{"event_id": eventID, "summary": title, "confirm": true})
				return fmt.Sprint(r.IsError, mcpResultText(r))
			}
			if got, want := answer(tc.eventID), answer("nothing"); got != want || !strings.Contains(got, errMCPNoEvent.Error()) {
				t.Errorf("%s by %q: %s, want the answer to an ID of nothing, %s", tc.eventID, title, got, want)
			}
		}
	}
}
