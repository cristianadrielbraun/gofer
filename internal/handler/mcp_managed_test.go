package handler

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

// A managed Gofer serves its MCP server to the people its policies give AI
// access, and each tool reads and changes the caller's own store.

const (
	managedMCPAlex = "5c1f0e7a-0000-4000-8000-000000000001"
	managedMCPSam  = "5c1f0e7a-0000-4000-8000-000000000002"
)

type managedMCPFixture struct {
	h        *Handler
	system   *storage.DB
	accounts *config.UserAccountStore
	server   *httptest.Server
	// imap is the routes' mail service, for tests of what they decide.
	imap *mail.UserIMAP
}

// newManagedMCPFixture mounts a managed Gofer's routes the way managed
// startup does, with Alex and Sam as its people and the Default policy
// giving everyone AI access.
func newManagedMCPFixture(t *testing.T) *managedMCPFixture {
	t.Helper()
	f := newManagedMCPServer(t)
	setTestPolicyValue(t, f.system, policy.AIAccess, `true`)
	return f
}

// newManagedMCPServer is newManagedMCPFixture with AI access as the
// policies leave it: off.
func newManagedMCPServer(t *testing.T) *managedMCPFixture {
	t.Helper()
	f := &managedMCPFixture{}
	var err error
	f.system, err = storage.New(filepath.Join(t.TempDir(), "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.system.Close() })
	for id, name := range map[string]string{managedMCPAlex: "alex", managedMCPSam: "sam"} {
		if _, err := f.system.Write().Exec(`INSERT INTO users (id, username, username_normalized, name, user_type) VALUES (?, ?, ?, ?, 'webmail')`, id, name, name, name); err != nil {
			t.Fatal(err)
		}
	}
	stores, err := storage.NewUserStores(f.system, storage.UserStoreOptions{MaxOpen: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := stores.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	routing, err := storage.NewAccountRouting(stores)
	if err != nil {
		t.Fatal(err)
	}
	f.accounts, err = config.NewUserAccountStore(routing, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	manager := auth.NewManager(&auth.Config{Enabled: true, Mode: auth.ModeManaged, BaseURL: "https://gofer.example"}, f.system)
	ctx, cancel := context.WithCancel(t.Context())
	syncer := mail.NewSyncOrchestrator(f.system, nil, nil, nil)
	imap, err := mail.NewUserIMAP(ctx, f.accounts, store.NewBlobStore(t.TempDir()), syncer.Events())
	if err != nil {
		t.Fatal(err)
	}
	f.imap = imap
	// New installs its database's DAV server check for the whole package;
	// put the previous one back so later tests don't use a closed database.
	previousPolicy := davServerPolicy.Load()
	t.Cleanup(func() { davServerPolicy.Store(previousPolicy) })
	f.h = New(f.system, nil, syncer, imap.Blobs(), manager, "")
	t.Cleanup(func() {
		cancel()
		imap.Wait()
		f.h.WaitUserContactBackfills()
		f.h.WaitUserDeletions()
		f.h.WaitAvatarWorkers()
	})
	mux := http.NewServeMux()
	if err := f.h.RegisterUserStorageRoutes(ctx, mux, routing, UserStorageOptions{Accounts: f.accounts, IMAP: imap}); err != nil {
		t.Fatal(err)
	}
	f.h.SetMCPDispatch(mux)
	f.server = httptest.NewServer(manager.Middleware(mux))
	t.Cleanup(f.server.Close)
	return f
}

// token makes a Gofer token for userID with every scope.
func (f *managedMCPFixture) token(t *testing.T, userID string) string {
	t.Helper()
	_, secret, err := f.system.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: userID, Name: "Assistant", Scopes: MCPScopes})
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// session opens an MCP session as userID.
func (f *managedMCPFixture) session(t *testing.T, userID string) *mcp.ClientSession {
	t.Helper()
	return mcpConnect(t, f.server, f.token(t, userID))
}

// postMCP sends a tools/list request with bearer and returns its status.
func (f *managedMCPFixture) postMCP(t *testing.T, bearer string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.server.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// asUser runs handler as userID, signed in, and returns its answer.
func (f *managedMCPFixture) asUser(userID string, handler http.HandlerFunc, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handler(rec, req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: userID})))
	return rec
}

// AI access is off in managed mode until a policy turns it on: a token is
// refused, Settings says why and makes none, and the consent page lets no
// app in. Turned on for everyone, the same token works.
func TestManagedMCPIsOffUntilAPolicyAllowsIt(t *testing.T) {
	f := newManagedMCPServer(t)
	secret := f.token(t, managedMCPAlex)
	if status := f.postMCP(t, secret); status != http.StatusUnauthorized {
		t.Fatalf("token with AI access off: status %d, want 401", status)
	}
	routed := f.h.ownedMailbox
	panel := f.asUser(managedMCPAlex, routed.handleMCPSettingsPanel, httptest.NewRequest(http.MethodGet, "/api/settings/mcp", nil))
	if panel.Code != http.StatusOK || !strings.Contains(panel.Body.String(), "Your administrator doesn&#39;t allow AI access.") || strings.Contains(panel.Body.String(), "mcp-endpoint") {
		t.Fatalf("Settings with AI access off: %d %s", panel.Code, panel.Body.String())
	}
	create := httptest.NewRequest(http.MethodPost, mcpTokensPath, strings.NewReader("name=Assistant&scope=mail.read"))
	create.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if rec := f.asUser(managedMCPAlex, routed.handleCreateMCPToken, create); rec.Code != http.StatusForbidden {
		t.Fatalf("make a token with AI access off: %d %s", rec.Code, rec.Body.String())
	}
	client, err := f.system.RegisterOAuthClient(t.Context(), "Notes app", []string{"https://notes.example/callback"})
	if err != nil {
		t.Fatal(err)
	}
	consent := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+client.ID+"&redirect_uri=https%3A%2F%2Fnotes.example%2Fcallback&code_challenge=abc&code_challenge_method=S256&state=s", nil)
	if rec := f.asUser(managedMCPAlex, routed.handleOAuthAuthorize, consent); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "so no app can be connected to your mail") {
		t.Fatalf("consent page with AI access off: %d %s", rec.Code, rec.Body.String())
	}

	setTestPolicyValue(t, f.system, policy.AIAccess, `true`)
	if status := f.postMCP(t, secret); status != http.StatusOK {
		t.Fatalf("token with AI access on: status %d, want 200", status)
	}
	panel = f.asUser(managedMCPAlex, routed.handleMCPSettingsPanel, httptest.NewRequest(http.MethodGet, "/api/settings/mcp", nil))
	if panel.Code != http.StatusOK || !strings.Contains(panel.Body.String(), "https://gofer.example/mcp") {
		t.Fatalf("Settings with AI access on: %d %s", panel.Code, panel.Body.String())
	}
}

