package auth

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// A policy can leave ways to sign in out (policy.SignInMethods). A change
// that takes one from people who use it — a policy's value, assigning or
// taking a policy away, deleting or reordering policies, group membership,
// deleting a group — waits for the administrator to confirm, having seen
// how many people lose a way they use, who is left with none, and how many
// sessions started with one they lose. Confirmed, it can sign those
// sessions out at once; otherwise they keep working until they end.

// SignInMethodsChoice is the administrator's answer about the people a
// change takes a way to sign in from: confirmed, having seen who, and
// whether to sign out the sessions that started with it.
type SignInMethodsChoice struct {
	Confirmed bool
	SignOut   bool
}

// SignInMethodsPreview is what a change does to the ways people sign in:
// how many lose one they use, the first few left with no way to sign in
// (or, invited, to accept the invitation) and how many in all, and how
// many working sessions started with a way they lose.
type SignInMethodsPreview struct {
	People        int
	Blocked       []InstanceMFAPolicyPerson
	BlockedTotal  int
	SessionsToEnd int
}

// SignInMethodsConfirmationError refuses a change that takes a way to sign
// in from people who use it until it's confirmed, saying what it does.
type SignInMethodsConfirmationError struct {
	Preview SignInMethodsPreview
}

func (e *SignInMethodsConfirmationError) Error() string {
	return "the change takes a way to sign in from people who use it"
}

// signInMethodPeople are the people policies limit the ways to sign in of,
// with the ways they allow each: webmail users who aren't administrators
// and can sign in or accept an invitation.
func signInMethodPeople(ctx context.Context, tx *sql.Tx) (map[string]signInMethodSet, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT allowed.user_id, allowed.value_json
		FROM (`+policy.SignInMethodsSQL()+`) allowed
		JOIN users u ON u.id = allowed.user_id
		WHERE u.user_type = 'webmail' AND u.is_admin = 0 AND u.deletion_pending = 0
		  AND u.status IN ('active', 'pending')`)
	if err != nil {
		return nil, fmt.Errorf("list the sign-in methods policies allow: %w", err)
	}
	defer rows.Close()
	people := map[string]signInMethodSet{}
	// Few values are stored, so each is read once.
	read := map[string]signInMethodSet{}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		set, ok := read[raw]
		if !ok {
			if set, err = parseSignInMethodSet(raw); err != nil {
				return nil, fmt.Errorf("read the sign-in methods policies allow: %w", err)
			}
			read[raw] = set
		}
		people[id] = set
	}
	return people, rows.Err()
}

// offeredSignInMethods are the ways to sign in this server offers: a
// password and passkeys always, Google, Microsoft and the organization's
// sign-in when they're set up, and login accounts where people have their
// own mail accounts.
func (m *Manager) offeredSignInMethods() signInMethodSet {
	offered := signInWithPassword | signInWithPasskey
	if m.HasGoogleLogin() {
		offered |= signInWithGoogle
	}
	if m.HasMicrosoftLogin() {
		offered |= signInWithMicrosoft
	}
	if m.HasOIDCLogin() {
		offered |= signInWithOIDC
	}
	if m.HasMailLogin() {
		offered |= signInWithMail
	}
	return offered
}

// usableSignInMethods are the ways each of ids has to sign in, among those
// the server offers, whatever their policies allow: a password, a passkey,
// a linked Google, Microsoft or organization identity, a login account.
// Someone invited who hasn't accepted yet has what their invitation can set
// up: a password, or Google. Someone set up with their mail account has that.
func (m *Manager) usableSignInMethods(ctx context.Context, tx *sql.Tx, ids []string) (map[string]signInMethodSet, error) {
	offered := m.offeredSignInMethods()
	usable := make(map[string]signInMethodSet, len(ids))
	err := inPeopleBatches(ids, func(placeholders string, args []any) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT u.id, u.status = 'pending' AND NOT EXISTS(SELECT 1 FROM mail_login_setups s WHERE s.user_id = u.id),
				EXISTS(SELECT 1 FROM password_credentials p WHERE p.user_id = u.id),
				EXISTS(SELECT 1 FROM webauthn_credentials w WHERE w.user_id = u.id AND w.revoked_at IS NULL),
				EXISTS(SELECT 1 FROM auth_identities i WHERE i.user_id = u.id AND i.provider = ?),
				EXISTS(SELECT 1 FROM auth_identities i WHERE i.user_id = u.id AND i.provider = ?),
				EXISTS(SELECT 1 FROM auth_identities i WHERE i.user_id = u.id AND i.provider = ?),
				EXISTS(SELECT 1 FROM mail_logins l WHERE l.user_id = u.id) OR EXISTS(SELECT 1 FROM mail_login_setups s WHERE s.user_id = u.id)
			FROM users u WHERE u.id IN (`+placeholders+`)`,
			append([]any{googleIdentityProvider, microsoftIdentityProvider, oidcIdentityProvider}, args...)...)
		if err != nil {
			return fmt.Errorf("check the ways people have to sign in: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var invited, password, passkey, google, microsoft, oidc, mail bool
			if err := rows.Scan(&id, &invited, &password, &passkey, &google, &microsoft, &oidc, &mail); err != nil {
				return err
			}
			var set signInMethodSet
			for _, has := range []struct {
				yes bool
				bit signInMethodSet
			}{
				{password || invited, signInWithPassword}, {passkey, signInWithPasskey},
				{google || invited, signInWithGoogle}, {microsoft, signInWithMicrosoft}, {oidc, signInWithOIDC},
				{mail, signInWithMail},
			} {
				if has.yes {
					set |= has.bit
				}
			}
			usable[id] = set & offered
		}
		return rows.Err()
	})
	return usable, err
}

