package handler

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	goferauth "github.com/cristianadrielbraun/gofer/internal/auth"
)

func oauthPKCE() (verifier, challenge string) {
	verifier = strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestMCPOAuthFlow(t *testing.T) {
	h, db, srv := mcpTestServer(t)
	_ = db
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	getJSON := func(path string, into any) int {
		t.Helper()
		resp, err := client.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_ = json.NewDecoder(resp.Body).Decode(into)
		return resp.StatusCode
	}
	postForm := func(path string, form url.Values) (int, map[string]any) {
		t.Helper()
		resp, err := client.PostForm(srv.URL+path, form)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// A request without a token says where to get one.
	resp, _ := client.Post(srv.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource/mcp") {
		t.Fatalf("401 = %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	var resource map[string]any
	if getJSON("/.well-known/oauth-protected-resource/mcp", &resource) != 200 || resource["resource"] != "https://gofer.example/mcp" {
		t.Fatalf("resource metadata = %+v", resource)
	}
	var meta map[string]any
	if getJSON("/.well-known/oauth-authorization-server", &meta) != 200 || meta["token_endpoint"] != "https://gofer.example/oauth/token" {
		t.Fatalf("server metadata = %+v", meta)
	}

	// Register.
	reg, _ := http.Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"Claude","redirect_uris":["https://claude.example/callback"]}`))
	var registered map[string]any
	_ = json.NewDecoder(reg.Body).Decode(&registered)
	reg.Body.Close()
	clientID, _ := registered["client_id"].(string)
	if reg.StatusCode != http.StatusCreated || clientID == "" {
		t.Fatalf("register = %d %+v", reg.StatusCode, registered)
	}
	if bad, _ := http.Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["javascript:alert(1)"]}`)); bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("a script redirect registered: %d", bad.StatusCode)
	}

	verifier, challenge := oauthPKCE()
	query := url.Values{"client_id": {clientID}, "redirect_uri": {"https://claude.example/callback"}, "response_type": {"code"},
		"state": {"xyz"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "scope": {"mail.read mail.send"}, "resource": {"https://gofer.example/mcp"}}
	user, err := h.auth.GetUserByID(t.Context(), "owner")
	if err != nil || user == nil {
		t.Fatal(err)
	}
	signedIn := mcpOwnerSession(t, h, true)
	authorize := func(method string, values url.Values) *httptest.ResponseRecorder {
		var req *http.Request
		if method == http.MethodGet {
			req = httptest.NewRequest(method, "/oauth/authorize?"+values.Encode(), nil)
		} else {
			req = httptest.NewRequest(method, "/oauth/authorize", strings.NewReader(values.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req = req.WithContext(goferauth.ContextWithUser(req.Context(), user))
		req.AddCookie(signedIn)
		req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0")
		rec := httptest.NewRecorder()
		h.handleOAuthAuthorize(rec, req)
		return rec
	}

	// The consent page offers what was asked, checked.
	page := authorize(http.MethodGet, query)
	checked := func(scope string) bool {
		re := regexp.MustCompile(`<input[^>]*data-mcp-consent-scope="` + regexp.QuoteMeta(scope) + `"[^>]*>`)
		// The attribute, not a checked: style in its class.
		return regexp.MustCompile(`\schecked[\s/>]`).MatchString(re.FindString(page.Body.String()))
	}
	if page.Code != 200 || !checked("mail.read") || !checked("mail.send") || checked("accounts.manage") ||
		!strings.Contains(page.Body.String(), "/assets/js/mcp-mailboxes.js") || !mcpInputDisabled(t, page.Body.String(), "data-mcp-mailbox=") {
		t.Fatalf("consent page = %d\n%s", page.Code, page.Body.String())
	}
	// It shows where the app leads, and that no app from there was allowed
	// before: the name is the app's own choice.
	place := regexp.MustCompile(`(?s)data-mcp-consent-place.*?font-semibold[^>]*>([^<]*)<`).FindStringSubmatch(page.Body.String())
	if len(place) != 2 || place[1] != "claude.example" || !strings.Contains(page.Body.String(), "data-mcp-consent-new") {
		t.Fatalf("consent page doesn't say where the new app leads:\n%s", page.Body.String())
	}
	// A redirect it did not register is never followed.
	evil := url.Values{}
	for k, v := range query {
		evil[k] = v
	}
	evil.Set("redirect_uri", "https://evil.example/steal")
	if rec := authorize(http.MethodGet, evil); rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
		t.Fatalf("unregistered redirect = %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// The user allows only reading.
	allow := url.Values{"decision": {"allow"}, "scope": {"mail.read"}}
	for k, v := range query {
		if k != "scope" {
			allow[k] = v
		}
	}
	rec := authorize(http.MethodPost, allow)
	location, _ := url.Parse(rec.Header().Get("Location"))
	code := location.Query().Get("code")
	if rec.Code != http.StatusFound || code == "" || location.Query().Get("state") != "xyz" || location.Host != "claude.example" {
		t.Fatalf("allow = %d %q", rec.Code, rec.Header().Get("Location"))
	}

	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {"https://claude.example/callback"}, "client_id": {clientID}, "code_verifier": {strings.Repeat("w", 50)}}
	if status, out := postForm("/oauth/token", exchange); status != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier = %d %+v", status, out)
	}
	// A code is used once, even after a failed try; get another.
	rec = authorize(http.MethodPost, allow)
	location, _ = url.Parse(rec.Header().Get("Location"))
	exchange.Set("code", location.Query().Get("code"))
	exchange.Set("code_verifier", verifier)
	status, tokens := postForm("/oauth/token", exchange)
	access, _ := tokens["access_token"].(string)
	refresh, _ := tokens["refresh_token"].(string)
	if status != 200 || access == "" || refresh == "" || tokens["scope"] != "mail.read" {
		t.Fatalf("token = %d %+v", status, tokens)
	}
	if status, out := postForm("/oauth/token", exchange); status != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("code used twice = %d %+v", status, out)
	}
	// Once allowed, an app leading to the same place is no longer new,
	// even registered again; one leading elsewhere still is.
	for redirect, isNew := range map[string]bool{"https://claude.example/callback": false, "https://notes.example/callback": true} {
		again, _ := http.Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"Claude","redirect_uris":["`+redirect+`"]}`))
		var reg map[string]any
		_ = json.NewDecoder(again.Body).Decode(&reg)
		again.Body.Close()
		visit := url.Values{}
		for k, v := range query {
			visit[k] = v
		}
		visit.Set("client_id", reg["client_id"].(string))
		visit.Set("redirect_uri", redirect)
		if page := authorize(http.MethodGet, visit); page.Code != 200 || strings.Contains(page.Body.String(), "data-mcp-consent-new") != isNew {
			t.Fatalf("consent page for %s: new-app notice shown %v, want %v", redirect, !isNew, isNew)
		}
	}
	// A code that comes again revokes what it was traded for (RFC 6749
	// 4.1.2): someone else may have it.
	if _, err := db.VerifyMCPToken(t.Context(), access, time.Now()); err == nil {
		t.Fatal("the tokens of a code used twice still work")
	}
	rec = authorize(http.MethodPost, allow)
	location, _ = url.Parse(rec.Header().Get("Location"))
	exchange.Set("code", location.Query().Get("code"))
	status, tokens = postForm("/oauth/token", exchange)
	access, _ = tokens["access_token"].(string)
	refresh, _ = tokens["refresh_token"].(string)
	if status != 200 || access == "" {
		t.Fatalf("token after = %d %+v", status, tokens)
	}

	// The access token works with the scope chosen, and only it.
	session := mcpConnect(t, srv, access)
	accounts, r := mcpCall[mcpListAccountsOut](t, session, "list_accounts", nil)
	if r.IsError || len(accounts.Accounts) != 1 {
		t.Fatalf("list_accounts with OAuth = %+v %s", accounts, mcpResultText(r))
	}
	if _, r := mcpCall[map[string]any](t, session, "send_message", map[string]any{"to": []string{"a@example.net"}, "subject": "x", "body": "y"}); !r.IsError {
		t.Fatal("sent without the scope the user left out")
	}

	// Refresh turns the refresh token over. (Presenting the old one again
	// ends the grant: TestRefreshTokenUsedAgainEndsItsGrant.)
	status, renewed := postForm("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}})
	if status != 200 || renewed["refresh_token"] == refresh || renewed["access_token"] == "" {
		t.Fatalf("refresh = %d %+v", status, renewed)
	}

	// The app shows in Settings, and revoking it there signs it out.
	grants, err := db.ListOAuthGrants(t.Context(), "owner")
	if err != nil || len(grants) != 1 || grants[0].ClientName != "Claude" {
		t.Fatalf("grants = %+v %v", grants, err)
	}
	revoke := func() int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/settings/mcp/grants/"+grants[0].ID+"/revoke", nil)
		req.SetPathValue("id", grants[0].ID)
		req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0")
		req = req.WithContext(goferauth.ContextWithUser(req.Context(), user))
		rec := httptest.NewRecorder()
		h.handleRevokeMCPGrant(rec, req)
		return rec.Code
	}
	if code := revoke(); code != http.StatusOK {
		t.Fatalf("revoke the app = %d", code)
	}
	// Each time the app was allowed shows in sign-in activity, and so does
	// revoking it, once: revoking it again changes nothing.
	if code := revoke(); code != http.StatusNotFound {
		t.Fatalf("revoke the app again = %d", code)
	}
	if events := mcpAccessEvents(t, h); events[goferauth.AuthEventAIAppAllowed] != 3 || events[goferauth.AuthEventAIAppRevoked] != 1 {
		t.Fatalf("AI access events = %v", events)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer "+renewed["access_token"].(string))
	req.Header.Set("Content-Type", "application/json")
	after, _ := http.DefaultClient.Do(req)
	body, _ := io.ReadAll(after.Body)
	after.Body.Close()
	if after.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked app still works: %d %s", after.StatusCode, body)
	}
}

// An app that asks to manage accounts doesn't find that ticked: the page
// says the app asked, and leaves it to the user. A page that comes back
// with an error keeps every tick the user made.
func TestMCPOAuthLeavesAccountManagementToTheUser(t *testing.T) {
	h, db, _ := mcpTestServer(t)
	user, err := h.auth.GetUserByID(t.Context(), "owner")
	if err != nil || user == nil {
		t.Fatal(err)
	}
	signedIn := mcpOwnerSession(t, h, true)
	_, challenge := oauthPKCE()
	authorize := func(method, redirect string, change url.Values) *httptest.ResponseRecorder {
		t.Helper()
		client, err := db.RegisterOAuthClient(t.Context(), "Notes app", []string{redirect})
		if err != nil {
			t.Fatal(err)
		}
		values := url.Values{"client_id": {client.ID}, "redirect_uri": {redirect}, "response_type": {"code"},
			"state": {"abc"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}}
		for name, value := range change {
			values[name] = value
		}
		request := httptest.NewRequest(method, "/oauth/authorize?"+values.Encode(), nil)
		if method == http.MethodPost {
			request = httptest.NewRequest(method, "/oauth/authorize", strings.NewReader(values.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		request = request.WithContext(goferauth.ContextWithUser(request.Context(), user))
		request.AddCookie(signedIn)
		response := httptest.NewRecorder()
		h.handleOAuthAuthorize(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s the consent page = %d %q", method, response.Code, response.Header().Get("Location"))
		}
		return response
	}
	ticked := func(page *httptest.ResponseRecorder) string {
		var scopes []string
		for _, box := range regexp.MustCompile(`<input[^>]*data-mcp-consent-scope="([^"]+)"[^>]*>`).FindAllStringSubmatch(page.Body.String(), -1) {
			if regexp.MustCompile(`\schecked[\s/>]`).MatchString(box[0]) {
				scopes = append(scopes, box[1])
			}
		}
		return strings.Join(scopes, " ")
	}
	const website, app = "https://notes.example.com/callback", "notes.example.com:/callback"
	const accountsNote, appNote = "data-mcp-consent-accounts", "data-mcp-consent-app"

	for _, test := range []struct{ asked, ticked string }{
		{strings.Join(MCPScopes, " "), strings.Replace(strings.Join(MCPScopes, " "), MCPScopeAccounts+" ", "", 1)},
		{MCPScopeAccounts, ""},
		{MCPScopeMailRead + " " + MCPScopeMailSend, MCPScopeMailRead + " " + MCPScopeMailSend},
		{"", MCPScopeMailRead},
	} {
		page := authorize(http.MethodGet, website, url.Values{"scope": {test.asked}})
		if got := ticked(page); got != test.ticked {
			t.Errorf("an app asking for %q finds %q ticked, want %q", test.asked, got, test.ticked)
		}
		asked := strings.Contains(test.asked, MCPScopeAccounts)
		if strings.Contains(page.Body.String(), accountsNote) != asked {
			t.Errorf("an app asking for %q: the page says it asked to manage accounts %v, want %v", test.asked, !asked, asked)
		}
	}

	// No mailbox chosen: the page comes back with what the user ticked.
	chosen := url.Values{"decision": {"allow"}, "scope": {MCPScopeMailRead, MCPScopeMailSend, MCPScopeAccounts}, "mailbox_choice": {"1"}}
	if got, want := ticked(authorize(http.MethodPost, website, chosen)), strings.Join(chosen["scope"], " "); got != want {
		t.Errorf("after an error %q is ticked, want %q", got, want)
	}

	// An app's own scheme can look like a website, so the page says it
	// opens an app.
	if page := authorize(http.MethodGet, app, nil); !strings.Contains(page.Body.String(), appNote) {
		t.Error("the page doesn't say that an app's own address opens an app")
	}
	for _, redirect := range []string{website, "http://127.0.0.1:4321/callback"} {
		if page := authorize(http.MethodGet, redirect, nil); strings.Contains(page.Body.String(), appNote) {
			t.Errorf("the page says %s opens an app", redirect)
		}
	}
}