// list_accounts reads the token's user's own store: an account Alex adds
// shows for Alex, with its shared mailbox turned off, and not for Sam.
func TestManagedMCPListsOnlyTheTokensUsersAccounts(t *testing.T) {
	f := newManagedMCPFixture(t)
	account, err := f.accounts.CreateAccount(t.Context(), managedMCPAlex, &models.CreateAccountRequest{Provider: "imap", EmailAddress: "alex@example.com", DisplayName: "Alex",
		IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com", Username: "alex", Password: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		return db.PresetSharedMailboxes(t.Context(), account.ID, map[string]bool{"support@example.com": false})
	})
	out, result := mcpCall[mcpListAccountsOut](t, f.session(t, managedMCPAlex), "list_accounts", nil)
	if result.IsError || len(out.Accounts) != 1 || out.Accounts[0].ID != account.ID || out.Accounts[0].Email != "alex@example.com" ||
		len(out.Accounts[0].SharedMailboxesOff) != 1 || out.Accounts[0].SharedMailboxesOff[0] != "support@example.com" {
		t.Fatalf("Alex's accounts = %+v (%s)", out, mcpResultText(result))
	}
	out, result = mcpCall[mcpListAccountsOut](t, f.session(t, managedMCPSam), "list_accounts", nil)
	if result.IsError || len(out.Accounts) != 0 {
		t.Fatalf("Sam's accounts = %+v (%s)", out, mcpResultText(result))
	}
}