// signInMethodNames are the stored names of set's methods, as sessions
// record them.
func signInMethodNames(set signInMethodSet) []any {
	var names []any
	for _, method := range []AuthenticationMethod{
		AuthenticationMethodPassword, AuthenticationMethodPasskey, AuthenticationMethodFederatedGoogle,
		AuthenticationMethodFederatedMicrosoft, AuthenticationMethodFederatedOIDC, AuthenticationMethodMailPassword,
	} {
		if bit, _ := signInMethodBit(method); set&bit != 0 {
			names = append(names, string(method))
		}
	}
	return names
}

// inLostMethodBatches calls do with each batch of the people in lost who
// lose the same ways to sign in, as placeholders and arguments, and those
// ways' names as stored in sessions.
func inLostMethodBatches(lost map[string]signInMethodSet, do func(methods, people string, args []any) error) error {
	byMethods := map[signInMethodSet][]string{}
	for id, gone := range lost {
		byMethods[gone] = append(byMethods[gone], id)
	}
	for gone, people := range byMethods {
		names := signInMethodNames(gone)
		sort.Strings(people)
		err := inPeopleBatches(people, func(placeholders string, args []any) error {
			return do(strings.TrimSuffix(strings.Repeat("?,", len(names)), ","), placeholders, append(append([]any{}, names...), args...))
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// guardSignInMethods runs change, then works out which ways to sign in it
// takes from whom. Unless the administrator confirmed, a change that takes
// one from someone who uses it is refused, saying what it does, and its
// transaction undone; confirmed with SignOut, the working sessions that
// started with a way their person lost end. The change is guarded for what
// else it takes from people too (guardPolicyImpact), which is asked about
// first.
func (m *Manager) guardSignInMethods(ctx context.Context, tx *sql.Tx, choice SignInMethodsChoice, impact PolicyImpactChoice, actorUserID, actorSessionID string, now time.Time, target audit.Target, change func() error) error {
	before, err := signInMethodPeople(ctx, tx)
	if err != nil {
		return err
	}
	if err := guardPolicyImpact(ctx, tx, impact, change); err != nil {
		return err
	}
	after, err := signInMethodPeople(ctx, tx)
	if err != nil {
		return err
	}
	lost := map[string]signInMethodSet{}
	var ids []string
	for id, allowed := range after {
		if gone := before[id] &^ allowed; gone != 0 {
			lost[id] = gone
			ids = append(ids, id)
		}
	}
	if len(lost) == 0 {
		return nil
	}
	usable, err := m.usableSignInMethods(ctx, tx, ids)
	if err != nil {
		return err
	}
	// Sessions that started with a way their person loses, per person.
	sessions := map[string]int{}
	err = inLostMethodBatches(lost, func(methods, people string, args []any) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT user_id, COUNT(*) FROM sessions
			WHERE revoked_at IS NULL AND idle_expires_at > ? AND absolute_expires_at > ?
			  AND authentication_method IN (`+methods+`) AND user_id IN (`+people+`)
			GROUP BY user_id`, append([]any{now, now}, args...)...)
		if err != nil {
			return fmt.Errorf("count the sessions that started with a way to sign in a change takes: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var count int
			if err := rows.Scan(&id, &count); err != nil {
				return err
			}
			sessions[id] = count
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	// Only people who lose a way they use count; losing one they never set
	// up, or that the server doesn't offer, changes nothing for them.
	var preview SignInMethodsPreview
	var blocked []string
	affected := map[string]signInMethodSet{}
	for _, id := range ids {
		if usable[id]&lost[id] == 0 && sessions[id] == 0 {
			continue
		}
		affected[id] = lost[id]
		preview.People++
		preview.SessionsToEnd += sessions[id]
		if usable[id]&after[id] == 0 {
			blocked = append(blocked, id)
		}
	}
	if len(affected) == 0 {
		return nil
	}
	if !choice.Confirmed {
		preview.BlockedTotal = len(blocked)
		if preview.Blocked, err = firstPeopleByUsername(ctx, tx, blocked); err != nil {
			return err
		}
		return &SignInMethodsConfirmationError{Preview: preview}
	}
	if !choice.SignOut || preview.SessionsToEnd == 0 {
		return nil
	}
	var ended int64
	err = inLostMethodBatches(affected, func(methods, people string, args []any) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE sessions SET revoked_at = ?, revoked_by = ?, revocation_reason = ?
			WHERE revoked_at IS NULL AND idle_expires_at > ? AND absolute_expires_at > ?
			  AND authentication_method IN (`+methods+`) AND user_id IN (`+people+`)`,
			append([]any{now, actorUserID, SessionRevocationAdminAction, now, now}, args...)...)
		if err != nil {
			return fmt.Errorf("sign out the sessions that started with a way to sign in a change takes: %w", err)
		}
		count, err := result.RowsAffected()
		ended += count
		return err
	})
	if err != nil {
		return err
	}
	return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
		Action: "policy.sessions_ended", Target: target,
		Metadata: map[string]any{"people": len(affected), "count": ended, "reason": "sign_in_methods"},
	})
}

