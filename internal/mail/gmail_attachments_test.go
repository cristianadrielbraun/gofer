package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gomessage "github.com/emersion/go-message"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

const testInlineImagePart = "Content-Type: image/png; name=sun.png\r\nContent-Disposition: inline; filename=sun.png\r\nContent-ID: <sun>\r\n\r\nx"
const testFilePart = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=plan.pdf\r\n\r\nx"

func testMixedMIME(kind string, parts ...string) string {
	boundary := "b" + kind + fmt.Sprint(len(strings.Join(parts, "")))
	out := "Content-Type: multipart/" + kind + "; boundary=" + boundary + "\r\n\r\n"
	for _, part := range parts {
		out += "--" + boundary + "\r\n" + part + "\r\n"
	}
	return out + "--" + boundary + "--\r\n"
}

// testGmailPart is how Gmail gives the parts of a message. It goes into a
// forwarded message too, which is one file for the mail view.
func testGmailPart(t *testing.T, entity *gomessage.Entity) gmailAPIPart {
	t.Helper()
	contentType, typeParams, _ := entity.Header.ContentType()
	_, params, _ := entity.Header.ContentDisposition()
	part := gmailAPIPart{MimeType: contentType, Filename: params["filename"]}
	if part.Filename == "" {
		part.Filename = typeParams["name"]
	}
	for fields := entity.Header.Fields(); fields.Next(); {
		part.Headers = append(part.Headers, gmailAPIHeader{Name: fields.Key(), Value: fields.Value()})
	}
	if reader := entity.MultipartReader(); reader != nil {
		for {
			child, err := reader.NextPart()
			if err == io.EOF {
				return part
			}
			if err != nil {
				t.Fatal(err)
			}
			part.Parts = append(part.Parts, testGmailPart(t, child))
		}
	}
	if contentType == "message/rfc822" {
		inner, err := gomessage.Read(entity.Body)
		if err != nil {
			t.Fatal(err)
		}
		part.Parts = []gmailAPIPart{testGmailPart(t, inner)}
	}
	return part
}

func TestGmailPartsSayWhatOpeningTheMessageShows(t *testing.T) {
	text := "Content-Type: text/plain\r\n\r\nHello"
	html := "Content-Type: text/html\r\n\r\n<p>Hello</p>"
	cases := []struct {
		name, mime string
		want       bool
	}{
		{"text", text, false},
		{"text and html", testMixedMIME("alternative", text, html), false},
		{"file", testMixedMIME("mixed", text, testFilePart), true},
		{"the message is the file", testFilePart, true},
		{"image used in the body", testMixedMIME("related", html, testInlineImagePart), false},
		{"image used in the body, one level down", testMixedMIME("mixed", testMixedMIME("related", html, testInlineImagePart)), false},
		{"image used in the body and a file", testMixedMIME("mixed", testMixedMIME("related", html, testInlineImagePart), testFilePart), true},
		{"image nothing refers to", testMixedMIME("mixed", text, "Content-Type: image/png\r\nContent-Disposition: inline; filename=sun.png\r\n\r\nx"), true},
		{"document in the body", testMixedMIME("related", html, "Content-Type: application/pdf\r\nContent-Disposition: inline; filename=plan.pdf\r\nContent-ID: <plan>\r\n\r\nx"), true},
		{"text file", testMixedMIME("mixed", text, "Content-Type: text/plain\r\nContent-Disposition: attachment; filename=notes.txt\r\n\r\nx"), true},
		{"second text", testMixedMIME("mixed", text, "Content-Type: text/plain; name=notes.txt\r\nContent-Disposition: inline; filename=notes.txt\r\n\r\nx"), false},
		{"calendar without a name", testMixedMIME("alternative", text, "Content-Type: text/calendar; method=REPLY\r\n\r\nBEGIN:VCALENDAR"), true},
		{"forwarded message", testMixedMIME("mixed", text, "Content-Type: message/rfc822\r\n\r\n"+text), true},
		{"forwarded message with an image in its body", testMixedMIME("mixed", text, "Content-Type: message/rfc822\r\nContent-Disposition: attachment\r\n\r\n"+testMixedMIME("related", html, testInlineImagePart)), true},
	}
	if gmailAPIPartHasAttachment(gmailAPIPart{}) {
		t.Error("an answer without parts has an attachment")
	}
	blobs := store.NewBlobStore(t.TempDir())
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := "MIME-Version: 1.0\r\nSubject: Note\r\nFrom: sender@example.com\r\n" + tc.mime
			entity, err := gomessage.Read(strings.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if got := gmailAPIPartHasAttachment(testGmailPart(t, entity)); got != tc.want {
				t.Errorf("from Gmail's parts = %v, want %v", got, tc.want)
			}
			parsed, err := message.ParseMessage(t.Context(), strings.NewReader(raw), blobs, "acc", int64(i+1))
			if err != nil {
				t.Fatal(err)
			}
			if got := parsed.ShowsAttachments(); got != tc.want {
				t.Errorf("once opened = %v, want %v", got, tc.want)
			}
		})
	}
}

