package handler

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// The admin API: JSON over HTTPS for scripts, signed in with a service
// account's token (auth.CreateAPIToken). Every request acts as that
// service account, through the same admin services, permission checks and
// audit log as the console. docs/admin-api.json describes it.

const (
	// adminAPITokenRate is how many requests one token may make a minute.
	adminAPITokenRate = 600
	// adminAPIFailureRate is how many requests with a wrong token one
	// address may make a minute before it's turned away for a while.
	adminAPIFailureRate = 30
	adminAPIClientMax   = 200
)

// adminAPIRoute is one of the API's operations: its method, its path under
// auth.AdminAPIPath, and what answers it.
type adminAPIRoute struct {
	method string
	path   string
	// permission is what the service account's role must allow, checked
	// before the handler runs, like the console's pages. With none, any
	// token reaches the handler, which checks for itself.
	permission authz.Permission
	handler    func(http.ResponseWriter, *http.Request, admin.Actor)
}

// adminAPIRoutes are every operation the API offers.
func (h *Handler) adminAPIRoutes() []adminAPIRoute {
	return []adminAPIRoute{
		{http.MethodGet, "/users", authz.UsersRead, h.handleAPIUsers},
		{http.MethodGet, "/users/{id}", authz.UsersRead, h.handleAPIUser},
		{http.MethodPost, "/users", authz.UsersInvite, h.handleAPIInviteUser},
		{http.MethodDelete, "/users/{id}", authz.UsersDelete, h.handleAPIDeleteUser},
		{http.MethodPost, "/users/{id}/disable", authz.UsersAccess, h.handleAPIDisableUser},
		{http.MethodPost, "/users/{id}/enable", authz.UsersAccess, h.handleAPIEnableUser},
		{http.MethodPost, "/users/{id}/sign-out", authz.UsersAccess, h.handleAPISignOutUser},
		{http.MethodPost, "/users/{id}/reset-token", authz.UsersCredentials, h.handleAPIResetToken},
		{http.MethodPost, "/users/{id}/require-password-change", authz.UsersCredentials, h.handleAPIRequirePasswordChange},
		{http.MethodPut, "/users/{id}/two-step", authz.UsersMFAPolicy, h.handleAPISetTwoStep},
		{http.MethodGet, "/groups", authz.GroupsRead, h.handleAPIGroups},
		{http.MethodPost, "/groups", authz.GroupsManage, h.handleAPICreateGroup},
		{http.MethodGet, "/groups/{id}", authz.GroupsRead, h.handleAPIGroup},
		{http.MethodPatch, "/groups/{id}", authz.GroupsManage, h.handleAPIUpdateGroup},
		{http.MethodDelete, "/groups/{id}", authz.GroupsManage, h.handleAPIDeleteGroup},
		{http.MethodPost, "/groups/{id}/members", authz.GroupsMembers, h.handleAPIChangeGroupMembers(true)},
		{http.MethodPost, "/groups/{id}/members/remove", authz.GroupsMembers, h.handleAPIChangeGroupMembers(false)},
		{http.MethodGet, "/policies", authz.PoliciesRead, h.handleAPIPolicies},
		{http.MethodGet, "/policies/{id}", authz.PoliciesRead, h.handleAPIPolicy},
		{http.MethodGet, "/activity", authz.ActivityRead, h.handleAPIActivity},
		{http.MethodGet, "/health", authz.DiagnosticsRead, h.handleAPIHealth},
		{http.MethodGet, "/jobs", authz.DiagnosticsRead, h.handleAPIJobs},
		{http.MethodGet, "/jobs/{id}", "", h.handleAPIJob},
	}
}

func (h *Handler) registerAdminAPIRoutes(mux *http.ServeMux) {
	// A pattern without a method would clash with the app's "GET /"; one
	// for each method doesn't, and still sends every request under the
	// API's address to the API.
	api := h.adminAPIHandler()
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		mux.Handle(method+" "+auth.AdminAPIPath+"/", api)
	}
}