// add_account runs the managed route: the mailbox is saved in the token's
// user's own store, never in the central database, and only that user
// sees it.
func TestManagedMCPAddAccountLandsInTheUsersStore(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	added := managedMCPAddAccount(t, alex, nil)
	listed, result := mcpCall[mcpListAccountsOut](t, alex, "list_accounts", nil)
	if result.IsError || len(listed.Accounts) != 1 || listed.Accounts[0].ID != added.Account.ID {
		t.Fatalf("Alex's accounts = %+v (%s)", listed, mcpResultText(result))
	}
	listed, result = mcpCall[mcpListAccountsOut](t, f.session(t, managedMCPSam), "list_accounts", nil)
	if result.IsError || len(listed.Accounts) != 0 {
		t.Fatalf("Sam's accounts = %+v (%s)", listed, mcpResultText(result))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		stored, err := db.GetAccounts(t.Context(), managedMCPAlex)
		if err == nil && (len(stored) != 1 || stored[0].ID != added.Account.ID) {
			t.Errorf("Alex's store holds %+v", stored)
		}
		return err
	})
	var central int
	if err := f.system.Read().QueryRow(`SELECT COUNT(*) FROM accounts`).Scan(&central); err != nil || central != 0 {
		t.Fatalf("the central database holds %d accounts, %v", central, err)
	}
}

// Two users' tool calls at once each run as their own user: each mailbox
// lands in its owner's store, and neither sees the other's.
func TestManagedMCPConcurrentCallsKeepTheirUsers(t *testing.T) {
	f := newManagedMCPFixture(t)
	users := map[string]string{managedMCPAlex: "alex@example.invalid", managedMCPSam: "sam@example.invalid"}
	sessions := map[string]*mcp.ClientSession{}
	for userID := range users {
		sessions[userID] = f.session(t, userID)
	}
	var wg sync.WaitGroup
	for userID, email := range users {
		wg.Go(func() {
			result, err := sessions[userID].CallTool(t.Context(), &mcp.CallToolParams{Name: "add_account", Arguments: map[string]any{
				"email": email, "password": "synthetic", "imap_host": "imap.example.invalid", "smtp_host": "smtp.example.invalid", "skip_test": true,
			}})
			if err != nil {
				t.Errorf("add_account for %s: %v", email, err)
			} else if result.IsError {
				t.Errorf("add_account for %s: %s", email, mcpResultText(result))
			}
		})
	}
	wg.Wait()
	for userID, email := range users {
		out, result := mcpCall[mcpListAccountsOut](t, sessions[userID], "list_accounts", nil)
		if result.IsError || len(out.Accounts) != 1 || out.Accounts[0].Email != email {
			t.Errorf("%s's accounts = %+v (%s)", email, out, mcpResultText(result))
		}
	}
}

// The From address Gofer made for a shared mailbox turns off in the user's
// own store, through the same managed route as the web app's identities
// panel.
func TestManagedMCPTurnsOffASharedMailboxIdentity(t *testing.T) {
	f := newManagedMCPFixture(t)
	ctx := t.Context()
	account, err := f.accounts.CreateAccount(ctx, managedMCPAlex, &models.CreateAccountRequest{Provider: "imap", EmailAddress: "alex@example.com", DisplayName: "Alex",
		IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com", Username: "alex", Password: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	var identityID string
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		if err := db.MergeUISettings(ctx, managedMCPAlex, map[string]string{sharedmailbox.KeyAutoIdentities: "true"}); err != nil {
			return err
		}
		if _, _, err := db.ApplySharedMailboxDiscovery(ctx, account.ID, []string{"support@example.com"}, true, time.Now()); err != nil {
			return err
		}
		identities, err := db.ListSharedMailboxIdentities(ctx, account.ID)
		if err == nil && len(identities) == 1 {
			identityID = identities[0].IdentityID
		}
		return err
	})
	if identityID == "" {
		t.Fatal("no identity was made for the shared mailbox")
	}
	out, result := mcpCall[mcpIdentitiesOut](t, f.session(t, managedMCPAlex), "set_shared_identity_enabled", map[string]any{"account_id": account.ID, "identity_id": identityID, "enabled": false})
	if result.IsError {
		t.Fatalf("set_shared_identity_enabled: %s", mcpResultText(result))
	}
	state := ""
	for _, identity := range out.Identities {
		if identity.ID == identityID {
			state = identity.State
		}
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		identities, err := db.ListSharedMailboxIdentities(ctx, account.ID)
		if err == nil && (len(identities) != 1 || identities[0].State != storage.SharedIdentityDisabled || state != storage.SharedIdentityDisabled) {
			t.Errorf("after turning it off: stored %+v, tool said %q", identities, state)
		}
		return err
	})
}