// attachmentTestMailbox answers the Gmail API for mail that has a file, a body
// image only, or nothing.
type attachmentTestMailbox struct {
	t      *testing.T
	parts  map[string]string // message ID -> "file", "image" or ""
	listed []string          // what has:attachment finds
	// pageSize splits listed into pages of that many, all in one page if 0.
	pageSize int
	history  map[string]any

	mu         sync.Mutex
	fail       map[string]int
	dropped    bool          // the connection is closed instead of a message
	delay      time.Duration // before a message is given
	slow       string        // the one message to delay, all if empty
	requests   []string      // message ID and format
	listings   int
	pageTokens []string // the page each listing asked for
}

func (m *attachmentTestMailbox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	query := r.URL.Query()
	answer := func(value any) { _ = json.NewEncoder(w).Encode(value) }
	switch {
	case r.URL.Path == "/users/me/labels":
		answer(map[string]any{"labels": []map[string]any{{"id": "INBOX", "name": "INBOX", "type": "system"}, {"id": "Label_1", "name": "Work", "type": "user"}}})
	case r.URL.Path == "/users/me/history":
		answer(map[string]any{"historyId": "600", "history": []map[string]any{m.history}})
	case r.URL.Path == "/users/me/messages" && query.Get("q") == "has:attachment":
		m.listings++
		m.pageTokens = append(m.pageTokens, query.Get("pageToken"))
		start := 0
		if token := query.Get("pageToken"); token != "" {
			var err error
			if start, err = strconv.Atoi(token); err != nil || start <= 0 || start >= len(m.listed) {
				http.Error(w, `{"error":{"code":400,"message":"Invalid pageToken"}}`, http.StatusBadRequest)
				return
			}
		}
		end, next := len(m.listed), ""
		if m.pageSize > 0 && start+m.pageSize < len(m.listed) {
			end, next = start+m.pageSize, strconv.Itoa(start+m.pageSize)
		}
		refs := []map[string]string{}
		for _, id := range m.listed[start:end] {
			refs = append(refs, map[string]string{"id": id})
		}
		answer(map[string]any{"messages": refs, "nextPageToken": next})
	case strings.HasPrefix(r.URL.Path, "/users/me/messages/"):
		id, format := strings.TrimPrefix(r.URL.Path, "/users/me/messages/"), query.Get("format")
		m.requests = append(m.requests, id+" "+format)
		if m.slow == "" || m.slow == id {
			select {
			case <-time.After(m.delay):
			case <-r.Context().Done():
			}
		}
		if m.dropped {
			panic(http.ErrAbortHandler)
		}
		if status := m.fail[id]; status != 0 {
			http.Error(w, `{"error":{"message":"refused"}}`, status)
			return
		}
		payload := map[string]any{"headers": []map[string]string{
			{"name": "Message-ID", "value": "<" + id + "@mail.example>"}, {"name": "Subject", "value": "Note"},
			{"name": "From", "value": "sender@example.com"}, {"name": "Date", "value": "Fri, 26 Jun 2026 12:10:00 +0000"},
		}}
		if format == "full" {
			if fields := query.Get("fields"); fields == "" || strings.Contains(fields, "data") {
				m.t.Errorf("fields = %q, want a mask without the content", fields)
			}
			payload["mimeType"] = "multipart/mixed"
			parts := []map[string]any{{"mimeType": "text/html"}}
			switch m.parts[id] {
			case "file":
				parts = append(parts, map[string]any{"mimeType": "application/pdf", "filename": "plan.pdf", "body": map[string]any{"attachmentId": "a", "size": 9}})
			case "image":
				parts = append(parts, map[string]any{"mimeType": "image/png", "filename": "sun.png", "headers": []map[string]string{
					{"name": "Content-Disposition", "value": "inline; filename=sun.png"}, {"name": "Content-ID", "value": "<sun>"},
				}})
			}
			payload["parts"] = parts
		}
		answer(map[string]any{"id": id, "threadId": "t-" + id, "labelIds": []string{"INBOX"}, "snippet": "Note", "historyId": "600", "internalDate": "1782475800000", "payload": payload})
	default:
		m.t.Errorf("unexpected Gmail request %s", r.URL)
		http.Error(w, "unexpected", http.StatusBadRequest)
	}
}

