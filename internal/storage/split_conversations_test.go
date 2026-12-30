package storage

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// splitMail is message n of a long conversation, a reply to the ones before.
func splitMail(account, folder string, n int, subject string) SyncMessage {
	m := notice(uint32(n), "sam@example.net", subject, noticeDay.Add(time.Duration(n)*24*time.Hour))
	m.AccountID, m.FolderID = account, folder
	for i := 1; i < n; i++ {
		m.InReplyTo = fmt.Sprintf("<notice-%d@example.test>", i)
		m.References = strings.TrimSpace(m.References + " " + m.InReplyTo)
	}
	return m
}

func newSplitConversationDB(t *testing.T) *DB {
	t.Helper()
	db := newFolderThreadTestDB(t)
	for _, insert := range []string{
		`INSERT INTO accounts(id, user_id, email_address, provider) VALUES ('local', 'reader', '', 'local'), ('club', 'reader', 'reader@example.org', 'imap')`,
		`INSERT INTO folders(id, account_id, remote_id, name, role) VALUES ('local-inbox', 'local', 'Inbox', 'Inbox', 'inbox'), ('club-inbox', 'club', 'INBOX', 'Inbox', 'inbox')`,
		`INSERT INTO users(id, username, username_normalized) VALUES ('neighbor', 'neighbor', 'neighbor')`,
		`INSERT INTO accounts(id, user_id, email_address, provider) VALUES ('next-door', 'neighbor', '', 'local')`,
		`INSERT INTO folders(id, account_id, remote_id, name, role) VALUES ('next-door-inbox', 'next-door', 'Inbox', 'Inbox', 'inbox')`,
	} {
		if _, err := db.Write().Exec(insert); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// splitConversation lists the conversation of message n in account as
// "account:n", with a * for the other part's.
func splitConversation(t *testing.T, db *DB, account string, n int) string {
	t.Helper()
	var threadID, userID string
	if err := db.Read().QueryRow(`SELECT m.thread_id, a.user_id FROM messages m JOIN accounts a ON a.id = m.account_id
		WHERE m.account_id = ? AND m.internet_message_id = ?`, account, fmt.Sprintf("<notice-%d@example.test>", n)).Scan(&threadID, &userID); err != nil {
		t.Fatal(err)
	}
	items, err := db.GetSplitConversationForUser(t.Context(), account, threadID, userID)
	if err != nil {
		t.Fatal(err)
	}
	var shown []string
	for _, item := range items {
		mark := ""
		if item.OtherPart {
			mark = "*"
		}
		shown = append(shown, item.AccountID+":"+strings.TrimSuffix(strings.TrimPrefix(item.InternetMessageID, "<notice-"), "@example.test>")+mark)
	}
	return strings.Join(shown, " ")
}

// A conversation partly moved to Local folders shows whole from either side,
// in order, and only that side's messages are its own.
func TestSplitConversationShowsBothParts(t *testing.T) {
	db := newSplitConversationDB(t)
	syncNotices(t, db, splitMail("local", "local-inbox", 1, "Garden plans"), splitMail("local", "local-inbox", 3, "Re: Garden plans"),
		splitMail("acct", "box-inbox", 2, "Re: Garden plans"), splitMail("acct", "box-inbox", 4, "Re: Garden plans"))
	if got, want := splitConversation(t, db, "acct", 4), "local:1* acct:2 local:3* acct:4"; got != want {
		t.Errorf("from the mail account: %s, want %s", got, want)
	}
	if got, want := splitConversation(t, db, "local", 1), "local:1 acct:2* local:3 acct:4*"; got != want {
		t.Errorf("from Local folders: %s, want %s", got, want)
	}
	if _, err := db.Write().Exec(`UPDATE accounts SET hidden = 1 WHERE id = 'local'`); err != nil {
		t.Fatal(err)
	}
	if got, want := splitConversation(t, db, "acct", 4), "acct:2 acct:4"; got != want {
		t.Errorf("with Local folders hidden: %s, want %s", got, want)
	}
}

// A copy in Local folders isn't shown a second time.
func TestSplitConversationShowsACopyOnce(t *testing.T) {
	db := newSplitConversationDB(t)
	syncNotices(t, db, splitMail("local", "local-inbox", 1, "Garden plans"), splitMail("local", "local-inbox", 2, "Re: Garden plans"),
		splitMail("acct", "box-inbox", 2, "Re: Garden plans"), splitMail("acct", "box-inbox", 3, "Re: Garden plans"))
	if got, want := splitConversation(t, db, "acct", 3), "local:1* acct:2 acct:3"; got != want {
		t.Errorf("from the mail account: %s, want %s", got, want)
	}
	if got, want := splitConversation(t, db, "local", 1), "local:1 local:2 acct:3*"; got != want {
		t.Errorf("from Local folders: %s, want %s", got, want)
	}
}

// Mail that is only in a shared mailbox the user turned off isn't brought in
// from the other part. A copy elsewhere still is.
func TestSplitConversationLeavesOutTurnedOffMailbox(t *testing.T) {
	db := newSplitConversationDB(t)
	for _, insert := range []string{
		`INSERT INTO shared_mailboxes(account_id, email) VALUES ('acct', 'support@example.com')`,
		`INSERT INTO folders(id, account_id, remote_id, name, role, shared_mailbox, shared_role) VALUES ('support-inbox', 'acct', 'support/INBOX', 'Inbox', 'custom', 'support@example.com', 'inbox')`,
	} {
		if _, err := db.Write().Exec(insert); err != nil {
			t.Fatal(err)
		}
	}
	syncNotices(t, db, splitMail("local", "local-inbox", 1, "Garden plans"), splitMail("acct", "box-inbox", 2, "Re: Garden plans"),
		splitMail("acct", "support-inbox", 2, "Re: Garden plans"), splitMail("acct", "support-inbox", 3, "Re: Garden plans"))
	if got, want := splitConversation(t, db, "local", 1), "local:1 acct:2* acct:3*"; got != want {
		t.Errorf("with the shared mailbox on: %s, want %s", got, want)
	}
	if err := db.SetSharedMailboxEnabled(t.Context(), "acct", "support@example.com", false); err != nil {
		t.Fatal(err)
	}
	if got, want := splitConversation(t, db, "local", 1), "local:1 acct:2*"; got != want {
		t.Errorf("with the shared mailbox off: %s, want %s", got, want)
	}
}

// Both parts can refer to a message neither has any more.
func TestSplitConversationMeetsAtAMissingMessage(t *testing.T) {
	db := newSplitConversationDB(t)
	syncNotices(t, db, splitMail("local", "local-inbox", 2, "Re: Garden plans"))
	later := splitMail("acct", "box-inbox", 3, "Re: Garden plans")
	later.InReplyTo, later.References = "<notice-1@example.test>", "<notice-1@example.test>"
	syncNotices(t, db, later)
	if got, want := splitConversation(t, db, "acct", 3), "local:2* acct:3"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Only Local folders of the same person continue a conversation, and only
// one with the same subject that the messages themselves refer to.
func TestSplitConversationJoinsNothingElse(t *testing.T) {
	db := newSplitConversationDB(t)
	unrelated := notice(8, "sam@example.net", "Re: Garden plans", noticeDay)
	unrelated.AccountID, unrelated.FolderID = "local", "local-inbox"
	syncNotices(t, db, splitMail("acct", "box-inbox", 3, "Re: Garden plans"),
		splitMail("club", "club-inbox", 1, "Garden plans"),
		splitMail("next-door", "next-door-inbox", 1, "Garden plans"),
		splitMail("local", "local-inbox", 2, "Other plans"), unrelated)
	if got, want := splitConversation(t, db, "acct", 3), "acct:3"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Opening a message looks for the other part, so that must not read all of
// an account's mail.
func TestSplitConversationLookupUsesIndexes(t *testing.T) {
	db := newSplitConversationDB(t)
	rows, err := db.Read().Query(`EXPLAIN QUERY PLAN `+otherConversationPartsSQL, "acct", "thread", "reader")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if slices.ContainsFunc(plan, func(step string) bool {
		return strings.HasPrefix(step, "SCAN m") || strings.HasPrefix(step, "SCAN r") || strings.Contains(step, "SCAN messages") || strings.HasSuffix(step, "(account_id=?)")
	}) || !slices.ContainsFunc(plan, func(step string) bool { return strings.Contains(step, "account_id=? AND message_id_normalized=?") }) {
		t.Fatalf("query plan:\n%s", strings.Join(plan, "\n"))
	}
}
