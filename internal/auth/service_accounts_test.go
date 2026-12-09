package auth

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// serviceAccountFixture is a verified Super admin ("administrator"), a mail
// user and a clock the test can move.
func serviceAccountFixture(t *testing.T) (*Manager, *Session, *fixedClock) {
	t.Helper()
	now := time.Date(2026, time.December, 9, 18, 0, 0, 0, time.UTC)
	clock := &fixedClock{now: now}
	manager := newDeterministicManager(t, clock, secureTokenGenerator{})
	insertActiveUser(t, manager, "administrator", true, now)
	insertPolicyTestTOTP(t, manager, "administrator", now)
	insertActiveUser(t, manager, "alex.rowe", false, now)
	return manager, createPolicyAdministratorSession(t, manager), clock
}

func createTestServiceAccount(t *testing.T, manager *Manager, session *Session, name string, role authz.Role) ServiceAccount {
	t.Helper()
	account, err := manager.CreateServiceAccount(t.Context(), CreateServiceAccountOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, Name: name, Description: "Creates people from the HR system", Role: role,
	})
	if err != nil {
		t.Fatalf("create service account %s: %v", name, err)
	}
	return account
}

func createTestAPIToken(t *testing.T, manager *Manager, session *Session, accountID string, lifetime time.Duration) CreatedAPIToken {
	t.Helper()
	token, err := manager.CreateAPIToken(t.Context(), CreateAPITokenOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, ServiceAccountID: accountID, Name: "Nightly import", Lifetime: lifetime,
	})
	if err != nil {
		t.Fatalf("create API token: %v", err)
	}
	return token
}