func startAttachmentTestMailbox(t *testing.T, mailbox *attachmentTestMailbox) {
	t.Helper()
	mailbox.t = t
	server := httptest.NewServer(mailbox)
	t.Cleanup(server.Close)
	previous := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() {
		gmailAPIBaseURL = previous
		sizeLookupsPausedUntil.Delete("acc")
	})
}

// seedUncheckedGmailMail stores messages as a sync that can't know their
// attachments does, the first one the newest. Without any
// it only adds the account.
func seedUncheckedGmailMail(t *testing.T, db *storage.DB, accountID string, ids ...string) {
	t.Helper()
	if _, err := db.Write().Exec(`INSERT OR IGNORE INTO accounts (id, user_id, provider, email_address) VALUES (?, 'default', 'gmail', ?)`, accountID, accountID+"@example.com"); err != nil {
		t.Fatal(err)
	}
	if len(ids) == 0 {
		return
	}
	folder := accountID + "_inbox"
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{ID: folder, AccountID: accountID, RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	newest := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	for i, id := range ids {
		if _, err := db.UpsertProviderSyncMessages(t.Context(), []storage.ProviderSyncMessage{{
			AccountID: accountID, FolderID: folder, ProviderMessageID: id, InternetMessageID: "<" + id + "@mail.example>",
			Subject: "Note", FromEmail: "sender@example.com", DateReceived: newest.Add(-time.Duration(i) * time.Hour), AttachmentsUnknown: true,
		}}); err != nil {
			t.Fatal(err)
		}
	}
}

func flaggedWithAttachments(t *testing.T, db *storage.DB, accountID string) []string {
	t.Helper()
	rows, err := db.Read().Query(`SELECT DISTINCT s.remote_message_id FROM messages m JOIN message_folder_state s ON s.message_id = m.id
		WHERE m.account_id = ? AND m.has_attachments = 1 ORDER BY 1`, accountID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func attachmentCheckCursor(t *testing.T, db *storage.DB, accountID string) string {
	t.Helper()
	state, err := db.GetLabelSyncState(t.Context(), accountID, storage.AttachmentFlagProvider, "messages")
	if err != nil {
		t.Fatal(err)
	}
	return state.Cursor
}

func TestGmailStoredMailIsCorrectedAcrossRestarts(t *testing.T) {
	db := newLabelSyncTestDB(t)
	seedUncheckedGmailMail(t, db, "acc", "new-file", "image", "gone", "old-file", "plain")
	seedUncheckedGmailMail(t, db, "other", "other-file")
	mailbox := &attachmentTestMailbox{
		parts:  map[string]string{"new-file": "file", "image": "image", "old-file": "file"},
		listed: []string{"old-file", "never-stored", "gone", "image", "new-file"},
		fail:   map[string]int{"gone": http.StatusTooManyRequests},
	}
	startAttachmentTestMailbox(t, mailbox)
	correct := func() {
		NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{}).correctAttachmentFlags(t.Context(), "acc", true)
	}

	// Gmail refuses the third message: what came before is kept.
	correct()
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, []string{"new-file"}) {
		t.Fatalf("flagged after the interruption = %v, want the newest message with a file", got)
	}
	if want := []string{"new-file full", "image full", "gone full"}; !slices.Equal(mailbox.requests, want) {
		t.Fatalf("requests = %v, want %v", mailbox.requests, want)
	}
	// Nothing is asked while the refusal lasts.
	correct()
	if len(mailbox.requests) != 3 || mailbox.listings != 1 {
		t.Fatalf("requests = %v, %d listings, want none during the pause", mailbox.requests, mailbox.listings)
	}

	// After a restart the rest is read, but not what was read before. The
	// message refused before has been deleted in Gmail since.
	sizeLookupsPausedUntil.Delete("acc")
	mailbox.fail["gone"], mailbox.requests = http.StatusNotFound, nil
	correct()
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, []string{"new-file", "old-file"}) {
		t.Fatalf("flagged = %v, want the messages with a file", got)
	}
	if want := []string{"gone full", "old-file full"}; !slices.Equal(mailbox.requests, want) {
		t.Fatalf("requests = %v, want %v", mailbox.requests, want)
	}
	if got := flaggedWithAttachments(t, db, "other"); len(got) != 0 {
		t.Fatalf("another account's messages flagged: %v", got)
	}

	// It is done once.
	mailbox.requests, mailbox.listings = nil, 0
	correct()
	if len(mailbox.requests) != 0 || mailbox.listings != 0 {
		t.Fatalf("a finished correction asked Gmail again: %v, %d listings", mailbox.requests, mailbox.listings)
	}
}

