package handler

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
)

// passkeyCreationResponse is what a browser at https://gofer.example
// answers creationJSON with: a new passkey called credentialID, on a
// made-up authenticator that checked the person and attests with "none".
func passkeyCreationResponse(t *testing.T, creationJSON []byte, credentialID string) []byte {
	t.Helper()
	var options struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
			RP        struct {
				ID string `json:"id"`
			} `json:"rp"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(creationJSON, &options); err != nil || options.PublicKey.Challenge == "" {
		t.Fatalf("passkey creation options = %s, %v", creationJSON, err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	point, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	coseKey, err := webauthncbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: point[1:33], -3: point[33:]})
	if err != nil {
		t.Fatal(err)
	}
	rpHash := sha256.Sum256([]byte(options.PublicKey.RP.ID))
	authData := append([]byte(nil), rpHash[:]...)
	// User present, user verified, and a new credential attached.
	authData = append(authData, 0x01|0x04|0x40, 0, 0, 0, 0)
	authData = append(authData, make([]byte, 16)...)
	authData = binary.BigEndian.AppendUint16(authData, uint16(len(credentialID)))
	authData = append(authData, credentialID...)
	authData = append(authData, coseKey...)
	attestation, err := webauthncbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": authData})
	if err != nil {
		t.Fatal(err)
	}
	clientData, err := json.Marshal(map[string]string{
		"type": "webauthn.create", "challenge": options.PublicKey.Challenge, "origin": "https://gofer.example",
	})
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	response, err := json.Marshal(map[string]any{
		"id": encode([]byte(credentialID)), "rawId": encode([]byte(credentialID)), "type": "public-key",
		"response": map[string]string{"clientDataJSON": encode(clientData), "attestationObject": encode(attestation)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return response
}

// startPasskeyReset posts token to the reset page's passkey button.
func startPasskeyReset(stack http.Handler, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, credentialRedemptionPasskeyStartPath, strings.NewReader(url.Values{"token": {token}}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://gofer.example")
	recorder := httptest.NewRecorder()
	stack.ServeHTTP(recorder, request)
	return recorder
}

// finishPasskeyReset posts the browser's passkey, with the cookies it has.
func finishPasskeyReset(stack http.Handler, body []byte, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, credentialRedemptionPasskeyFinishPath, strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://gofer.example")
	request.Header.Set("User-Agent", "Reset Browser/1.0")
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	stack.ServeHTTP(recorder, request)
	return recorder
}

func TestAResetTokenCanAddAPasskeyFromTheResetPage(t *testing.T) {
	manager, db, stack, token := enrollmentRedemptionStack(t, auth.UserStatusActive, auth.EnrollmentTokenPurposeCredentialReset)
	session, err := manager.CreateAuthenticatedSession(t.Context(), "person", "old browser", auth.AuthenticationMethodPassword, auth.AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	counts := func() (used bool, passkeys, liveSessions int) {
		t.Helper()
		for _, query := range []struct {
			sql  string
			into any
		}{
			{`SELECT used_at IS NOT NULL FROM user_enrollment_tokens WHERE id = '` + token.ID + `'`, &used},
			{`SELECT COUNT(*) FROM webauthn_credentials WHERE user_id = 'person'`, &passkeys},
			{`SELECT COUNT(*) FROM sessions WHERE user_id = 'person' AND revoked_at IS NULL`, &liveSessions},
		} {
			if err := db.Read().QueryRowContext(t.Context(), query.sql).Scan(query.into); err != nil {
				t.Fatal(err)
			}
		}
		return used, passkeys, liveSessions
	}

	page := httptest.NewRecorder()
	stack.ServeHTTP(page, httptest.NewRequest(http.MethodGet, credentialRedemptionPath, nil))
	body := page.Body.String()
	for _, want := range []string{
		`data-passkey-reset`, `data-start-path="` + credentialRedemptionPasskeyStartPath + `"`,
		`data-finish-path="` + credentialRedemptionPasskeyFinishPath + `"`, `type="button"`,
		"Add a passkey instead", `src="/assets/js/passkey-registration.js`, "Reset how you sign in to Gofer",
		"Your browser asks where to save the passkey",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("the reset page lacks %q: %s", want, body)
		}
	}
	admin := httptest.NewRecorder()
	stack.ServeHTTP(admin, httptest.NewRequest(http.MethodGet, "/admin/reset", nil))
	if strings.Contains(admin.Body.String(), "data-passkey-reset") || strings.Contains(admin.Body.String(), "passkey-registration.js") {
		t.Fatal("the administrator reset page offers a passkey")
	}

	// A token that isn't a reset is refused before the browser is asked.
	if refused := startPasskeyReset(stack, "not-a-token"); refused.Code != http.StatusBadRequest ||
		!strings.Contains(refused.Body.String(), "That reset token is invalid") {
		t.Fatalf("an unknown token = %d %q", refused.Code, refused.Body.String())
	}

	// A passkey that doesn't verify uses the attempt up and keeps the token.
	started := startPasskeyReset(stack, token.Token)
	challengeCookie := responseCookie(started, "gofer_pre_auth", true)
	if started.Code != http.StatusOK || started.Header().Get("Content-Type") != "application/json" ||
		started.Header().Get("Cache-Control") != "no-store" || challengeCookie == nil ||
		!strings.Contains(started.Body.String(), `"id":"gofer.example"`) || strings.Contains(started.Body.String(), token.Token) {
		t.Fatalf("passkey reset start = %d %v %q", started.Code, started.Header(), started.Body.String())
	}
	rejected := finishPasskeyReset(stack, []byte(`{}`), challengeCookie)
	if rejected.Code != http.StatusUnprocessableEntity || !strings.Contains(rejected.Body.String(), "not accepted") {
		t.Fatalf("a passkey that doesn't verify = %d %q", rejected.Code, rejected.Body.String())
	}
	if used, passkeys, live := counts(); used || passkeys != 0 || live != 1 {
		t.Fatalf("after a passkey that doesn't verify: used %v, passkeys %d, sessions %d", used, passkeys, live)
	}
	if gone := finishPasskeyReset(stack, []byte(`{}`), challengeCookie); gone.Code != http.StatusGone {
		t.Fatalf("finishing a used-up start = %d %q", gone.Code, gone.Body.String())
	}

	// A passkey of their own is saved; the token is used up, they're signed
	// out, and this browser is too.
	started = startPasskeyReset(stack, token.Token)
	challengeCookie = responseCookie(started, "gofer_pre_auth", true)
	finished := finishPasskeyReset(stack, passkeyCreationResponse(t, started.Body.Bytes(), "person-reset-passkey"),
		challengeCookie, &http.Cookie{Name: "gofer_session", Value: session.Token})
	var answer struct {
		Redirect string `json:"redirect"`
	}
	if finished.Code != http.StatusOK || json.Unmarshal(finished.Body.Bytes(), &answer) != nil ||
		answer.Redirect != credentialRedemptionCompletePath+"?with=passkey" {
		t.Fatalf("passkey reset finish = %d %q", finished.Code, finished.Body.String())
	}
	if cleared := responseCookie(finished, "gofer_session", false); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("the session cookie stayed: %#v", cleared)
	}
	if cleared := responseCookie(finished, "gofer_pre_auth", false); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("the challenge cookie stayed: %#v", cleared)
	}
	if used, passkeys, live := counts(); !used || passkeys != 1 || live != 0 {
		t.Fatalf("after the passkey reset: used %v, passkeys %d, sessions %d", used, passkeys, live)
	}
	done := httptest.NewRecorder()
	stack.ServeHTTP(done, httptest.NewRequest(http.MethodGet, answer.Redirect, nil))
	if !strings.Contains(done.Body.String(), "Passkey added") || !strings.Contains(done.Body.String(), "Sign in with your passkey") {
		t.Fatalf("the done page = %q", done.Body.String())
	}
	if again := startPasskeyReset(stack, token.Token); again.Code != http.StatusBadRequest {
		t.Fatalf("a used token started again = %d", again.Code)
	}
}

func TestAPasskeyResetFollowsThePersonsPolicies(t *testing.T) {
	_, db, stack, token := enrollmentRedemptionStack(t, auth.UserStatusActive, auth.EnrollmentTokenPurposeCredentialReset)
	limitPersonSignInMethods(t, db, "person", policy.SignInPassword)
	refused := startPasskeyReset(stack, token.Token)
	if refused.Code != http.StatusForbidden || responseCookie(refused, "gofer_pre_auth", true) != nil {
		t.Fatalf("a policy without passkeys = %d %q", refused.Code, refused.Body.String())
	}
}