// adminAPIHandler answers every request under auth.AdminAPIPath: one of
// adminAPIRoutes, a 405 for a known path asked with another method, or a
// 404.
func (h *Handler) adminAPIHandler() http.Handler {
	api := http.NewServeMux()
	methods := map[string][]string{}
	for _, route := range h.adminAPIRoutes() {
		api.Handle(route.method+" "+auth.AdminAPIPath+route.path, h.adminAPISignedIn(route.permission, route.handler))
		methods[route.path] = append(methods[route.path], route.method)
	}
	for path, allowed := range methods {
		allow := strings.Join(allowed, ", ")
		api.HandleFunc(auth.AdminAPIPath+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", allow)
			writeAdminAPIError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", nil)
		})
	}
	api.HandleFunc(auth.AdminAPIPath+"/", func(w http.ResponseWriter, r *http.Request) {
		writeAdminAPIError(w, r, http.StatusNotFound, "not_found", nil)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set(adminAPIRequestIDHeader, adminAPIRequestID(r))
		api.ServeHTTP(w, r)
	})
}

// adminAPISignedIn signs a request in with its bearer token and keeps
// within the token's rate, then answers it as the token's service account.
func (h *Handler) adminAPISignedIn(permission authz.Permission, next func(http.ResponseWriter, *http.Request, admin.Actor)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		address, _ := httpguard.ClientAddressFromContext(r.Context())
		if wait := adminAPIFailures.wait(address); wait > 0 {
			writeAdminAPIRateLimited(w, r, wait)
			return
		}
		raw, ok := adminAPIBearer(r)
		if !ok || h.auth == nil {
			adminAPIFailures.add(address)
			w.Header().Set("WWW-Authenticate", `Bearer realm="gofer"`)
			writeAdminAPIError(w, r, http.StatusUnauthorized, "unauthorized", nil)
			return
		}
		token, err := h.auth.AuthenticateAPIToken(r.Context(), raw, adminAPIClient(r))
		if errors.Is(err, auth.ErrAPITokenInvalid) {
			adminAPIFailures.add(address)
			w.Header().Set("WWW-Authenticate", `Bearer realm="gofer", error="invalid_token"`)
			writeAdminAPIError(w, r, http.StatusUnauthorized, "unauthorized", nil)
			return
		}
		if err != nil {
			adminAPIInternal(w, r, "sign in an API token", err)
			return
		}
		if wait := adminAPITokens.take(token.TokenID); wait > 0 {
			writeAdminAPIRateLimited(w, r, wait)
			return
		}
		// The service account is the request's user, as an administrator is
		// a console request's: what reads people's own data on its behalf,
		// such as counting what a policy change takes, checks it. There's
		// no session, so nothing that needs one lets it through.
		account, err := h.auth.GetUserByID(r.Context(), token.ServiceAccountID)
		if err != nil || account == nil {
			adminAPIInternal(w, r, "load the token's service account", fmt.Errorf("%v (found %v)", err, account != nil))
			return
		}
		ctx := auth.ContextWithUser(auth.WithAPIToken(r.Context(), token.TokenID), account)
		ctx = audit.WithClient(ctx, audit.Client{UserAgent: r.UserAgent()})
		ctx = i18n.WithLocale(ctx, i18n.FromRequest(r))
		ctx, record := h.auth.WithDeniedAttempts(ctx)
		defer record()
		// A refusal here is recorded in Activity, as the console's are.
		if permission != "" {
			_, err = h.auth.CheckAdministratorPermission(ctx, token.ServiceAccountID, "", permission)
		}
		if errors.Is(err, authz.ErrForbidden) {
			writeAdminAPIError(w, r, http.StatusForbidden, string(admin.CodeForbidden), nil)
			return
		}
		if err != nil {
			adminAPIInternal(w, r, "check the service account's permission", err)
			return
		}
		next(w, r.WithContext(ctx), admin.Actor{UserID: token.ServiceAccountID})
	})
}