// A Super admin who verified makes a service account with a name nobody
// has and any role but Super admin; it isn't one of the administrators.
func TestCreateServiceAccount(t *testing.T) {
	manager, session, _ := serviceAccountFixture(t)
	ctx := t.Context()
	account := createTestServiceAccount(t, manager, session, "hr-sync", authz.RoleUserAdmin)
	if account.Name != "hr-sync" || account.Status != UserStatusActive || account.Role.Role != authz.RoleUserAdmin ||
		account.Role.Scope != authz.ScopeEveryone || account.CreatedBy != "administrator" || account.Tokens != 0 {
		t.Fatalf("created = %+v", account)
	}
	listed, err := manager.ServiceAccounts(ctx, "administrator")
	if err != nil || len(listed) != 1 || listed[0].ID != account.ID {
		t.Fatalf("service accounts = %+v, %v", listed, err)
	}
	records := auditRecords(t, manager)
	if last := records[len(records)-1]; last.Action != "service_account.created" || last.Target.Label != "hr-sync" ||
		last.Changes["role"].To != "user_admin" {
		t.Fatalf("recorded = %+v", last)
	}

	page, err := manager.ListAdministratorUserPage(ctx, "administrator", session.ID, AdministratorUserQuery{Limit: -1, Administrators: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range page.Users {
		if user.ID == account.ID {
			t.Fatal("the service account is on the administrators' list")
		}
	}
	overview, err := manager.SecurityOverview(ctx, "administrator")
	if err != nil || overview.Administrators != 1 {
		t.Fatalf("administrators counted = %d, %v", overview.Administrators, err)
	}

	create := func(name string, role authz.Role) error {
		_, err := manager.CreateServiceAccount(ctx, CreateServiceAccountOptions{
			ActorUserID: "administrator", ActorSessionID: session.ID, Name: name, Role: role,
		})
		return err
	}
	var validation *ServiceAccountValidationError
	if err := create("alex.rowe", authz.RoleAuditor); !errors.As(err, &validation) || validation.Fields["name"] != FieldTaken {
		t.Errorf("a name someone has = %v", err)
	}
	if err := create("no spaces allowed", authz.RoleAuditor); !errors.As(err, &validation) || validation.Fields["name"] != FieldInvalid {
		t.Errorf("a name that isn't a username = %v", err)
	}
	if err := create("root-bot", authz.RoleSuperAdmin); !errors.Is(err, ErrServiceAccountRoleInvalid) {
		t.Errorf("a Super admin service account = %v", err)
	}
	if err := create("odd-bot", authz.Role("owner")); !errors.Is(err, ErrAdministratorRoleInvalid) {
		t.Errorf("an unknown role = %v", err)
	}
	if _, err := manager.CreateServiceAccount(ctx, CreateServiceAccountOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, Name: "long-bot", Role: authz.RoleAuditor,
		Description: strings.Repeat("x", MaxServiceAccountDescription+1),
	}); !errors.As(err, &validation) || validation.Fields["description"] != FieldTooLong {
		t.Errorf("a long description = %v", err)
	}
	limitAdministrator(t, manager, authz.RoleSecurityAdmin)
	if err := create("other-bot", authz.RoleAuditor); !errors.Is(err, authz.ErrForbidden) {
		t.Errorf("a Security admin made a service account: %v", err)
	}
	if listed, _ := manager.ServiceAccounts(ctx, "administrator"); len(listed) != 1 {
		t.Fatalf("refused service accounts were made: %+v", listed)
	}
}

// A token is shown once, kept only as a hash, and lets its service account
// act until it's revoked, expires, or the account is disabled or deleted.
func TestAPITokenLifecycle(t *testing.T) {
	manager, session, clock := serviceAccountFixture(t)
	ctx := t.Context()
	start := clock.now
	account := createTestServiceAccount(t, manager, session, "hr-sync", authz.RoleAuditor)
	token := createTestAPIToken(t, manager, session, account.ID, 30*24*time.Hour)
	if !strings.HasPrefix(token.Token, APITokenPrefix) || len(token.Token) != len(APITokenPrefix)+64 ||
		token.Hint != token.Token[len(token.Token)-4:] || token.ExpiresAt == nil || !token.ExpiresAt.Equal(start.Add(30*24*time.Hour)) {
		t.Fatalf("created token = %+v", token)
	}
	var stored int
	if err := manager.db.Read().QueryRow(`SELECT COUNT(*) FROM api_tokens WHERE token_hash = ? AND token_hash != ?`, hashToken(token.Token), token.Token).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("the token isn't stored as its hash: %d, %v", stored, err)
	}

	authenticate := func(raw string) (APITokenActor, error) {
		return manager.AuthenticateAPIToken(ctx, raw, "provisioning-script/1.0")
	}
	actor, err := authenticate(token.Token)
	if err != nil || actor.ServiceAccountID != account.ID || actor.TokenID != token.ID || actor.Name != "hr-sync" {
		t.Fatalf("authenticate = %+v, %v", actor, err)
	}
	lastUsed := func() time.Time {
		t.Helper()
		_, tokens, err := manager.ServiceAccount(ctx, "administrator", account.ID)
		if err != nil || len(tokens) != 1 || tokens[0].LastUsedAt == nil {
			t.Fatalf("tokens = %+v, %v", tokens, err)
		}
		if tokens[0].LastUsedClient != "provisioning-script/1.0" {
			t.Fatalf("last used client = %q", tokens[0].LastUsedClient)
		}
		return *tokens[0].LastUsedAt
	}
	if got := lastUsed(); !got.Equal(start) {
		t.Fatalf("last used = %v", got)
	}
	// Uses within a minute don't write; the next one after it does.
	clock.now = start.Add(30 * time.Second)
	if _, err := authenticate(token.Token); err != nil || !lastUsed().Equal(start) {
		t.Fatalf("a use within the minute wrote its time: %v", lastUsed())
	}
	clock.now = start.Add(61 * time.Second)
	if _, err := authenticate(token.Token); err != nil || !lastUsed().Equal(clock.now) {
		t.Fatalf("a use after the minute didn't write its time: %v", lastUsed())
	}
	if listed, _ := manager.ServiceAccounts(ctx, "administrator"); listed[0].LastUsedAt == nil || !listed[0].LastUsedAt.Equal(clock.now) || listed[0].Tokens != 1 {
		t.Fatalf("the list's last use = %+v", listed[0])
	}

	for _, bad := range []string{"", "gofer_at_", token.Token[:len(token.Token)-1], strings.Replace(token.Token, APITokenPrefix, "gofer_xx_", 1), APITokenPrefix + strings.Repeat("0", 64)} {
		if _, err := authenticate(bad); !errors.Is(err, ErrAPITokenInvalid) {
			t.Errorf("authenticate %q = %v", bad, err)
		}
	}

	// It expires after its 30 days; one that never expires doesn't.
	forever := createTestAPIToken(t, manager, session, account.ID, 0)
	if forever.ExpiresAt != nil {
		t.Fatalf("a token that never expires has an end: %v", forever.ExpiresAt)
	}
	clock.now = start.Add(31 * 24 * time.Hour)
	if _, err := authenticate(token.Token); !errors.Is(err, ErrAPITokenInvalid) {
		t.Fatalf("an expired token = %v", err)
	}
	if _, err := authenticate(forever.Token); err != nil {
		t.Fatalf("a token that never expires = %v", err)
	}
	if listed, _ := manager.ServiceAccounts(ctx, "administrator"); listed[0].Tokens != 1 {
		t.Fatalf("working tokens = %d, want 1", listed[0].Tokens)
	}

	// Disabling the account stops its tokens; enabling it brings them back.
	clock.now = start
	session = createPolicyAdministratorSession(t, manager)
	if err := manager.SetServiceAccountDisabled(ctx, "administrator", session.ID, account.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := authenticate(forever.Token); !errors.Is(err, ErrAPITokenInvalid) {
		t.Fatalf("a disabled account's token = %v", err)
	}
	// Disabling it again changes nothing, and isn't recorded twice.
	if err := manager.SetServiceAccountDisabled(ctx, "administrator", session.ID, account.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetServiceAccountDisabled(ctx, "administrator", session.ID, account.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := authenticate(forever.Token); err != nil {
		t.Fatalf("an enabled account's token = %v", err)
	}

	// Revoking is for good, and only once.
	if err := manager.RevokeAPIToken(ctx, "administrator", session.ID, account.ID, forever.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := authenticate(forever.Token); !errors.Is(err, ErrAPITokenInvalid) {
		t.Fatalf("a revoked token = %v", err)
	}
	if err := manager.RevokeAPIToken(ctx, "administrator", session.ID, account.ID, forever.ID); !errors.Is(err, ErrAPITokenNotFound) {
		t.Fatalf("revoking again = %v", err)
	}

	other := createTestServiceAccount(t, manager, session, "monitoring", authz.RoleOperator)
	if err := manager.RevokeAPIToken(ctx, "administrator", session.ID, other.ID, token.ID); !errors.Is(err, ErrAPITokenNotFound) {
		t.Fatalf("revoking another account's token = %v", err)
	}
	for _, lifetime := range []time.Duration{time.Hour, 7 * 24 * time.Hour, 2 * 365 * 24 * time.Hour} {
		if _, err := manager.CreateAPIToken(ctx, CreateAPITokenOptions{
			ActorUserID: "administrator", ActorSessionID: session.ID, ServiceAccountID: account.ID, Name: "Odd", Lifetime: lifetime,
		}); !errors.Is(err, ErrAPITokenLifetimeInvalid) {
			t.Errorf("lifetime %v = %v", lifetime, err)
		}
	}
	var validation *ServiceAccountValidationError
	if _, err := manager.CreateAPIToken(ctx, CreateAPITokenOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, ServiceAccountID: account.ID, Name: "  ",
	}); !errors.As(err, &validation) || validation.Fields["name"] != FieldRequired {
		t.Errorf("a token without a name = %v", err)
	}

	// Deleting the account takes its tokens; what it did stays recorded.
	kept := createTestAPIToken(t, manager, session, account.ID, 0)
	if err := manager.DeleteServiceAccount(ctx, "administrator", session.ID, account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := authenticate(kept.Token); !errors.Is(err, ErrAPITokenInvalid) {
		t.Fatalf("a deleted account's token = %v", err)
	}
	if _, _, err := manager.ServiceAccount(ctx, "administrator", account.ID); !errors.Is(err, ErrServiceAccountNotFound) {
		t.Fatalf("a deleted account = %v", err)
	}
	var actions []string
	for _, record := range auditRecords(t, manager) {
		if record.Target.ID == account.ID {
			actions = append(actions, record.Action)
		}
	}
	want := "service_account.created service_account.token_created service_account.token_created service_account.disabled service_account.enabled service_account.token_revoked service_account.token_created service_account.deleted"
	if got := strings.Join(actions, " "); got != want {
		t.Fatalf("recorded:\n%s\nwant:\n%s", got, want)
	}
}

// A request with a token acts as its service account, with its role and
// without a verification, as long as the token is good when the change
// is made. It never manages administrators, and the audit log names it.
func TestAPITokenActsAsItsServiceAccount(t *testing.T) {
	manager, session, _ := serviceAccountFixture(t)
	ctx := t.Context()
	account := createTestServiceAccount(t, manager, session, "hr-sync", authz.RoleHelpDesk)
	token := createTestAPIToken(t, manager, session, account.ID, 0)
	other := createTestServiceAccount(t, manager, session, "monitoring", authz.RoleHelpDesk)
	withToken := WithAPIToken(ctx, token.ID)

	// users.access needs a recent verification from a session; the token
	// stands in for it.
	if err := manager.RequireAdministratorPermission(withToken, account.ID, "", authz.UsersAccess); err != nil {
		t.Fatalf("the token's own role = %v", err)
	}
	if err := manager.RequireAdministratorPermission(ctx, account.ID, "", authz.UsersAccess); !errors.Is(err, ErrRecentStepUpRequired) {
		t.Fatalf("the service account without its token = %v", err)
	}
	if err := manager.RequireAdministratorPermission(withToken, account.ID, "", authz.PoliciesManage); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("beyond its role = %v", err)
	}
	if err := manager.RequireAdministratorPermission(WithAPIToken(ctx, token.ID), other.ID, "", authz.UsersAccess); !errors.Is(err, ErrAPITokenInvalid) {
		t.Fatalf("another account with this token = %v", err)
	}

	// Even a role that could manage administrators can't through a token.
	if _, err := manager.db.Write().Exec(`UPDATE admin_role_assignments SET role = 'super_admin' WHERE user_id = ?`, account.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.RequireAdministratorPermission(withToken, account.ID, "", authz.AdminsManage); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("admins.manage through a token = %v", err)
	}
	if _, err := manager.db.Write().Exec(`UPDATE admin_role_assignments SET role = 'help_desk' WHERE user_id = ?`, account.ID); err != nil {
		t.Fatal(err)
	}

	// The audit log names the token.
	tx, err := manager.db.Write().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.RecordAdministratorChangeTx(withToken, tx, account.ID, "", audit.Event{
		Action: "user.disabled", Target: audit.Target{Kind: auditTargetUser, ID: "alex.rowe"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	records := auditRecords(t, manager)
	if last := records[len(records)-1]; last.Actor.Kind != audit.ActorToken || last.Actor.ID != account.ID ||
		last.Actor.Label != "hr-sync" || last.Actor.TokenID != token.ID || last.Actor.SessionID != "" {
		t.Fatalf("recorded actor = %+v", last.Actor)
	}

	// A token revoked since the request began can't make the change.
	if err := manager.RevokeAPIToken(ctx, "administrator", session.ID, account.ID, token.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.RequireAdministratorPermission(withToken, account.ID, "", authz.UsersRead); !errors.Is(err, ErrAPITokenInvalid) {
		t.Fatalf("a revoked token = %v", err)
	}
}

// Nothing gives a service account a way to sign in, and its role is never
// Super admin.
func TestServiceAccountsNeverSignIn(t *testing.T) {
	manager, session, _ := serviceAccountFixture(t)
	ctx := t.Context()
	account := createTestServiceAccount(t, manager, session, "hr-sync", authz.RoleAuditor)

	if _, err := manager.ResetAdministratorSignIn(ctx, ResetAdministratorSignInOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, TargetUserID: account.ID,
	}); !errors.Is(err, ErrEnrollmentTokenTargetInvalid) {
		t.Errorf("a reset token for a service account = %v", err)
	}
	if _, err := manager.RecoverUserLocally(ctx, account.ID); !errors.Is(err, ErrServiceAccountSignIn) {
		t.Errorf("recovering a service account from the command line = %v", err)
	}
	var tokens int
	if err := manager.db.Read().QueryRow(`SELECT COUNT(*) FROM user_enrollment_tokens WHERE user_id = ?`, account.ID).Scan(&tokens); err != nil || tokens != 0 {
		t.Fatalf("enrollment tokens for the service account = %d, %v", tokens, err)
	}

	change := func(role authz.Role) error {
		return manager.SetAdministratorRole(ctx, SetAdministratorRoleOptions{
			ActorUserID: "administrator", ActorSessionID: session.ID, TargetUserID: account.ID, Role: role,
		})
	}
	if err := change(authz.RoleSuperAdmin); !errors.Is(err, ErrServiceAccountRoleInvalid) {
		t.Errorf("making a service account a Super admin = %v", err)
	}
	if err := change(authz.RoleOperator); err != nil {
		t.Errorf("another role for a service account = %v", err)
	}
	if got, _, _ := manager.ServiceAccount(ctx, "administrator", account.ID); got.Role.Role != authz.RoleOperator {
		t.Fatalf("role after the change = %v", got.Role.Role)
	}
	requireNoServiceAccountCredentials(t, manager.db.Read(), account.ID)
}

func requireNoServiceAccountCredentials(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	for _, table := range []string{"password_credentials", "webauthn_credentials", "totp_credentials", "recovery_codes", "auth_identities", "sessions"} {
		var n int
		if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM `+table+` WHERE user_id = ?`, id).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s for the service account = %d, %v", table, n, err)
		}
	}
}
