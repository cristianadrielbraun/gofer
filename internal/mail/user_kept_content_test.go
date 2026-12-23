package mail

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// keptContentMail syncs alice's Gmail account and adds, beside the synced
// message m1, the messages named in ages: each a copy of m1 under its own
// Gmail id, received that long ago, in the Inbox or, for names starting with
// "trash", in Trash. It returns the local ids by Gmail id.
func keptContentMail(t *testing.T, f *userGmailFixture, ages map[string]time.Duration) map[string]int64 {
	t.Helper()
	if err := f.worker.Sync(t.Context(), "alice", f.ids["alice"]); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{"m1": f.messageID(t, "alice", "m1")}
	account := f.ids["alice"]
	f.local(t, "alice", func(db *storage.DB) error {
		var inbox string
		if err := db.Read().QueryRow(`SELECT folder_id FROM message_folder_state WHERE message_id = ? AND folder_id IN (SELECT id FROM folders WHERE role = 'inbox')`, ids["m1"]).Scan(&inbox); err != nil {
			return err
		}
		if _, err := db.Write().Exec(`INSERT INTO folders(id, account_id, remote_id, provider_remote_id, name, role) VALUES (?, ?, 'TRASH', 'TRASH', 'Trash', 'trash')`, account+"-trash", account); err != nil {
			return err
		}
		for name, age := range ages {
			folder := inbox
			if len(name) >= 5 && name[:5] == "trash" {
				folder = account + "-trash"
			}
			received := time.Now().Add(-age).UTC().Format("2006-01-02 15:04:05")
			result, err := db.Write().Exec(`INSERT INTO messages(account_id, internet_message_id, subject, from_email, date_received, size_bytes)
				VALUES (?, ?, 'Lunch on Friday?', 'sender@mail.test', ?, 2000)`, account, "<"+name+"@mail.test>", received)
			if err != nil {
				return err
			}
			id, _ := result.LastInsertId()
			if _, err := db.Write().Exec(`INSERT INTO message_folder_state(message_id, folder_id, remote_message_id) VALUES (?, ?, ?)`, id, folder, name); err != nil {
				return err
			}
			ids[name] = id
		}
		return nil
	})
	return ids
}

func (f *userGmailFixture) setKeepContent(t *testing.T, level models.KeepContent) {
	t.Helper()
	f.local(t, "alice", func(db *storage.DB) error {
		return db.SetAccountKeepMailGuarded(t.Context(), "alice", f.ids["alice"], storage.KeepMailChange{Level: new(level)}, nil)
	})
}

func (f *userGmailFixture) kept(t *testing.T, id int64) bool {
	t.Helper()
	var raw sql.NullString
	f.local(t, "alice", func(db *storage.DB) error {
		return db.Read().QueryRow(`SELECT raw_path FROM messages WHERE id = ?`, id).Scan(&raw)
	})
	return raw.String != ""
}