// adminAPIBearer is the token in the request's Authorization header.
func adminAPIBearer(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	scheme, token, found := strings.Cut(strings.TrimSpace(values[0]), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

// adminAPIClient names the program a token was used from, as a token's
// "last used" shows it.
func adminAPIClient(r *http.Request) string {
	client := strings.TrimSpace(r.UserAgent())
	if len(client) > adminAPIClientMax {
		client = client[:adminAPIClientMax]
	}
	return client
}

// adminAPIRequestIDHeader carries a request's ID both ways: a script may
// send one to find its request in Gofer's log, and gets one back either way.
const adminAPIRequestIDHeader = "X-Request-ID"

var adminAPIRequestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func adminAPIRequestID(r *http.Request) string {
	if id := r.Header.Get(adminAPIRequestIDHeader); adminAPIRequestIDPattern.MatchString(id) {
		return id
	}
	raw := make([]byte, 12)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

// adminAPIError is every refusal's body.
type adminAPIError struct {
	Error adminAPIErrorBody `json:"error"`
}

type adminAPIErrorBody struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
	// Details says more about some refusals, such as what a change
	// waiting to be accepted would do.
	Details   any    `json:"details,omitempty"`
	RequestID string `json:"request_id"`
}

// writeAdminAPIError refuses a request with code, said in the language the
// request asks for, and what's wrong with each field, if any.
func writeAdminAPIError(w http.ResponseWriter, r *http.Request, status int, code string, fields map[string]string) {
	writeAdminAPIErrorSaying(w, r, status, code, "admin.api.error."+code, fields)
}

// writeAdminAPIErrorSaying is writeAdminAPIError with the message under
// key instead of the code's own.
func writeAdminAPIErrorSaying(w http.ResponseWriter, r *http.Request, status int, code, key string, fields map[string]string) {
	writeAdminAPIErrorBody(w, r, status, adminAPIErrorBody{Code: code, Message: i18n.Translate(i18n.FromRequest(r), key), Fields: fields})
}

func writeAdminAPIErrorBody(w http.ResponseWriter, r *http.Request, status int, body adminAPIErrorBody) {
	body.RequestID = w.Header().Get(adminAPIRequestIDHeader)
	writeAdminAPIJSON(w, status, adminAPIError{Error: body})
}

func writeAdminAPIRateLimited(w http.ResponseWriter, r *http.Request, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
	writeAdminAPIError(w, r, http.StatusTooManyRequests, "rate_limited", nil)
}

func adminAPIInternal(w http.ResponseWriter, r *http.Request, doing string, err error) {
	log.Printf("admin API %s %s (request %s): %s: %v", r.Method, r.URL.Path, w.Header().Get(adminAPIRequestIDHeader), doing, err)
	writeAdminAPIError(w, r, http.StatusInternalServerError, "internal", nil)
}

// adminAPIRefusals are the refusals the API passes on from the admin
// services, with their status. Any other code is an internal error: a
// token never needs a recent verification, for one.
var adminAPIRefusals = map[admin.Code]int{
	admin.CodeForbidden:          http.StatusForbidden,
	admin.CodeNotFound:           http.StatusNotFound,
	admin.CodeInvalid:            http.StatusBadRequest,
	admin.CodeConfirmation:       http.StatusBadRequest,
	admin.CodeUnavailable:        http.StatusConflict,
	admin.CodeLastAdministrator:  http.StatusConflict,
	admin.CodeNeedsAuthenticator: http.StatusConflict,
	admin.CodeSignInMethods:      http.StatusConflict,
	admin.CodePolicyImpact:       http.StatusConflict,
	admin.CodeStale:              http.StatusConflict,
}

// adminAPIChange is one kind of request, for its refusals: what it was
// doing, for the log, and the message key for a refusal that says more
// than its code's own message.
type adminAPIChange struct {
	doing    string
	messages map[admin.Code]string
}

// writeAdminAPIRefusal answers a request a service refused, by the
// refusal's code.
func writeAdminAPIRefusal(w http.ResponseWriter, r *http.Request, change adminAPIChange, err error) {
	code := admin.CodeOf(err)
	status, ok := adminAPIRefusals[code]
	if !ok {
		adminAPIInternal(w, r, change.doing, err)
		return
	}
	key := "admin.api.error." + string(code)
	if message, ok := change.messages[code]; ok {
		key = message
	}
	writeAdminAPIErrorSaying(w, r, status, string(code), key, nil)
}

// adminAPIMaxBody is the most a request body may hold: room for the IDs
// of tens of thousands of people.
const adminAPIMaxBody = 1 << 20

// readAdminAPIBody reads a JSON request body into into, refusing anything
// else: another content type, fields it doesn't know, or more than one
// value. An empty body leaves into as it was, when empty is allowed.
func readAdminAPIBody(w http.ResponseWriter, r *http.Request, into any, emptyAllowed bool) bool {
	refuse := func() bool {
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), map[string]string{
			"body": i18n.Translate(i18n.FromRequest(r), "admin.api.field.body"),
		})
		return false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, adminAPIMaxBody))
	if err != nil {
		return refuse()
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if emptyAllowed {
			return true
		}
		return refuse()
	}
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		return refuse()
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return refuse()
	}
	if _, err := decoder.Token(); err != io.EOF {
		return refuse()
	}
	return true
}

func writeAdminAPIJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(body)
}

// adminAPIList is a page of a list, and where the next one starts.
type adminAPIList[T any] struct {
	Data []T `json:"data"`
	// Matching is how many there are over every page.
	Matching   int    `json:"matching"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// adminAPIPage is where a list starts and how much of it comes back, read
// from ?cursor= and ?limit=. A cursor is only ever one this API gave out.
type adminAPIPage struct {
	Offset int
	Limit  int
}

const (
	adminAPIDefaultLimit = 50
	adminAPIMaxLimit     = 200
)

func adminAPIPageFrom(r *http.Request, fields map[string]string) adminAPIPage {
	page := adminAPIPage{Limit: adminAPIDefaultLimit}
	locale := i18n.FromRequest(r)
	if value := r.URL.Query().Get("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit < 1 || limit > adminAPIMaxLimit {
			fields["limit"] = i18n.Translate(locale, "admin.api.field.limit", "max", adminAPIMaxLimit)
		} else {
			page.Limit = limit
		}
	}
	if value := r.URL.Query().Get("cursor"); value != "" {
		offset, ok := adminAPICursorOffset(value)
		if !ok {
			fields["cursor"] = i18n.Translate(locale, "admin.api.field.cursor")
		}
		page.Offset = offset
	}
	return page
}

// adminAPICursor is the cursor for a page starting at offset. It's opaque to
// scripts, so how it finds its place can change.
func adminAPICursor(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte("o:" + strconv.Itoa(offset)))
}

func adminAPICursorOffset(cursor string) (int, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, false
	}
	value, found := strings.CutPrefix(string(raw), "o:")
	offset, err := strconv.Atoi(value)
	if !found || err != nil || offset < 0 || strconv.Itoa(offset) != value {
		return 0, false
	}
	return offset, true
}

// adminAPIWindow counts what each key did in the last minute, for the
// API's rate limits. It's kept in memory: a restart starts every count
// again.
type adminAPIWindow struct {
	mu    sync.Mutex
	limit int
	now   func() time.Time
	seen  map[string][]time.Time
	// swept is when keys nothing happened to lately were last forgotten.
	swept time.Time
}

func newAdminAPIWindow(limit int) *adminAPIWindow {
	return &adminAPIWindow{limit: limit, now: time.Now, seen: map[string][]time.Time{}}
}

var (
	adminAPITokens   = newAdminAPIWindow(adminAPITokenRate)
	adminAPIFailures = newAdminAPIWindow(adminAPIFailureRate)
)

// recent is what key did in the minute before now, dropping older entries
// and forgetting keys with none. Once a minute it forgets every other key
// with nothing recent, so addresses that stopped trying don't pile up.
func (w *adminAPIWindow) recent(key string, now time.Time) []time.Time {
	if now.Sub(w.swept) >= time.Minute {
		w.swept = now
		for other, times := range w.seen {
			if len(times) == 0 || now.Sub(times[len(times)-1]) >= time.Minute {
				delete(w.seen, other)
			}
		}
	}
	times := w.seen[key]
	cut := 0
	for cut < len(times) && now.Sub(times[cut]) >= time.Minute {
		cut++
	}
	times = times[cut:]
	if len(times) == 0 {
		delete(w.seen, key)
	} else {
		w.seen[key] = times
	}
	return times
}

// wait is how long key must wait before its next try, or 0.
func (w *adminAPIWindow) wait(key string) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	times := w.recent(key, now)
	if len(times) < w.limit {
		return 0
	}
	return times[len(times)-w.limit].Add(time.Minute).Sub(now)
}

// add counts one more for key.
func (w *adminAPIWindow) add(key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen[key] = append(w.recent(key, w.now()), w.now())
}

// take counts one more for key when it's within its limit, or says how
// long it must wait.
func (w *adminAPIWindow) take(key string) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	times := w.recent(key, now)
	if len(times) >= w.limit {
		return times[len(times)-w.limit].Add(time.Minute).Sub(now)
	}
	w.seen[key] = append(times, now)
	return 0
}
