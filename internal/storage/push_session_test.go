package storage

import (
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"
)

func insertPushSession(t *testing.T, db *DB, id, userID string) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := db.Write().Exec(`
		INSERT INTO sessions (id, user_id, token_hash, auth_version, authentication_method, assurance_level,
			authenticated_at, last_used_at, idle_expires_at, absolute_expires_at, created_at)
		VALUES (?, ?, lower(hex(randomblob(32))), 1, 'password', 'single_factor', ?, ?, ?, ?, ?)`,
		id, userID, now, now, now.Add(time.Hour), now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
}

func revokePushSession(t *testing.T, db *DB, id string) {
	t.Helper()
	if _, err := db.Write().Exec(`UPDATE sessions SET revoked_at = CURRENT_TIMESTAMP, revocation_reason = 'logout' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
}

func pushDevice(name, userID, sessionID string) WebPushSubscription {
	return WebPushSubscription{Endpoint: "https://push.example/" + name, UserID: userID, SessionID: sessionID, P256DH: "synthetic-public", Auth: "synthetic-auth"}
}

// requirePushDevices checks which devices get userID's notifications.
func requirePushDevices(t *testing.T, db *DB, userID string, names ...string) {
	t.Helper()
	subs, err := db.ListWebPushSubscriptions(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	var got, want []string
	for _, sub := range subs {
		got = append(got, sub.Endpoint)
	}
	for _, name := range names {
		want = append(want, "https://push.example/"+name)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("devices of %s = %v, want %v", userID, got, want)
	}
	if count, err := db.CountWebPushSubscriptions(t.Context(), userID); err != nil || count != len(want) {
		t.Fatalf("CountWebPushSubscriptions(%s) = %d, %v, want %d", userID, count, err, len(want))
	}
}

func newPushSessionDB(t *testing.T) *DB {
	t.Helper()
	db := newContactsTestDB(t)
	for _, user := range []string{"alice", "bob"} {
		if _, err := db.Write().Exec(`INSERT INTO users (id, username, username_normalized) VALUES (?, ?, ?)`, user, user, user); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// A device gets notifications while its sign-in stands. Its session running
// out of time doesn't end that; signing it out and raising the person's
// sign-in version do.
func TestWebPushEndsWithTheSignIn(t *testing.T) {
	db := newPushSessionDB(t)
	for _, name := range []string{"laptop", "phone", "tablet"} {
		insertPushSession(t, db, name, "alice")
		if err := db.SaveWebPushSubscription(t.Context(), pushDevice(name, "alice", name)); err != nil {
			t.Fatal(err)
		}
	}
	insertPushSession(t, db, "bob-laptop", "bob")
	// Without sign-in, there is no session.
	for _, device := range []WebPushSubscription{pushDevice("bob-laptop", "bob", "bob-laptop"), pushDevice("bob-open", "bob", "")} {
		if err := db.SaveWebPushSubscription(t.Context(), device); err != nil {
			t.Fatal(err)
		}
	}
	requirePushDevices(t, db, "alice", "laptop", "phone", "tablet")

	revokePushSession(t, db, "phone")
	requirePushDevices(t, db, "alice", "laptop", "tablet")
	if _, err := db.Write().Exec(`UPDATE sessions SET idle_expires_at = '2020-01-01 00:00:00+00:00' WHERE id = 'tablet'`); err != nil {
		t.Fatal(err)
	}
	requirePushDevices(t, db, "alice", "laptop", "tablet")
	if _, err := db.Write().Exec(`DELETE FROM sessions WHERE id = 'tablet'`); err != nil {
		t.Fatal(err)
	}
	requirePushDevices(t, db, "alice", "laptop", "tablet")
	if others, err := db.OtherWebPushDevices(t.Context(), "alice", "laptop"); err != nil || !others {
		t.Fatalf("other devices beside the laptop = %t, %v", others, err)
	}

	if _, err := db.Write().Exec(`UPDATE users SET auth_version = auth_version + 1 WHERE id = 'alice'`); err != nil {
		t.Fatal(err)
	}
	requirePushDevices(t, db, "alice")
	if others, err := db.OtherWebPushDevices(t.Context(), "alice", ""); err != nil || others {
		t.Fatalf("other devices after the sign-in version was raised = %t, %v", others, err)
	}
	requirePushDevices(t, db, "bob", "bob-laptop", "bob-open")
}

// A request that was let in just before its session was signed out doesn't
// register the device again.
func TestWebPushRefusesASignedOutSession(t *testing.T) {
	db := newPushSessionDB(t)
	insertPushSession(t, db, "phone", "alice")
	insertPushSession(t, db, "bob-phone", "bob")
	revokePushSession(t, db, "phone")
	for _, session := range []string{"phone", "bob-phone", "unknown"} {
		if err := db.SaveWebPushSubscription(t.Context(), pushDevice("phone", "alice", session)); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("saved with session %q: %v", session, err)
		}
	}
	requirePushDevices(t, db, "alice")
}

// The next person to sign in to a shared browser gets their own
// notifications there, once the one before has signed out.
func TestWebPushMovesToTheNextPersonAfterSignOut(t *testing.T) {
	db := newPushSessionDB(t)
	insertPushSession(t, db, "alice-session", "alice")
	insertPushSession(t, db, "bob-session", "bob")
	if err := db.SaveWebPushSubscription(t.Context(), pushDevice("shared", "alice", "alice-session")); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveWebPushSubscription(t.Context(), pushDevice("shared", "bob", "bob-session")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("took over a device in use: %v", err)
	}
	requirePushDevices(t, db, "alice", "shared")
	revokePushSession(t, db, "alice-session")
	if err := db.SaveWebPushSubscription(t.Context(), pushDevice("shared", "bob", "bob-session")); err != nil {
		t.Fatal(err)
	}
	requirePushDevices(t, db, "alice")
	requirePushDevices(t, db, "bob", "shared")
}

func TestMigrateV174ToV175TiesNotificationDevicesToASignIn(t *testing.T) {
	db := newPushSessionDB(t)
	insertPushSession(t, db, "phone", "alice")
	if err := db.SaveWebPushSubscription(t.Context(), pushDevice("phone", "alice", "phone")); err != nil {
		t.Fatal(err)
	}
	migrationFixtureSQL(t, db, `ALTER TABLE web_push_subscriptions DROP COLUMN session_id`)
	migrationFixtureSQL(t, db, `ALTER TABLE web_push_subscriptions DROP COLUMN auth_version`)
	migrationFixtureSQL(t, db, `DELETE FROM schema_version`)
	migrationFixtureSQL(t, db, `INSERT INTO schema_version(version) VALUES(174)`)
	if err := migrateV174ToV175(db.Write()); err != nil {
		t.Fatal(err)
	}
	requireVersion := func(q interface {
		QueryRow(string, ...any) *sql.Row
	}) {
		t.Helper()
		var version int
		if err := q.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 175 {
			t.Fatalf("version = %d, %v", version, err)
		}
	}
	requireVersion(db.Read())
	// Nothing tells whether the phone is still signed in, until it registers
	// again.
	requirePushDevices(t, db, "alice")
	if err := db.SaveWebPushSubscription(t.Context(), pushDevice("phone", "alice", "phone")); err != nil {
		t.Fatal(err)
	}
	requirePushDevices(t, db, "alice", "phone")
	// Running it again on what it made keeps what was registered since.
	migrationFixtureSQL(t, db, `DELETE FROM schema_version`)
	for range 2 {
		if err := migrateV174ToV175(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	requireVersion(db.Read())
	requirePushDevices(t, db, "alice", "phone")

	// A database without notification devices only gets its version.
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	for _, query := range []string{
		`CREATE TABLE schema_version (version INTEGER PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO schema_version (version) VALUES (174)`,
	} {
		if _, err := raw.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV174ToV175(raw); err != nil {
		t.Fatal(err)
	}
	requireVersion(raw)
}