// Each turn reads one page of Gmail's list, so a turn costs the same however
// many messages the mailbox has, and the next turn goes on with the next page.
func TestGmailCorrectionReadsOnePageOfTheListATurn(t *testing.T) {
	db := newLabelSyncTestDB(t)
	ids := []string{"a", "b", "c", "d", "e"}
	seedUncheckedGmailMail(t, db, "acc", ids...)
	mailbox := &attachmentTestMailbox{parts: map[string]string{"a": "file", "b": "file", "d": "file", "e": "file"}, listed: ids, pageSize: 2}
	startAttachmentTestMailbox(t, mailbox)
	for turn := 1; attachmentCheckCursor(t, db, "acc") != attachmentFlagsCorrected; turn++ {
		if turn > 2*len(ids) {
			t.Fatalf("not finished after %d turns", turn)
		}
		NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{}).correctAttachmentFlags(t.Context(), "acc", true)
		if mailbox.listings != turn {
			t.Fatalf("turn %d listed %d times in all, want one page a turn", turn, mailbox.listings)
		}
	}
	if want := []string{"", "2", "4"}; !slices.Equal(mailbox.pageTokens, want) {
		t.Fatalf("pages asked = %q, want %q", mailbox.pageTokens, want)
	}
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, []string{"a", "b", "d", "e"}) {
		t.Fatalf("flagged = %v, want the messages with a file", got)
	}
}

// A page Gmail no longer knows starts the list again instead of stopping
// the correction for good.
func TestGmailCorrectionStartsTheListAgainWhenAPageIsGone(t *testing.T) {
	db := newLabelSyncTestDB(t)
	seedUncheckedGmailMail(t, db, "acc", "first", "second")
	mailbox := &attachmentTestMailbox{parts: map[string]string{"first": "file", "second": "file"}, listed: []string{"first", "second"}}
	startAttachmentTestMailbox(t, mailbox)
	if err := db.SaveLabelSyncCursor(t.Context(), "acc", storage.AttachmentFlagProvider, "messages", "9|"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{}).correctAttachmentFlags(t.Context(), "acc", true)
	}
	if want := []string{"9", ""}; !slices.Equal(mailbox.pageTokens, want) {
		t.Fatalf("pages asked = %q, want %q", mailbox.pageTokens, want)
	}
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("flagged = %v, want both", got)
	}
	if cursor := attachmentCheckCursor(t, db, "acc"); cursor != attachmentFlagsCorrected {
		t.Fatalf("cursor = %q, want the correction finished", cursor)
	}
}

func TestGmailCorrectionCancelledHalfwayStartsOver(t *testing.T) {
	db := newLabelSyncTestDB(t)
	seedUncheckedGmailMail(t, db, "acc", "first", "second")
	mailbox := &attachmentTestMailbox{parts: map[string]string{"first": "file", "second": "file"}, listed: []string{"first", "second"}, delay: 250 * time.Millisecond}
	startAttachmentTestMailbox(t, mailbox)
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{}).correctAttachmentFlags(ctx, "acc", true)
	if cursor := attachmentCheckCursor(t, db, "acc"); cursor != "" || sizeLookupsPaused("acc") {
		t.Fatalf("cursor = %q after a shutdown, want the check to be due", cursor)
	}
	NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{}).correctAttachmentFlags(t.Context(), "acc", true)
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("flagged = %v", got)
	}
}