// guardPolicyChange runs change under both guards: for the people it newly
// requires two-factor sign-in of, and for those it takes a way to sign in
// from. The second is asked about first.
func (m *Manager) guardPolicyChange(ctx context.Context, tx *sql.Tx, twoFactor TwoFactorChoice, signIn SignInMethodsChoice, impact PolicyImpactChoice, actorUserID, actorSessionID string, now time.Time, target audit.Target, change func() error) error {
	return m.guardTwoFactor(ctx, tx, twoFactor, actorUserID, actorSessionID, now, target, func() error {
		return m.guardSignInMethods(ctx, tx, signIn, impact, actorUserID, actorSessionID, now, target, change)
	})
}

// firstPeopleByUsername names the first few of ids by username, as the
// other previews list people.
func firstPeopleByUsername(ctx context.Context, tx *sql.Tx, ids []string) ([]InstanceMFAPolicyPerson, error) {
	var people []InstanceMFAPolicyPerson
	err := inPeopleBatches(ids, func(placeholders string, args []any) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, username FROM users WHERE id IN (`+placeholders+`)`, args...)
		if err != nil {
			return fmt.Errorf("name the people a change leaves without a way to sign in: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var person InstanceMFAPolicyPerson
			if err := rows.Scan(&person.ID, &person.Username); err != nil {
				return err
			}
			people = append(people, person)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(people, func(i, j int) bool {
		left, right := strings.ToLower(people[i].Username), strings.ToLower(people[j].Username)
		if left != right {
			return left < right
		}
		return people[i].ID < people[j].ID
	})
	if len(people) > InstanceMFAPolicyPreviewLimit {
		people = people[:InstanceMFAPolicyPreviewLimit]
	}
	return people, nil
}

// CantSignInByPolicy counts the people whose policies leave out every way
// they have to sign in (the Users page's "Can't sign in"), by the policy
// that decides their ways to sign in: policy.DefaultID for the Default
// policy. A policy nobody is shut out by isn't in it.
func (m *Manager) CantSignInByPolicy(ctx context.Context, actorUserID string) (map[string]int, error) {
	counts := map[string]int{}
	err := m.readPolicies(ctx, actorUserID, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, administratorPeople+`
			SELECT people.sign_in_policy_id, COUNT(*) FROM people
			WHERE `+m.peopleCantSignIn()+` GROUP BY people.sign_in_policy_id`, sql.Named("now", m.clock.Now().UTC()))
		if err != nil {
			return fmt.Errorf("count the people who can't sign in, by policy: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var policyID string
			var count int
			if err := rows.Scan(&policyID, &count); err != nil {
				return err
			}
			counts[policyID] = count
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return counts, nil
}
