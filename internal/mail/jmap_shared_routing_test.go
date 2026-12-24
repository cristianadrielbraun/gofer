package mail

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// accountsJMAPServer keeps each account's emails apart, as a real server
// does, which a move between two accounts needs. It takes one call per
// request.
type accountsJMAPServer struct {
	*httptest.Server
	mu sync.Mutex
	// emails holds, per account, each email's mailboxes and Message-ID.
	emails map[string]map[string]accountsJMAPEmail
	copies int
	// refuseDestroys answers that many Email/set destroys with forbidden.
	refuseDestroys int
	next           int
	// identities holds, per account, the addresses it may send as.
	identities map[string][]string
	// oneOfEach answers a copy whose Message-ID the account has with
	// alreadyExists, and downloads counts the originals read.
	oneOfEach bool
	downloads int
	// searchLags leaves emails just copied out of searches, as a server that
	// hasn't indexed them yet does.
	searchLags bool
}

type accountsJMAPEmail struct {
	mailboxes map[string]bool
	messageID string
	// raw is the email's original. Without one it can't be downloaded.
	raw string
}

func newAccountsJMAPServer(t *testing.T) *accountsJMAPServer {
	f := &accountsJMAPServer{emails: map[string]map[string]accountsJMAPEmail{"a1": {}, "a2": {}}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *accountsJMAPServer) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/.well-known/jmap" {
		fmt.Fprintf(w, `{"capabilities":{"urn:ietf:params:jmap:core":{"maxCallsInRequest":1},"urn:ietf:params:jmap:mail":{}},
			"accounts":{"a1":{"name":"ana@example.com","isPersonal":true,"accountCapabilities":{"urn:ietf:params:jmap:mail":{}}},
			"a2":{"name":"support@example.com","isPersonal":false,"accountCapabilities":{"urn:ietf:params:jmap:mail":{}}}},
			"primaryAccounts":{"urn:ietf:params:jmap:mail":"a1"},"apiUrl":%q,"uploadUrl":%q,"downloadUrl":%q,"state":"s"}`, f.URL+"/api", f.URL+"/upload/{accountId}/", f.URL+"/download/{accountId}/{blobId}/{name}?accept={type}")
		return
	}
	if path, ok := strings.CutPrefix(r.URL.Path, "/download/"); ok {
		parts := strings.Split(path, "/")
		f.mu.Lock()
		defer f.mu.Unlock()
		email := f.emails[parts[0]][strings.TrimPrefix(parts[1], "blob-")]
		if email.raw == "" {
			http.NotFound(w, r)
			return
		}
		f.downloads++
		fmt.Fprint(w, email.raw)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/upload/") {
		fmt.Fprint(w, `{"blobId":"blob","type":"message/rfc822","size":1}`)
		return
	}
	var req struct {
		MethodCalls [][3]json.RawMessage `json:"methodCalls"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.MethodCalls) != 1 {
		http.Error(w, "one call per request", http.StatusBadRequest)
		return
	}
	var name, callID string
	_ = json.Unmarshal(req.MethodCalls[0][0], &name)
	_ = json.Unmarshal(req.MethodCalls[0][2], &callID)
	var args map[string]json.RawMessage
	_ = json.Unmarshal(req.MethodCalls[0][1], &args)
	str := func(key string) string {
		var v string
		_ = json.Unmarshal(args[key], &v)
		return v
	}
	f.mu.Lock()
	result := f.call(name, args, str)
	f.mu.Unlock()
	json.NewEncoder(w).Encode(map[string]any{"methodResponses": [][]any{{name, result, callID}}, "sessionState": "s"})
}

// call answers one method; the caller holds f.mu.
func (f *accountsJMAPServer) call(name string, args map[string]json.RawMessage, str func(string) string) map[string]any {
	account := str("accountId")
	emails := f.emails[account]
	view := func(id string, e accountsJMAPEmail) map[string]any {
		return map[string]any{"id": id, "mailboxIds": e.mailboxes, "keywords": map[string]bool{}, "messageId": []string{e.messageID}, "receivedAt": "2026-11-01T09:00:00Z",
			"blobId": "blob-" + id, "size": len(e.raw), "sentAt": "2026-11-01T08:59:00Z"}
	}
	switch name {
	case "Identity/get":
		list := []any{}
		for i, address := range f.identities[account] {
			list = append(list, map[string]string{"id": fmt.Sprintf("%s-id%d", account, i), "email": address, "name": ""})
		}
		return map[string]any{"accountId": account, "state": "i", "list": list}
	case "Email/get":
		var ids []string
		_ = json.Unmarshal(args["ids"], &ids)
		list := []any{}
		for _, id := range ids {
			if e, ok := emails[id]; ok {
				list = append(list, view(id, e))
			}
		}
		return map[string]any{"accountId": account, "state": "e", "list": list, "notFound": []string{}}
	case "Email/query":
		var filter jmap.EmailFilter
		_ = json.Unmarshal(args["filter"], &filter)
		ids := []string{}
		for id, e := range emails {
			if f.searchLags && strings.HasPrefix(id, "copy") {
				continue
			}
			if e.mailboxes[filter.InMailbox] && (len(filter.Header) < 2 || strings.Contains(e.messageID, filter.Header[1])) {
				ids = append(ids, id)
			}
		}
		return map[string]any{"accountId": account, "queryState": "q", "ids": ids, "position": 0}
	case "Email/copy":
		var create map[string]struct {
			ID         string          `json:"id"`
			MailboxIDs map[string]bool `json:"mailboxIds"`
		}
		_ = json.Unmarshal(args["create"], &create)
		created, notCreated := map[string]any{}, map[string]any{}
		for key, c := range create {
			original := f.emails[str("fromAccountId")][c.ID]
			for id, e := range emails {
				if f.oneOfEach && e.messageID == original.messageID {
					notCreated[key] = map[string]string{"type": "alreadyExists", "existingId": id}
				}
			}
			if notCreated[key] != nil {
				continue
			}
			f.copies++
			f.next++
			id := fmt.Sprintf("copy%d", f.next)
			emails[id] = accountsJMAPEmail{mailboxes: c.MailboxIDs, messageID: original.messageID, raw: original.raw}
			created[key] = map[string]string{"id": id}
		}
		return map[string]any{"accountId": account, "created": created, "notCreated": notCreated}
	case "Mailbox/get":
		return map[string]any{"accountId": account, "state": "m", "notFound": []string{}, "list": []any{
			map[string]any{"id": account + "-drafts", "name": "Drafts", "role": "drafts"},
		}}
	case "Email/import":
		f.next++
		id := fmt.Sprintf("d%d", f.next)
		emails[id] = accountsJMAPEmail{mailboxes: map[string]bool{account + "-drafts": true}}
		return map[string]any{"accountId": account, "newState": "e2", "created": map[string]any{"draft": map[string]string{"id": id}}}
	case "Email/set":
		var destroy []string
		_ = json.Unmarshal(args["destroy"], &destroy)
		var update map[string]map[string]*bool
		_ = json.Unmarshal(args["update"], &update)
		for id, patch := range update {
			for path, in := range patch {
				mailbox := strings.TrimPrefix(path, "mailboxIds/")
				if in == nil {
					delete(emails[id].mailboxes, mailbox)
				} else {
					emails[id].mailboxes[mailbox] = *in
				}
			}
		}
		destroyed, notDestroyed := []string{}, map[string]any{}
		for _, id := range destroy {
			if f.refuseDestroys > 0 {
				f.refuseDestroys--
				notDestroyed[id] = map[string]string{"type": "forbidden"}
				continue
			}
			delete(emails, id)
			destroyed = append(destroyed, id)
		}
		return map[string]any{"accountId": account, "newState": "e2", "destroyed": destroyed, "notDestroyed": notDestroyed}
	}
	return map[string]any{}
}

// A move into a shared account whose original the server refuses to remove
// fails, and tried again it removes the original without a second copy.
func TestMoveJMAPEmailAcrossChecksTheOriginalWentAndCopiesOnce(t *testing.T) {
	server := newAccountsJMAPServer(t)
	server.emails["a1"]["e1"] = accountsJMAPEmail{mailboxes: map[string]bool{"own-inbox": true}, messageID: "ticket@example.com", raw: ticketMessage("The printer is on fire.")}
	server.refuseDestroys = 1
	client := &jmap.Client{HTTP: server.Client()}
	session, err := client.Session(t.Context(), server.URL+"/.well-known/jmap")
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := moveJMAPEmailAcross(t.Context(), client, session, "a1", "a2", []string{"e1"}, "own-inbox", "support-inbox"); err == nil {
		t.Fatal("a move whose original stayed was reported done")
	}
	if _, ok := server.emails["a1"]["e1"]; !ok || server.copies != 1 {
		t.Fatalf("after the refused removal: original kept %v, copies %d", ok, server.copies)
	}

	gone, ref, err := moveJMAPEmailAcross(t.Context(), client, session, "a1", "a2", []string{"e1"}, "own-inbox", "support-inbox")
	if err != nil || gone {
		t.Fatalf("retry = %v, %v", gone, err)
	}
	if _, ok := server.emails["a1"]["e1"]; ok || server.copies != 1 || len(server.emails["a2"]) != 1 {
		t.Fatalf("after the retry: original kept %v, copies %d, in the shared account %d", ok, server.copies, len(server.emails["a2"]))
	}
	if ref != "a2:copy1" {
		t.Fatalf("moved email = %q, want the first copy", ref)
	}
}

// ticketMessage is an email all of whose copies have the same Message-ID,
// subject and date, whatever it says.
func ticketMessage(text string) string {
	return "From: Alex <alex@example.com>\r\nTo: support@example.com\r\nSubject: Ticket\r\nDate: Sun, 01 Nov 2026 08:59:00 +0000\r\nMessage-ID: <ticket@example.com>\r\n\r\n" + text + "\r\n"
}

// textsIn returns what the emails in a mailbox say, sorted.
func (f *accountsJMAPServer) textsIn(account, mailbox string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	texts := []string{}
	for _, email := range f.emails[account] {
		if email.mailboxes[mailbox] {
			_, text, _ := strings.Cut(email.raw, "\r\n\r\n")
			texts = append(texts, strings.TrimSpace(text))
		}
	}
	slices.Sort(texts)
	return texts
}

// The shared account can have a different email under the Message-ID of one
// moved to it. That one doesn't pass for a copy: the email is copied beside
// it, or stays when the server won't keep both. An email that is the same,
// as when it was sent to both addresses, isn't copied again.
func TestMoveJMAPEmailAcrossComparesTheEmails(t *testing.T) {
	const own, other = "The printer is on fire.", "The printer is fine."
	for _, test := range []struct {
		name string
		// there is the email the shared account has, in this mailbox.
		there, in        string
		further          string
		oneOfEach        bool
		want             error
		wantOwn, wantNew []string
	}{
		{name: "nothing there", wantNew: []string{own}},
		{name: "a different email there", there: other, in: "support-inbox", wantNew: []string{other, own}},
		{name: "the same email there", there: own, in: "support-inbox", wantNew: []string{own}},
		{name: "the same email in another mailbox", there: own, in: "support-sent", oneOfEach: true, wantNew: []string{own}},
		{name: "a different email and only one kept", there: other, in: "support-sent", oneOfEach: true, want: ErrImportKeptOther, wantOwn: []string{own}, wantNew: []string{}},
		{name: "a further copy that says something else", further: own + "\r\nTicket list, leave at any time", wantNew: []string{own, own + "\r\nTicket list, leave at any time"}},
		{name: "a further copy that is the same", further: own, wantNew: []string{own}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newAccountsJMAPServer(t)
			server.oneOfEach, server.searchLags = test.oneOfEach, true
			server.emails["a1"]["e1"] = accountsJMAPEmail{mailboxes: map[string]bool{"own-inbox": true}, messageID: "ticket@example.com", raw: ticketMessage(own)}
			ids := []string{"e1"}
			if test.further != "" {
				server.emails["a1"]["e2"] = accountsJMAPEmail{mailboxes: map[string]bool{"own-inbox": true}, messageID: "ticket@example.com", raw: "Received: by mail.example.com\r\n" + ticketMessage(test.further)}
				ids = append(ids, "e2")
			}
			if test.there != "" {
				server.emails["a2"]["s1"] = accountsJMAPEmail{mailboxes: map[string]bool{test.in: true}, messageID: "ticket@example.com", raw: "Received: by mail.example.com\r\n" + ticketMessage(test.there)}
			}
			client := &jmap.Client{HTTP: server.Client()}
			session, err := client.Session(t.Context(), server.URL+"/.well-known/jmap")
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = moveJMAPEmailAcross(t.Context(), client, session, "a1", "a2", ids, "own-inbox", "support-inbox")
			if !errors.Is(err, test.want) || (test.want == nil && err != nil) {
				t.Fatalf("move = %v, want %v", err, test.want)
			}
			if test.wantOwn == nil {
				test.wantOwn = []string{}
			}
			if left, moved := server.textsIn("a1", "own-inbox"), server.textsIn("a2", "support-inbox"); !slices.Equal(left, test.wantOwn) || !slices.Equal(moved, test.wantNew) {
				t.Fatalf("left %q, moved %q; want %q and %q", left, moved, test.wantOwn, test.wantNew)
			}
			// Without another email to compare with, nothing is read.
			if test.there == "" && test.further == "" && server.downloads != 0 {
				t.Fatalf("read %d originals", server.downloads)
			}
		})
	}
}

// A further copy that is also in another mailbox only leaves the one the
// email is moved out of.
func TestMoveJMAPEmailAcrossKeepsACopyInItsOtherMailbox(t *testing.T) {
	server := newAccountsJMAPServer(t)
	for id, mailboxes := range map[string]map[string]bool{"e1": {"own-inbox": true}, "e2": {"own-inbox": true, "own-work": true}} {
		server.emails["a1"][id] = accountsJMAPEmail{mailboxes: mailboxes, messageID: "ticket@example.com", raw: ticketMessage("The printer is on fire.")}
	}
	client := &jmap.Client{HTTP: server.Client()}
	session, err := client.Session(t.Context(), server.URL+"/.well-known/jmap")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := moveJMAPEmailAcross(t.Context(), client, session, "a1", "a2", []string{"e1", "e2"}, "own-inbox", "support-inbox"); err != nil {
		t.Fatal(err)
	}
	if inbox, work, moved := server.textsIn("a1", "own-inbox"), server.textsIn("a1", "own-work"), server.textsIn("a2", "support-inbox"); len(inbox) != 0 || len(work) != 1 || len(moved) != 1 {
		t.Fatalf("in the Inbox %d, in Work %d, moved %d", len(inbox), len(work), len(moved))
	}
}

// An email too large to read is still known by its size after a move whose
// original stayed, so trying again makes no second copy.
func TestMoveJMAPEmailAcrossCopiesALargeEmailOnce(t *testing.T) {
	server := newAccountsJMAPServer(t)
	server.emails["a1"]["e1"] = accountsJMAPEmail{mailboxes: map[string]bool{"own-inbox": true}, messageID: "ticket@example.com", raw: ticketMessage(strings.Repeat("Printer log. ", 100))}
	server.refuseDestroys = 1
	client := &jmap.Client{HTTP: server.Client()}
	session, err := client.Session(t.Context(), server.URL+"/.well-known/jmap")
	if err != nil {
		t.Fatal(err)
	}
	ctx := message.WithDownloadLimit(t.Context(), 100)
	if _, _, err := moveJMAPEmailAcross(ctx, client, session, "a1", "a2", []string{"e1"}, "own-inbox", "support-inbox"); err == nil {
		t.Fatal("a move whose original stayed was reported done")
	}
	if _, _, err := moveJMAPEmailAcross(ctx, client, session, "a1", "a2", []string{"e1"}, "own-inbox", "support-inbox"); err != nil {
		t.Fatal(err)
	}
	if left, moved := server.textsIn("a1", "own-inbox"), server.textsIn("a2", "support-inbox"); len(left) != 0 || len(moved) != 1 || server.copies != 1 || server.downloads != 0 {
		t.Fatalf("left %d, moved %d, copied %d times, read %d", len(left), len(moved), server.copies, server.downloads)
	}
}

// A move into another account whose source mailbox isn't known, or isn't in
// the email's own account, is refused before anything is copied, so the
// original never stays beside a copy.
func TestMoveJMAPEmailAcrossRefusesAnUnknownSourceMailbox(t *testing.T) {
	server := newAccountsJMAPServer(t)
	server.emails["a1"]["e1"] = accountsJMAPEmail{mailboxes: map[string]bool{"own-inbox": true}, messageID: "ticket@example.com"}
	cfg := &models.AccountConfig{Provider: "jmap", JMAPSessionURL: server.URL + "/.well-known/jmap", Username: "ana@example.com", JMAPAllowPlaintext: true, JMAPAllowPrivate: true}
	for name, from := range map[string]string{
		"no source mailbox":            "",
		"an account no longer offered": "a3:own-inbox",
		"another account's mailbox":    "a2:support-inbox",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := ApplyJMAPMutationMoving(t.Context(), cfg, "secret", JMAPMutation{
				Kind: storage.MessageMutationMove, EmailID: "e1", FromMailboxID: from, ToMailboxID: "a2:support-inbox",
			})
			if err == nil {
				t.Fatal("the move was reported done")
			}
			if _, ok := server.emails["a1"]["e1"]; !ok || server.copies != 0 {
				t.Fatalf("original kept %v, copies %d; want the original alone and no copy", ok, server.copies)
			}
		})
	}
}

// A shared mailbox's address sends from that mailbox's account when the
// server gives the login an identity there, and otherwise from the login's
// own, if it may send as the address.
func TestJMAPSendingIdentityFallsBackToTheLoginsAccount(t *testing.T) {
	server := newAccountsJMAPServer(t)
	client := &jmap.Client{HTTP: server.Client()}
	session, err := client.Session(t.Context(), server.URL+"/.well-known/jmap")
	if err != nil {
		t.Fatal(err)
	}
	session.Accounts["a2"].AccountCapabilities[jmap.CapabilitySubmission] = json.RawMessage(`{}`)
	cases := []struct {
		name        string
		identities  map[string][]string
		wantAccount string
		wantOK      bool
	}{
		{"identity in the shared account", map[string][]string{"a1": {"ana@example.com"}, "a2": {"support@example.com"}}, "a2", true},
		{"identity only in the login's", map[string][]string{"a1": {"ana@example.com", "support@example.com"}}, "a1", true},
		{"no identity anywhere", map[string][]string{"a1": {"ana@example.com"}}, "", false},
	}
	for _, c := range cases {
		server.identities = c.identities
		account, _, ok, err := jmapSendingIdentity(t.Context(), client, session, "support@example.com")
		if err != nil || ok != c.wantOK || account != c.wantAccount {
			t.Errorf("%s: account %q, ok %v, %v", c.name, account, ok, err)
		}
	}
}

// A draft whose From moved from a shared mailbox to the login's own address
// is saved in the login's account, and the earlier version in the shared one
// removed: a removal the server refuses is reported, not left as a second
// draft unnoticed.
func TestReplaceJMAPDraftAcrossAccountsReportsARefusedRemoval(t *testing.T) {
	for _, refused := range []bool{false, true} {
		server := newAccountsJMAPServer(t)
		server.emails["a2"]["old"] = accountsJMAPEmail{mailboxes: map[string]bool{"a2-drafts": true}, messageID: "notes@example.com"}
		if refused {
			server.refuseDestroys = 1
		}
		drafts := NewJMAPDrafts(&models.AccountConfig{Provider: "jmap", JMAPSessionURL: server.URL + "/.well-known/jmap", Username: "ana@example.com", JMAPAllowPlaintext: true, JMAPAllowPrivate: true}, "secret")
		mime := []byte("From: Ana <ana@example.com>\r\nMessage-ID: <notes@example.com>\r\nSubject: Notes\r\n\r\nDraft text\r\n")

		saved, err := drafts.ReplaceDraft(t.Context(), "a2:old", mime)

		if saved == "" || strings.Contains(saved, ":") {
			t.Fatalf("refused %v: saved as %q, want in the login's own account", refused, saved)
		}
		_, kept := server.emails["a2"]["old"]
		if refused && (err == nil || !kept) {
			t.Fatalf("refused removal: err %v, earlier draft kept %v; want the refusal reported", err, kept)
		}
		if !refused && (err != nil || kept) {
			t.Fatalf("removal: err %v, earlier draft kept %v", err, kept)
		}
	}
}