func TestGmailCorrectionWaitsForTheConnection(t *testing.T) {
	db := newLabelSyncTestDB(t)
	seedUncheckedGmailMail(t, db, "acc", "first", "second", "third")
	mailbox := &attachmentTestMailbox{parts: map[string]string{"first": "file", "second": "file", "third": "file"}, listed: []string{"first", "second", "third"}, dropped: true}
	startAttachmentTestMailbox(t, mailbox)
	correct := func() {
		NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{}).correctAttachmentFlags(t.Context(), "acc", true)
	}
	for range gmailAttachmentCheckTries - 1 {
		correct()
	}
	if cursor := attachmentCheckCursor(t, db, "acc"); cursor != "" {
		t.Fatalf("cursor = %q while every message failed, want none passed over", cursor)
	}
	mailbox.mu.Lock()
	asked := slices.Clone(mailbox.requests)
	mailbox.dropped = false
	mailbox.mu.Unlock()
	if slices.ContainsFunc(asked, func(r string) bool { return r != "first full" }) {
		t.Fatalf("requests = %v, want each turn to stop at the first failure", asked)
	}
	correct()
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, []string{"first", "second", "third"}) {
		t.Fatalf("flagged once the connection is back = %v, want all", got)
	}
	if cursor := attachmentCheckCursor(t, db, "acc"); cursor != attachmentFlagsCorrected {
		t.Fatalf("cursor = %q, want the correction finished", cursor)
	}
}

func TestGmailCorrectionGoesPastAMessageThatAlwaysFails(t *testing.T) {
	db := newLabelSyncTestDB(t)
	seedUncheckedGmailMail(t, db, "acc", "first", "broken", "last")
	mailbox := &attachmentTestMailbox{
		parts:  map[string]string{"first": "file", "last": "file"},
		listed: []string{"first", "broken", "last"},
		fail:   map[string]int{"broken": http.StatusBadRequest},
	}
	startAttachmentTestMailbox(t, mailbox)
	// Each turn is a new process: the count has to outlive a restart.
	for turn := 1; turn <= gmailAttachmentCheckTries; turn++ {
		if got := flaggedWithAttachments(t, db, "acc"); turn > 1 && !slices.Equal(got, []string{"first"}) {
			t.Fatalf("flagged before try %d = %v, want what came before the failure", turn, got)
		}
		NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{}).correctAttachmentFlags(t.Context(), "acc", true)
	}
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, []string{"first", "last"}) {
		t.Fatalf("flagged = %v, want the message behind the broken one too", got)
	}
	if cursor := attachmentCheckCursor(t, db, "acc"); cursor != attachmentFlagsCorrected {
		t.Fatalf("cursor = %q, want the correction finished", cursor)
	}

	// Going over the quota says nothing about the message, however often.
	seedUncheckedGmailMail(t, db, "other", "refused")
	mailbox.listed, mailbox.fail = []string{"refused"}, map[string]int{"refused": http.StatusTooManyRequests}
	t.Cleanup(func() { sizeLookupsPausedUntil.Delete("other") })
	for range gmailAttachmentCheckTries + 1 {
		sizeLookupsPausedUntil.Delete("other")
		NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{}).correctAttachmentFlags(t.Context(), "other", true)
	}
	if cursor := attachmentCheckCursor(t, db, "other"); cursor != "" {
		t.Fatalf("cursor = %q after refusals, want the message still due", cursor)
	}
}

// The account's other work waits for the sync, so a turn is short.
func TestGmailCorrectionTakesShortTurns(t *testing.T) {
	previous := gmailAttachmentCheckTime
	gmailAttachmentCheckTime = 300 * time.Millisecond
	t.Cleanup(func() { gmailAttachmentCheckTime = previous })
	db := newLabelSyncTestDB(t)
	ids := []string{"a", "b", "c", "d", "e", "f"}
	seedUncheckedGmailMail(t, db, "acc", ids...)
	mailbox := &attachmentTestMailbox{parts: map[string]string{}, listed: ids, delay: 100 * time.Millisecond}
	for _, id := range ids {
		mailbox.parts[id] = "file"
	}
	startAttachmentTestMailbox(t, mailbox)
	turns := 0
	for attachmentCheckCursor(t, db, "acc") != attachmentFlagsCorrected {
		if turns++; turns > 2*len(ids) {
			t.Fatalf("not finished after %d turns", turns)
		}
		NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{}).correctAttachmentFlags(t.Context(), "acc", true)
	}
	if turns < 2 {
		t.Fatal("one turn read everything, want it to end when its time is up")
	}
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, ids) {
		t.Fatalf("flagged = %v, want all", got)
	}
}