// The level decides what is downloaded: nothing when opened, the window's
// mail for "last N days", and all of it otherwise, never Spam or Trash.
func TestKeepContentDownloadsWhatTheLevelKeeps(t *testing.T) {
	f := newUserGmailFixture(t)
	day := 24 * time.Hour
	ids := keptContentMail(t, f, map[string]time.Duration{"k-new": day, "k-old": 60 * day, "trash-new": day})
	account := f.ids["alice"]

	result, err := f.worker.KeepContent(t.Context(), "alice", account)
	if err != nil || result.Downloaded != 0 || f.api.count("alice", "/users/me/messages/k-new", "raw") != 0 {
		t.Fatalf("when opened: %+v (%v), want nothing downloaded", result, err)
	}

	f.setKeepContent(t, models.KeepContentDays(30))
	events := f.worker.events.SubscribeFor(SubscribeOptions{UserID: "alice", Types: []EventType{EventKeptContent}})
	defer events.Close()
	result, err = f.worker.KeepContent(t.Context(), "alice", account)
	if err != nil || result.Downloaded != 1 || !f.kept(t, ids["k-new"]) || f.kept(t, ids["k-old"]) || f.kept(t, ids["trash-new"]) {
		t.Fatalf("last 30 days: %+v (%v), want only k-new downloaded", result, err)
	}
	if !result.Progress.Done() || result.Progress.Kept != 1 {
		t.Fatalf("last 30 days progress %+v, want 1 of 1", result.Progress)
	}
	select {
	case <-events.Ready():
		var last Event
		for _, event := range events.Take() {
			last = event
		}
		if last.AccountID != account || last.Current != 1 || last.Total != 1 || last.Payload["running"] != false {
			t.Fatalf("last progress event %+v, want 1 of 1 and finished", last)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no progress event")
	}

	f.setKeepContent(t, models.KeepContentAll)
	result, err = f.worker.KeepContent(t.Context(), "alice", account)
	if err != nil || result.Downloaded != 2 || !f.kept(t, ids["k-old"]) || !f.kept(t, ids["m1"]) || f.kept(t, ids["trash-new"]) {
		t.Fatalf("everything: %+v (%v), want k-old and m1 downloaded, Trash left", result, err)
	}
	// Already kept mail isn't downloaded again.
	if f.api.count("alice", "/users/me/messages/k-new", "raw") != 1 {
		t.Fatal("kept message downloaded twice")
	}

	f.local(t, "alice", func(db *storage.DB) error {
		return db.SetFolderKeepContent(t.Context(), "alice", account, account+"-trash", models.FolderKeepContentOn)
	})
	result, err = f.worker.KeepContent(t.Context(), "alice", account)
	if err != nil || result.Downloaded != 1 || !f.kept(t, ids["trash-new"]) {
		t.Fatalf("Trash switched on: %+v (%v), want its message downloaded", result, err)
	}
}

// A message the server no longer has is tried again after a week, not on
// every run, and doesn't stop the rest.
func TestKeepContentRemembersFailures(t *testing.T) {
	f := newUserGmailFixture(t)
	ids := keptContentMail(t, f, map[string]time.Duration{"k-new": time.Hour})
	f.setKeepContent(t, models.KeepContentAll)
	f.api.change("alice", func(s *routedGmailState) { s.missing = true })
	result, err := f.worker.KeepContent(t.Context(), "alice", f.ids["alice"])
	if err != nil || result.Downloaded != 0 || result.Failed != 2 || result.Stopped {
		t.Fatalf("missing on the server: %+v (%v), want both failed", result, err)
	}
	var retryAt time.Time
	f.local(t, "alice", func(db *storage.DB) error {
		return db.Read().QueryRow(`SELECT retry_at FROM kept_content_failures WHERE message_id = ?`, ids["k-new"]).Scan(&retryAt)
	})
	if retryAt.Before(time.Now().Add(6 * 24 * time.Hour)) {
		t.Fatalf("missing message retried at %v, want in a week", retryAt)
	}
	f.api.change("alice", func(s *routedGmailState) { s.missing = false })
	if result, err := f.worker.KeepContent(t.Context(), "alice", f.ids["alice"]); err != nil || result.Downloaded != 0 || result.Failed != 0 {
		t.Fatalf("second run: %+v (%v), want failed mail left until its time", result, err)
	}
	if f.api.count("alice", "/users/me/messages/k-new", "raw") != 1 {
		t.Fatal("failed message downloaded again before its time")
	}
}

// Temporary failures in a row end the run early, each waiting a while
// before it is tried again; the next run goes on with what's left.
func TestKeepContentStopsAfterFailuresInARow(t *testing.T) {
	f := newUserGmailFixture(t)
	ages := map[string]time.Duration{}
	for _, name := range []string{"k1", "k2", "k3", "k4", "k5", "k6", "k7"} {
		ages[name] = time.Hour
	}
	keptContentMail(t, f, ages)
	f.setKeepContent(t, models.KeepContentAll)
	f.api.change("alice", func(s *routedGmailState) { s.rawMode = "invalid" })
	result, err := f.worker.KeepContent(t.Context(), "alice", f.ids["alice"])
	if err != nil || !result.Stopped || result.Failed != keptContentFailuresInARow {
		t.Fatalf("failing server: %+v (%v), want stopped after %d", result, err, keptContentFailuresInARow)
	}
	var waiting int
	f.local(t, "alice", func(db *storage.DB) error {
		return db.Read().QueryRow(`SELECT COUNT(*) FROM kept_content_failures WHERE retry_at > ? AND retry_at < ?`,
			time.Now().UTC().Format("2006-01-02 15:04:05"), time.Now().Add(time.Hour).UTC().Format("2006-01-02 15:04:05")).Scan(&waiting)
	})
	if waiting != keptContentFailuresInARow {
		t.Fatalf("%d failures wait a short while, want %d", waiting, keptContentFailuresInARow)
	}
	f.api.change("alice", func(s *routedGmailState) { s.rawMode = "" })
	result, err = f.worker.KeepContent(t.Context(), "alice", f.ids["alice"])
	if err != nil || result.Downloaded != 8-keptContentFailuresInARow || result.Progress.Failed != keptContentFailuresInARow {
		t.Fatalf("next run: %+v (%v), want the rest downloaded", result, err)
	}
}

// A request runs in the background, once per account however often it is
// asked for, and again when asked while running.
func TestRequestKeptContentRunsInTheBackground(t *testing.T) {
	f := newUserGmailFixture(t)
	ids := keptContentMail(t, f, map[string]time.Duration{"k-new": time.Hour})
	f.setKeepContent(t, models.KeepContentAll)
	f.worker.RequestKeptContent("alice", f.ids["alice"]) // No background service: nothing.
	f.worker.StartKeptContent()
	for range 3 {
		f.worker.RequestKeptContent("alice", f.ids["alice"])
	}
	deadline := time.Now().Add(10 * time.Second)
	for !f.kept(t, ids["k-new"]) || !f.kept(t, ids["m1"]) {
		if time.Now().After(deadline) {
			t.Fatal("background run never kept the mail")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := f.api.count("alice", "/users/me/messages/k-new", "raw"); n != 1 {
		t.Fatalf("k-new downloaded %d times, want once", n)
	}
}

// Runs the person asked for end with one done event for their pages, after
// the last of them; runs after a sync end without one.
func TestRequestKeptContentForUserSaysWhenDone(t *testing.T) {
	f := newUserGmailFixture(t)
	keptContentMail(t, f, map[string]time.Duration{"k-new": time.Hour})
	f.setKeepContent(t, models.KeepContentAll)
	account := f.ids["alice"]
	events := f.worker.Events().Subscribe()
	defer f.worker.Events().Unsubscribe(events)
	f.worker.StartKeptContent()
	// Waits for a run to end, and returns the done events sent until then.
	runEnds := func() []Event {
		t.Helper()
		var done []Event
		deadline := time.After(10 * time.Second)
		for {
			select {
			case event := <-events:
				if event.Type == EventKeptContentDone {
					done = append(done, event)
				}
				if event.Type == EventKeptContent && event.Payload["running"] == false {
					// The done event follows its run's last progress.
					time.Sleep(100 * time.Millisecond)
					for len(events) > 0 {
						if event := <-events; event.Type == EventKeptContentDone {
							done = append(done, event)
						}
					}
					return done
				}
			case <-deadline:
				t.Fatal("run never ended")
			}
		}
	}

	f.worker.RequestKeptContent("alice", account)
	if done := runEnds(); len(done) != 0 {
		t.Fatalf("a run after a sync sent %d done events, want none", len(done))
	}
	for range 3 {
		f.worker.RequestKeptContentForUser("alice", account)
	}
	done := runEnds()
	for len(done) == 0 || f.worker.KeptContentRunning("alice", account) {
		done = append(done, runEnds()...)
	}
	if len(done) != 1 {
		t.Fatalf("%d done events, want one", len(done))
	}
	p := done[0].Payload
	if done[0].UserID != "alice" || done[0].AccountID != account || p["account_name"] == "" || p["keeps_ahead"] != true || p["kept"] != p["wanted"] || p["failed"] != false {
		t.Fatalf("done event %+v", done[0])
	}
}

// Mail over the size limit waits to be opened, unless the person asks for it
// once; what that run downloads stays while the level keeps it.
func TestKeepContentDownloadsMailOverTheLimitWhenAsked(t *testing.T) {
	f := newUserGmailFixture(t)
	ids := keptContentMail(t, f, map[string]time.Duration{"k-big": time.Hour})
	account := f.ids["alice"]
	f.local(t, "alice", func(db *storage.DB) error {
		_, err := db.Write().Exec(`UPDATE messages SET size_bytes = ? WHERE id = ?`, 25<<20+1, ids["k-big"])
		return err
	})
	if err := f.worker.DownloadKeptContentOverLimit(t.Context(), "alice", account); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("over the limit while keeping only opened mail: %v, want sql.ErrNoRows", err)
	}
	f.setKeepContent(t, models.KeepContentAll)
	result, err := f.worker.KeepContent(t.Context(), "alice", account)
	if err != nil || f.kept(t, ids["k-big"]) || result.Progress.TooBig != 1 {
		t.Fatalf("usual run: %+v (%v), want k-big left over the limit", result, err)
	}
	f.worker.StartKeptContent()
	if err := f.worker.DownloadKeptContentOverLimit(t.Context(), "alice", account); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !f.kept(t, ids["k-big"]) || f.worker.KeptContentRunning("alice", account) {
		if time.Now().After(deadline) {
			t.Fatal("the run over the limit never kept k-big")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if result, err = f.worker.KeepContent(t.Context(), "alice", account); err != nil || !f.kept(t, ids["k-big"]) || result.Removed != 0 {
		t.Fatalf("next usual run: %+v (%v), want k-big still kept", result, err)
	}
	// Downloaded on its own, it goes once the level no longer keeps it.
	f.setKeepContent(t, models.KeepContentWhenOpened)
	if _, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || f.kept(t, ids["k-big"]) {
		t.Fatalf("back to when opened: %v, want k-big removed", err)
	}
}

// A message whose body was stored without its original, as older versions
// sometimes did, is downloaded again so its attachments can be given. What
// happens to it when the level is lowered depends on who had opened it, not
// on the body having been there.
func TestKeepContentCompletesBodiesWithoutTheirOriginal(t *testing.T) {
	f := newUserGmailFixture(t)
	ids := keptContentMail(t, f, map[string]time.Duration{"k-opened": time.Hour, "k-body": time.Hour})
	f.local(t, "alice", func(db *storage.DB) error {
		for _, name := range []string{"k-opened", "k-body"} {
			if _, err := db.Write().Exec(`UPDATE messages SET body_text_path = '/files/old-body.txt' WHERE id = ?`, ids[name]); err != nil {
				return err
			}
		}
		return db.MarkOpened(t.Context(), ids["k-opened"], time.Now())
	})
	f.setKeepContent(t, models.KeepContentAll)
	result, err := f.worker.KeepContent(t.Context(), "alice", f.ids["alice"])
	if err != nil || !f.kept(t, ids["k-opened"]) || !f.kept(t, ids["k-body"]) || !result.Progress.Done() {
		t.Fatalf("bodies without original: %+v (%v), want them downloaded", result, err)
	}
	f.setKeepContent(t, models.KeepContentWhenOpened)
	if result, err := f.worker.KeepContent(t.Context(), "alice", f.ids["alice"]); err != nil || !f.kept(t, ids["k-opened"]) || f.kept(t, ids["k-body"]) || f.kept(t, ids["m1"]) {
		t.Fatalf("turned off: %+v (%v), want only k-opened kept", result, err)
	}
}

// Lowering the level removes only what Gofer downloaded on its own; what the
// person opened stays, as before keeping mail existed.
func TestKeepContentRemovesOnlyWhatItDownloadedItself(t *testing.T) {
	f := newUserGmailFixture(t)
	day := 24 * time.Hour
	ids := keptContentMail(t, f, map[string]time.Duration{"k-new": day, "k-old": 60 * day, "k-read": 60 * day})
	account := f.ids["alice"]
	f.setKeepContent(t, models.KeepContentAll)
	if result, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || result.Downloaded != 4 {
		t.Fatalf("everything: %+v (%v), want all four downloaded", result, err)
	}
	// The person reads one old message, already on disk.
	if err := f.worker.EnsureBody(t.Context(), "alice", ids["k-read"]); err != nil {
		t.Fatal(err)
	}

	f.setKeepContent(t, models.KeepContentDays(30))
	result, err := f.worker.KeepContent(t.Context(), "alice", account)
	if err != nil || result.Removed != 2 || result.Downloaded != 0 {
		t.Fatalf("last 30 days: %+v (%v), want k-old and m1 removed", result, err)
	}
	for name, want := range map[string]bool{"k-new": true, "k-read": true, "k-old": false, "m1": false} {
		if got := f.kept(t, ids[name]); got != want {
			t.Errorf("last 30 days: %s kept = %v, want %v", name, got, want)
		}
	}

	f.setKeepContent(t, models.KeepContentWhenOpened)
	result, err = f.worker.KeepContent(t.Context(), "alice", account)
	if err != nil || result.Removed != 1 || f.kept(t, ids["k-new"]) || !f.kept(t, ids["k-read"]) {
		t.Fatalf("when opened: %+v (%v), want k-new removed and k-read kept", result, err)
	}

	// Opening a removed message downloads it again, and it stays.
	if err := f.worker.EnsureBody(t.Context(), "alice", ids["k-old"]); err != nil || !f.kept(t, ids["k-old"]) {
		t.Fatalf("opening a removed message: %v", err)
	}
	if result, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || result.Removed != 0 || !f.kept(t, ids["k-old"]) {
		t.Fatalf("after opening: %+v (%v), want it kept", result, err)
	}
}

func TestMailServerUnreachable(t *testing.T) {
	refused := fmt.Errorf("fetch body: %w", &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)})
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{"connection refused", refused, true},
		{"no such host", fmt.Errorf("dial: %w", &net.DNSError{Err: "no such host", Name: "imap.example.test"}), true},
		{"timeout", fmt.Errorf("read: %w", context.DeadlineExceeded), true},
		{"connection dropped", fmt.Errorf("read: %w", io.ErrUnexpectedEOF), true},
		{"Gmail down", &providerAPIError{StatusCode: http.StatusServiceUnavailable}, true},
		{"Gmail refused", &providerAPIError{StatusCode: http.StatusNotFound}, false},
		{"JMAP gateway", fmt.Errorf("download: %w", &jmap.HTTPError{StatusCode: http.StatusBadGateway}), true},
		{"JMAP refused", &jmap.HTTPError{StatusCode: http.StatusForbidden}, false},
		{"message gone", sql.ErrNoRows, false},
		{"server said no", errors.New("NO [NONEXISTENT] no such message"), false},
		{"none", nil, false},
	} {
		if got := MailServerUnreachable(test.err); got != test.want {
			t.Errorf("%s: %v, want %v", test.name, got, test.want)
		}
	}
}

// Whether the level keeps a message ahead decides if a failed download
// suggests keeping mail on the server.
func TestKeepsMessageAhead(t *testing.T) {
	f := newUserGmailFixture(t)
	ids := keptContentMail(t, f, map[string]time.Duration{"k-new": time.Hour, "k-old": 60 * 24 * time.Hour, "trash-new": time.Hour})
	account := f.ids["alice"]
	keeps := func(name string) bool {
		t.Helper()
		got, err := f.worker.KeepsMessageAhead(t.Context(), "alice", account, ids[name])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if keeps("k-new") {
		t.Fatal("kept ahead while keeping only opened mail")
	}
	f.setKeepContent(t, models.KeepContent("days:30"))
	if !keeps("k-new") || keeps("k-old") || keeps("trash-new") {
		t.Fatalf("last 30 days: new %v, old %v, trash %v; want only the new one", keeps("k-new"), keeps("k-old"), keeps("trash-new"))
	}
	if _, err := f.worker.KeepsMessageAhead(t.Context(), "bob", account, ids["k-new"]); err == nil {
		t.Fatal("another person's account answered")
	}
}

// keepPolicy gives alice a policy with values, by setting key, and makes
// the policies be read again.
func (f *userGmailFixture) keepPolicy(t *testing.T, values map[string]string) {
	t.Helper()
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, []any{policy.DefaultID}},
		{`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-keep', 'Keep', 'keep', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, nil},
		{`INSERT OR IGNORE INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-keep', 'user', 'alice', CURRENT_TIMESTAMP)`, nil},
	}
	for key, value := range values {
		statements = append(statements, struct {
			query string
			args  []any
		}{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-keep', ?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(policy_id, setting_key) DO UPDATE SET value_json = excluded.value_json`, []any{key, value}})
	}
	statements = append(statements, struct {
		query string
		args  []any
	}{`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, []any{directory.RevisionPolicy}})
	for _, statement := range statements {
		if _, err := f.system.Write().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// An administrator's policies limit how much is kept: a level above theirs
// keeps only as much, what was kept beyond it is removed, a higher level
// can't be chosen, and their size limit and "download anyway" apply.
// Someone without the policy isn't limited.
func TestKeepContentFollowsThePolicies(t *testing.T) {
	f := newUserGmailFixture(t)
	day := 24 * time.Hour
	ids := keptContentMail(t, f, map[string]time.Duration{"k-new": day, "k-old": 60 * day, "k-big": day})
	account := f.ids["alice"]
	f.setKeepContent(t, models.KeepContentAll)
	if _, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || !f.kept(t, ids["k-old"]) {
		t.Fatalf("everything without a policy: %v, old kept %v", err, f.kept(t, ids["k-old"]))
	}

	f.keepPolicy(t, map[string]string{
		policy.MaxKeepContent.Key:            `"days:30"`,
		policy.KeepContentMaxMessageSize.Key: `1`,
		policy.KeepContentOverLimit.Key:      `false`,
	})
	level, limits, err := f.worker.KeepLevel(t.Context(), "alice", account)
	if err != nil || level != models.KeepContentDays(30) || limits.MaxMessageBytes != 1<<20 || limits.OverLimit {
		t.Fatalf("limited level %q %+v (%v), want the last 30 days, 1 MB, no downloads over it", level, limits, err)
	}
	result, err := f.worker.KeepContent(t.Context(), "alice", account)
	// m1 is from before the last 30 days too.
	if err != nil || result.Removed != 2 || f.kept(t, ids["k-old"]) || f.kept(t, ids["m1"]) || !f.kept(t, ids["k-new"]) {
		t.Fatalf("limited to 30 days: %+v (%v), want only the older messages removed", result, err)
	}
	status, err := f.worker.KeptContentStatus(t.Context(), "alice", account)
	if err != nil || status.Level != models.KeepContentDays(30) || status.MaxBytes != 1<<20 {
		t.Fatalf("status %+v (%v), want the last 30 days up to 1 MB", status, err)
	}
	// Downloading set the message's real size.
	f.local(t, "alice", func(db *storage.DB) error {
		_, err := db.Write().Exec(`UPDATE messages SET size_bytes = ? WHERE id = ?`, 2<<20, ids["k-big"])
		return err
	})
	if keeps, err := f.worker.KeepsMessageAhead(t.Context(), "alice", account, ids["k-big"]); err != nil || keeps {
		t.Fatalf("a 2 MB message under a 1 MB limit kept ahead: %v (%v)", keeps, err)
	}
	if err := f.worker.SetKeepMail(t.Context(), "alice", account, storage.KeepMailChange{Level: new(models.KeepContentDays(90))}); !errors.Is(err, ErrKeepContentNotAllowed) {
		t.Fatalf("choosing 90 days over a 30-day limit: %v, want ErrKeepContentNotAllowed", err)
	}
	if err := f.worker.DownloadKeptContentOverLimit(t.Context(), "alice", account); !errors.Is(err, ErrKeepContentOverLimitOff) {
		t.Fatalf("downloading over the limit when not allowed: %v, want ErrKeepContentOverLimitOff", err)
	}
	if err := f.worker.SetKeepMail(t.Context(), "alice", account, storage.KeepMailChange{Level: new(models.KeepContentWhenOpened)}); err != nil {
		t.Fatalf("choosing less than the limit: %v", err)
	}
	if bob, err := f.worker.KeepContentLimits(t.Context(), "bob"); err != nil || bob.MaxLevel != models.KeepContentAll || bob.MaxMessageBytes != 25<<20 || !bob.OverLimit {
		t.Fatalf("bob's limits %+v (%v), want none", bob, err)
	}
}

// Only runs that download mail are reported, each once, with its progress
// and its end; the runs after every sync with nothing to do aren't.
func TestKeepContentReportsRunsThatDownload(t *testing.T) {
	f := newUserGmailFixture(t)
	keptContentMail(t, f, map[string]time.Duration{"k-new": time.Hour})
	account := f.ids["alice"]
	var started, progressed, finished int
	var lastKept, lastWanted int
	var end error
	f.worker.OnKeptContentRun(func(owner, accountID string) (func(int, int), func(error)) {
		if owner != "alice" || accountID != account {
			t.Errorf("run reported for %s/%s", owner, accountID)
		}
		started++
		return func(kept, wanted int) { progressed++; lastKept, lastWanted = kept, wanted }, func(err error) { finished++; end = err }
	})
	if _, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || started != 0 {
		t.Fatalf("keeping only opened mail: %v, %d runs reported", err, started)
	}
	f.setKeepContent(t, models.KeepContentAll)
	if _, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil {
		t.Fatal(err)
	}
	if started != 1 || finished != 1 || end != nil || progressed == 0 || lastKept != 2 || lastWanted != 2 {
		t.Fatalf("download run: %d started, %d progress (%d of %d), %d finished (%v), want one run to 2 of 2", started, progressed, lastKept, lastWanted, finished, end)
	}
	if _, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || started != 1 {
		t.Fatalf("a run with everything kept: %v, %d runs reported, want still 1", err, started)
	}
}

func (f *userGmailFixture) setKeepOpened(t *testing.T, choice models.KeepOpened) {
	t.Helper()
	f.local(t, "alice", func(db *storage.DB) error {
		return db.SetAccountKeepMailGuarded(t.Context(), "alice", f.ids["alice"], storage.KeepMailChange{Opened: new(choice)}, nil)
	})
}

// openedAgo makes alice's message count as last opened that long ago.
func (f *userGmailFixture) openedAgo(t *testing.T, id int64, ago time.Duration) {
	t.Helper()
	f.local(t, "alice", func(db *storage.DB) error {
		result, err := db.Write().Exec(`UPDATE opened_messages SET opened_at = ? WHERE message_id = ?`, time.Now().Add(-ago).UTC().Format("2006-01-02 15:04:05"), id)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("message %d has no date (%v)", id, err)
		}
		return nil
	})
}

// listed is where a message's content on disk is listed: "opened", "found",
// "ahead" or, for one without content, nowhere.
func (f *userGmailFixture) listed(t *testing.T, id int64) string {
	t.Helper()
	var where string
	f.local(t, "alice", func(db *storage.DB) error {
		return db.Read().QueryRow(`SELECT COALESCE((SELECT 'ahead' FROM kept_ahead_messages WHERE message_id = m.id), '')
			|| COALESCE((SELECT CASE found WHEN 1 THEN 'found' ELSE 'opened' END FROM opened_messages WHERE message_id = m.id), '')
			FROM messages m WHERE m.id = ?`, id).Scan(&where)
	})
	return where
}

// Mail the person opened goes from disk once they haven't opened it for
// longer than the account keeps it, and downloads again when they do. By
// default it always stays.
func TestKeepContentRemovesMailNotOpenedForAWhile(t *testing.T) {
	f := newUserGmailFixture(t)
	day := 24 * time.Hour
	ids := keptContentMail(t, f, map[string]time.Duration{"k-long-ago": 90 * day, "k-lately": 90 * day})
	account := f.ids["alice"]
	for _, name := range []string{"k-long-ago", "k-lately"} {
		if err := f.worker.EnsureBody(t.Context(), "alice", ids[name]); err != nil {
			t.Fatal(err)
		}
	}
	f.openedAgo(t, ids["k-long-ago"], 31*day)
	f.openedAgo(t, ids["k-lately"], 29*day)
	if result, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || result.Removed != 0 {
		t.Fatalf("always kept: %+v (%v), want nothing removed", result, err)
	}

	f.setKeepOpened(t, models.KeepOpenedDays(30))
	result, err := f.worker.KeepContent(t.Context(), "alice", account)
	if err != nil || result.Removed != 1 || f.kept(t, ids["k-long-ago"]) || !f.kept(t, ids["k-lately"]) {
		t.Fatalf("30 days: %+v (%v), want only k-long-ago removed", result, err)
	}
	if err := f.worker.EnsureBody(t.Context(), "alice", ids["k-long-ago"]); err != nil || !f.kept(t, ids["k-long-ago"]) {
		t.Fatalf("opening a removed message: %v", err)
	}
	if result, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || result.Removed != 0 || !f.kept(t, ids["k-long-ago"]) {
		t.Fatalf("after opening it again: %+v (%v), want it kept", result, err)
	}
}

// A level that keeps mail ahead keeps it however long ago it was opened, and
// doesn't download again and again what the other choice removes.
func TestKeepContentLevelKeepsMailNotOpenedForAWhile(t *testing.T) {
	f := newUserGmailFixture(t)
	day := 24 * time.Hour
	ids := keptContentMail(t, f, map[string]time.Duration{"k-new": 40 * day, "k-old": 100 * day})
	account := f.ids["alice"]
	for _, name := range []string{"k-new", "k-old"} {
		if err := f.worker.EnsureBody(t.Context(), "alice", ids[name]); err != nil {
			t.Fatal(err)
		}
		f.openedAgo(t, ids[name], 35*day)
	}
	f.setKeepContent(t, models.KeepContentDays(90))
	f.setKeepOpened(t, models.KeepOpenedDays(30))
	result, err := f.worker.KeepContent(t.Context(), "alice", account)
	// m1, which was never opened, is from the last 90 days too.
	if err != nil || result.Removed != 1 || result.Downloaded != 1 || !f.kept(t, ids["k-new"]) || f.kept(t, ids["k-old"]) || !f.kept(t, ids["m1"]) {
		t.Fatalf("last 90 days: %+v (%v), want k-old removed and m1 downloaded", result, err)
	}
	if result, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || result.Removed != 0 || result.Downloaded != 0 {
		t.Fatalf("next run: %+v (%v), want nothing to do", result, err)
	}
}

// Resting the pointer on a message downloads it without counting as opening
// it: it goes with the level that keeps it, or else some time after.
func TestPrefetchedMailDoesNotCountAsOpened(t *testing.T) {
	f := newUserGmailFixture(t)
	day := 24 * time.Hour
	ids := keptContentMail(t, f, map[string]time.Duration{"k-new": day, "k-old": 60 * day, "k-read": 60 * day})
	account := f.ids["alice"]
	f.setKeepContent(t, models.KeepContentDays(30))
	for _, name := range []string{"k-new", "k-old", "k-read"} {
		if err := f.worker.PrefetchBody(t.Context(), "alice", ids[name]); err != nil || !f.kept(t, ids[name]) {
			t.Fatalf("prefetch %s: %v", name, err)
		}
	}
	if got := [2]string{f.listed(t, ids["k-new"]), f.listed(t, ids["k-old"])}; got != [2]string{"ahead", ""} {
		t.Fatalf("listed %q, want only the one the level keeps, as downloaded ahead", got)
	}
	// Then they read one, already on disk, and point at it again.
	if err := f.worker.EnsureBody(t.Context(), "alice", ids["k-read"]); err != nil {
		t.Fatal(err)
	}
	if err := f.worker.PrefetchBody(t.Context(), "alice", ids["k-read"]); err != nil {
		t.Fatal(err)
	}

	f.setKeepContent(t, models.KeepContentWhenOpened)
	f.setKeepOpened(t, models.KeepOpenedDays(30))
	result, err := f.worker.KeepContent(t.Context(), "alice", account)
	if err != nil || result.Removed != 1 || f.kept(t, ids["k-new"]) || !f.kept(t, ids["k-old"]) || !f.kept(t, ids["k-read"]) {
		t.Fatalf("when opened: %+v (%v), want only k-new removed", result, err)
	}
	if got := [2]string{f.listed(t, ids["k-old"]), f.listed(t, ids["k-read"])}; got != [2]string{"found", "opened"} {
		t.Fatalf("listed %q, want k-old found and k-read opened", got)
	}
	f.openedAgo(t, ids["k-old"], 31*day)
	if result, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || result.Removed != 1 || f.kept(t, ids["k-old"]) || !f.kept(t, ids["k-read"]) {
		t.Fatalf("a month after it was found: %+v (%v), want k-old removed", result, err)
	}
}

// Opening a message while Gofer is downloading it to keep it makes it the
// person's, though the download that saves it is Gofer's.
func TestMailOpenedDuringItsDownloadIsOpened(t *testing.T) {
	f := newUserGmailFixture(t)
	ids := keptContentMail(t, f, map[string]time.Duration{"k-new": time.Hour})
	account := f.ids["alice"]
	f.local(t, "alice", func(db *storage.DB) error {
		return db.MarkOpened(t.Context(), ids["k-new"], time.Now())
	})
	f.setKeepContent(t, models.KeepContentAll)
	if result, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || result.Downloaded != 2 {
		t.Fatalf("everything: %+v (%v), want both downloaded", result, err)
	}
	if got := [2]string{f.listed(t, ids["k-new"]), f.listed(t, ids["m1"])}; got != [2]string{"opened", "ahead"} {
		t.Fatalf("listed %q, want k-new opened and m1 downloaded ahead", got)
	}
	f.setKeepContent(t, models.KeepContentWhenOpened)
	if result, err := f.worker.KeepContent(t.Context(), "alice", account); err != nil || result.Removed != 1 || !f.kept(t, ids["k-new"]) {
		t.Fatalf("when opened: %+v (%v), want k-new kept", result, err)
	}
}

// The runs that follow syncs look for mail not opened for a while once an
// hour; changing how long it stays looks at once. That change alone ends
// without a notice, which would say how much of the level's mail is kept.
func TestMailNotOpenedForAWhileIsLookedForHourly(t *testing.T) {
	f := newUserGmailFixture(t)
	day := 24 * time.Hour
	ids := keptContentMail(t, f, map[string]time.Duration{"k-one": day, "k-two": day})
	account := f.ids["alice"]
	for _, name := range []string{"k-one", "k-two"} {
		if err := f.worker.EnsureBody(t.Context(), "alice", ids[name]); err != nil {
			t.Fatal(err)
		}
	}
	events := f.worker.events.SubscribeFor(SubscribeOptions{UserID: "alice", Types: []EventType{EventKeptContentDone}})
	defer events.Close()
	f.worker.StartKeptContent()
	idle := func() {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); f.worker.KeptContentRunning("alice", account); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("run never ended")
			}
		}
	}
	change := func(days int) {
		t.Helper()
		if err := f.worker.SetKeepMail(t.Context(), "alice", account, storage.KeepMailChange{Opened: new(models.KeepOpenedDays(days))}); err != nil {
			t.Fatal(err)
		}
		idle()
	}

	change(90)
	f.openedAgo(t, ids["k-one"], 100*day)
	f.worker.RequestKeptContent("alice", account)
	idle()
	if !f.kept(t, ids["k-one"]) {
		t.Fatal("looked again right after the last time")
	}
	f.worker.mu.Lock()
	key := keptContentKey{owner: "alice", account: account}
	f.worker.kept.openedRemovedAt[key] = time.Now().Add(-removeOpenedEvery)
	f.worker.mu.Unlock()
	f.worker.RequestKeptContent("alice", account)
	idle()
	if f.kept(t, ids["k-one"]) {
		t.Fatal("an hour later the mail is still on disk")
	}

	f.openedAgo(t, ids["k-two"], 40*day)
	change(30)
	if f.kept(t, ids["k-two"]) {
		t.Fatal("changing how long opened mail stays didn't look at once")
	}
	select {
	case <-events.Ready():
		t.Fatalf("notice %+v, want none", events.Take())
	case <-time.After(100 * time.Millisecond):
	}
	if err := f.worker.SetKeepMail(t.Context(), "alice", account, storage.KeepMailChange{Level: new(models.KeepContentDays(30))}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events.Ready():
	case <-time.After(10 * time.Second):
		t.Fatal("no notice after changing the level")
	}
	if err := f.worker.SetKeepMail(t.Context(), "bob", account, storage.KeepMailChange{Opened: new(models.KeepOpenedDays(30))}); err == nil {
		t.Fatal("changed another person's account")
	}
}

// Only a sync that went well is passed on, with the account's owner.
func TestUserOnAccountSyncedSkipsFailedSyncs(t *testing.T) {
	f := newUserGmailFixture(t)
	type pass struct{ owner, account string }
	synced := make(chan pass, 10)
	f.worker.OnAccountSynced(func(owner, accountID string) { synced <- pass{owner, accountID} })
	f.api.change("bob", func(state *routedGmailState) { state.profileStatus = http.StatusForbidden })
	if err := f.worker.Start(UserIMAPBackgroundOptions{PollInterval: time.Hour, ScanInterval: time.Hour, DisableIDLE: true, MaxConcurrentSyncs: 1}); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"alice", "bob"} {
		if err := f.worker.QueueAccount(t.Context(), f.ids[owner]); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(15 * time.Second)
	for f.api.count("bob", "/users/me/profile", "") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("bob's account never synced")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The one worker is with bob's account or done with it, so that sync is
	// over once alice's account is passed on again.
	for len(synced) > 0 {
		if got := <-synced; got.owner != "alice" {
			t.Fatalf("a failed sync was passed on: %+v", got)
		}
	}
	if err := f.worker.QueueAccount(t.Context(), f.ids["alice"]); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-synced:
		if want := (pass{"alice", f.ids["alice"]}); got != want {
			t.Fatalf("passed on %+v, want %+v", got, want)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("a sync that went well was not passed on")
	}
}