// managedMCPAddAccount adds a mailbox for the session's user through
// add_account, with args added to the call, and returns the tool's answer.
// The hosts are under .invalid, so nothing a test reaches can answer.
func managedMCPAddAccount(t *testing.T, session *mcp.ClientSession, args map[string]any) mcpAddAccountOut {
	t.Helper()
	call := map[string]any{"email": "alex@example.invalid", "name": "Alex", "password": "synthetic",
		"imap_host": "imap.example.invalid", "smtp_host": "smtp.example.invalid", "skip_test": true}
	for key, value := range args {
		call[key] = value
	}
	added, result := mcpCall[mcpAddAccountOut](t, session, "add_account", call)
	if result.IsError || added.Account.ID == "" {
		t.Fatalf("add_account = %+v (%s)", added, mcpResultText(result))
	}
	return added
}

// withoutDNS makes every name lookup fail at once until the test ends, so
// looking for an account's calendars and contacts doesn't wait on the
// network's DNS. Call it before starting the server that looks them up.
func withoutDNS(t *testing.T) {
	t.Helper()
	previous := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no DNS in this test")
	}}
	t.Cleanup(func() { net.DefaultResolver = previous })
}

// add_account with calendar on reads the new account's settings from the
// user's own store once the calendars are looked for; none are found, and
// the account is still added.
func TestManagedMCPAddAccountWithCalendarReadsTheUsersStore(t *testing.T) {
	withoutDNS(t)
	f := newManagedMCPFixture(t)
	added := managedMCPAddAccount(t, f.session(t, managedMCPAlex), map[string]any{"calendar": true})
	if len(added.Notes) != 1 || !strings.HasPrefix(added.Notes[0], "calendar: ") {
		t.Fatalf("notes = %q", added.Notes)
	}
}

// update_account starts from the account's settings in the user's own store.
func TestManagedMCPUpdateAccountReadsTheUsersStore(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	added := managedMCPAddAccount(t, alex, nil)
	out, result := mcpCall[mcpAccount](t, alex, "update_account", map[string]any{"account_id": added.Account.ID, "name": "Alex at work"})
	if result.IsError || out.Name != "Alex at work" {
		t.Fatalf("update_account = %+v (%s)", out, mcpResultText(result))
	}
}

// Turning contacts or calendars on reads the account's settings from the
// user's own store before looking for them; the servers given do not
// exist, so the tool says which service failed.
func TestManagedMCPSetAccountServicesReadsTheUsersStore(t *testing.T) {
	withoutDNS(t)
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	added := managedMCPAddAccount(t, alex, nil)
	for _, service := range [][2]string{{"contacts", "carddav_url"}, {"calendar", "caldav_url"}} {
		t.Run(service[0], func(t *testing.T) {
			_, result := mcpCall[mcpAccount](t, alex, "set_account_services", map[string]any{"account_id": added.Account.ID, service[0]: true, service[1]: "https://dav.example.invalid/"})
			if !result.IsError || !strings.HasPrefix(mcpResultText(result), service[0]+": ") {
				t.Errorf("%s on: %s", service[0], mcpResultText(result))
			}
		})
	}
}