func TestGmailCorrectionGoesPastAMessageThatNeverAnswers(t *testing.T) {
	previous := gmailAttachmentCheckTime
	gmailAttachmentCheckTime = 500 * time.Millisecond
	t.Cleanup(func() { gmailAttachmentCheckTime = previous })
	db := newLabelSyncTestDB(t)
	seedUncheckedGmailMail(t, db, "acc", "first", "silent", "last")
	mailbox := &attachmentTestMailbox{
		parts:  map[string]string{"first": "file", "last": "file"},
		listed: []string{"first", "silent", "last"},
		delay:  time.Minute, slow: "silent",
	}
	startAttachmentTestMailbox(t, mailbox)
	// One turn ends at it, the tries follow, and one turn reads the rest.
	for range gmailAttachmentCheckTries + 2 {
		NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{}).correctAttachmentFlags(t.Context(), "acc", true)
	}
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, []string{"first", "last"}) {
		t.Fatalf("flagged = %v, want the message behind the silent one too", got)
	}
	if cursor := attachmentCheckCursor(t, db, "acc"); cursor != attachmentFlagsCorrected {
		t.Fatalf("cursor = %q, want the correction finished", cursor)
	}
}

func TestAttachmentFlagsFollowStoredFilesOnEveryAccount(t *testing.T) {
	db := newLabelSyncTestDB(t)
	file := []storage.AttachmentRow{{Filename: "plan.pdf", ContentType: "application/pdf"}}
	image := []storage.AttachmentRow{{Filename: "sun.png", ContentType: "image/png", ContentID: "sun", Inline: true}}
	lost := seedLabelSyncMessage(t, db, providers.ProviderIMAP, "<lost@mail.example>", "lost")
	wrong := seedLabelSyncMessage(t, db, providers.ProviderIMAP, "<wrong@mail.example>", "wrong")
	for id, files := range map[int64][]storage.AttachmentRow{lost: file, wrong: image} {
		if err := db.InsertAttachmentsInternal(t.Context(), id, files); err != nil {
			t.Fatal(err)
		}
	}
	// As earlier versions left them.
	if _, err := db.Write().Exec(`UPDATE messages SET has_attachments = 1 - has_attachments`); err != nil {
		t.Fatal(err)
	}
	startAttachmentTestMailbox(t, &attachmentTestMailbox{})
	NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{}).correctAttachmentFlags(t.Context(), "acc", false)
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, []string{"lost"}) {
		t.Fatalf("flagged = %v, want only the message with a file", got)
	}
	if cursor := attachmentCheckCursor(t, db, "acc"); cursor != attachmentFlagsCorrected {
		t.Fatalf("cursor = %q, want the correction finished", cursor)
	}
}

func TestGmailNewMailKnowsItsAttachments(t *testing.T) {
	db := newLabelSyncTestDB(t)
	seedUncheckedGmailMail(t, db, "acc")
	if err := db.MarkLabelSyncSuccess(t.Context(), "acc", storage.LabelProviderGmail, "messages", "500", true); err != nil {
		t.Fatal(err)
	}
	change := func(id string) map[string]any { return map[string]any{"message": map[string]string{"id": id}} }
	mailbox := &attachmentTestMailbox{
		parts:   map[string]string{"with-file": "file", "with-image": "image"},
		history: map[string]any{"id": "600", "messagesAdded": []any{change("with-file"), change("with-image")}},
	}
	startAttachmentTestMailbox(t, mailbox)
	orchestrator := NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{})
	if err := orchestrator.syncGmailAPIAccount(t.Context(), "acc", true); err != nil {
		t.Fatal(err)
	}
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, []string{"with-file"}) {
		t.Fatalf("flagged = %v, want the message with a file", got)
	}

	// A label change says nothing about attachments and takes none away.
	mailbox.history = map[string]any{"id": "601", "labelsAdded": []any{change("with-file"), change("with-image")}}
	mailbox.requests = nil
	if err := orchestrator.syncGmailAPIAccount(t.Context(), "acc", true); err != nil {
		t.Fatal(err)
	}
	if got := flaggedWithAttachments(t, db, "acc"); !slices.Equal(got, []string{"with-file"}) {
		t.Fatalf("flagged after a label change = %v, want it kept", got)
	}
	slices.Sort(mailbox.requests)
	if want := []string{"with-file metadata", "with-image metadata"}; !slices.Equal(mailbox.requests, want) {
		t.Fatalf("requests = %v, want %v", mailbox.requests, want)
	}
}