// Allowing an app takes a recent verification, as the security settings
// do. Without one, Allow gives no code and the page leads to the Security
// page's verification, which leads back to the same request.
func TestMCPOAuthAllowNeedsRecentVerification(t *testing.T) {
	h, db, _ := mcpTestServer(t)
	client, err := db.RegisterOAuthClient(t.Context(), "Notes app", []string{"https://notes.example.com/callback"})
	if err != nil {
		t.Fatal(err)
	}
	user, err := h.auth.GetUserByID(t.Context(), "owner")
	if err != nil || user == nil {
		t.Fatal(err)
	}
	_, challenge := oauthPKCE()
	query := url.Values{"client_id": {client.ID}, "redirect_uri": {"https://notes.example.com/callback"}, "response_type": {"code"},
		"state": {"abc"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "scope": {"mail.read"}}
	authorize := func(session *http.Cookie, method string, values url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if method == http.MethodGet {
			req = httptest.NewRequest(method, "/oauth/authorize?"+values.Encode(), nil)
		} else {
			req = httptest.NewRequest(method, "/oauth/authorize", strings.NewReader(values.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req = req.WithContext(goferauth.ContextWithUser(req.Context(), user))
		req.AddCookie(session)
		rec := httptest.NewRecorder()
		h.handleOAuthAuthorize(rec, req)
		return rec
	}
	allow := url.Values{"decision": {"allow"}}
	for k, v := range query {
		allow[k] = v
	}

	stale := mcpOwnerSession(t, h, false)
	rec := authorize(stale, http.MethodPost, allow)
	if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" || strings.Contains(rec.Body.String(), "data-mcp-consent-allow") {
		t.Fatalf("allow without a recent verification = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	link := regexp.MustCompile(`href="(/settings/security\?return_to=[^"]+)"[^>]*data-mcp-consent-verify-link`).FindStringSubmatch(rec.Body.String())
	if link == nil {
		t.Fatalf("no link to verify:\n%s", rec.Body.String())
	}
	verify, err := url.Parse(strings.ReplaceAll(link[1], "&amp;", "&"))
	if err != nil {
		t.Fatal(err)
	}
	back, err := url.Parse(securityVerificationReturnTo(verify.Query().Get("return_to")))
	if err != nil || back.Path != "/oauth/authorize" || back.Query().Get("client_id") != client.ID || back.Query().Get("state") != "abc" || back.Query().Get("scope") != "mail.read" {
		t.Fatalf("verification leads back to %q (%v)", back, err)
	}

	rec = authorize(mcpOwnerSession(t, h, true), http.MethodPost, allow)
	if location, _ := url.Parse(rec.Header().Get("Location")); rec.Code != http.StatusFound || location.Query().Get("code") == "" {
		t.Fatalf("allow after verifying = %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

// Registering apps and presenting codes or refresh tokens are limited for
// each address: past the limit the address is told to wait, even with a
// request that would have been fine.
func TestMCPOAuthLimitsEachAddress(t *testing.T) {
	_, _, srv := mcpTestServer(t)
	savedRegistrations, savedFailures := oauthRegistrations, oauthTokenFailures
	oauthRegistrations, oauthTokenFailures = newAdminAPIWindow(2), newAdminAPIWindow(2)
	t.Cleanup(func() { oauthRegistrations, oauthTokenFailures = savedRegistrations, savedFailures })

	register := func() *http.Response {
		t.Helper()
		resp, err := http.Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"Notes app","redirect_uris":["https://notes.example/callback"]}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	for range 2 {
		if resp := register(); resp.StatusCode != http.StatusCreated {
			t.Fatalf("register = %d", resp.StatusCode)
		}
	}
	if resp := register(); resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("third registration in a minute = %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}

	token := func(form url.Values) int {
		t.Helper()
		resp, err := http.PostForm(srv.URL+"/oauth/token", form)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	guess := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"gofer_refresh_guess"}, "client_id": {"no-such-client"}}
	for range 2 {
		if status := token(guess); status != http.StatusUnauthorized {
			t.Fatalf("guess = %d", status)
		}
	}
	if status := token(guess); status != http.StatusTooManyRequests {
		t.Fatalf("third refused try in a minute = %d", status)
	}
}

// Any app can register with any address, so a request Gofer can't answer
// shows an error page instead of sending the person to that address: a link
// to Gofer would otherwise lead straight to a page of the link's maker.
func TestMCPOAuthRequestErrorsDoNotRedirect(t *testing.T) {
	h, _, srv := mcpTestServer(t)
	reg, err := http.Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"Notes","redirect_uris":["https://notes.example/callback"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var registered map[string]any
	_ = json.NewDecoder(reg.Body).Decode(&registered)
	reg.Body.Close()
	clientID, _ := registered["client_id"].(string)
	_, challenge := oauthPKCE()
	user, err := h.auth.GetUserByID(t.Context(), "owner")
	if err != nil || user == nil {
		t.Fatal(err)
	}
	good := url.Values{"client_id": {clientID}, "redirect_uri": {"https://notes.example/callback"}, "response_type": {"code"},
		"state": {"s"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "scope": {"mail.read"}}
	for name, change := range map[string]func(url.Values){
		"response type": func(v url.Values) { v.Set("response_type", "token") },
		"no PKCE":       func(v url.Values) { v.Del("code_challenge") },
		"resource":      func(v url.Values) { v.Set("resource", "https://other.example/mcp") },
	} {
		values := url.Values{}
		for k, v := range good {
			values[k] = v
		}
		change(values)
		for _, signedIn := range []bool{false, true} {
			req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil)
			if signedIn {
				req = req.WithContext(goferauth.ContextWithUser(req.Context(), user))
			}
			rec := httptest.NewRecorder()
			h.handleOAuthAuthorize(rec, req)
			if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
				t.Errorf("%s (signed in: %t) = %d to %q, want an error page", name, signedIn, rec.Code, rec.Header().Get("Location"))
			}
		}
	}
}
