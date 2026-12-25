package mail

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// JMAPMutation is one queued change to a JMAP email, with the server ids it
// needs: the email, and for a move the mailboxes it leaves and enters.
// FolderCopyIDs are further emails of the same message in that mailbox, which
// the change reaches too.
type JMAPMutation struct {
	Kind          string
	TargetValue   bool
	FlagColor     keywords.FlagColor
	EmailID       string
	FolderCopyIDs []string
	FromMailboxID string
	ToMailboxID   string
}

// ApplyJMAPMutation sends one queued change to the JMAP server as a single
// Email/set. Read and starred patch their keywords; a move swaps one
// mailbox for another, leaving others the email is in; a delete destroys the
// email for good, as Gofer's delete does for Gmail and Outlook. It reports
// gone when the server has none of the emails any more, which needs no retry.
func ApplyJMAPMutation(ctx context.Context, cfg *models.AccountConfig, password string, m JMAPMutation) (gone bool, err error) {
	gone, _, err = ApplyJMAPMutationMoving(ctx, cfg, password, m)
	return gone, err
}

// ApplyJMAPMutationMoving is ApplyJMAPMutation that also gives the email's
// new stored id when a move took it into another JMAP account, as between the
// login's own mailbox and one shared with it, where the server makes a new
// email; it is "" when the email kept its id.
func ApplyJMAPMutationMoving(ctx context.Context, cfg *models.AccountConfig, password string, m JMAPMutation) (gone bool, movedID string, err error) {
	if m.EmailID == "" {
		return false, "", errors.New("JMAP email identity is unavailable")
	}
	client, session, err := openJMAPSession(ctx, cfg, password)
	if err != nil {
		return false, "", err
	}
	account, emailIDs, err := jmapIDsIn(session, append([]string{m.EmailID}, m.FolderCopyIDs...))
	if err != nil {
		return false, "", err
	}
	if m.Kind == storage.MessageMutationMove {
		if m.ToMailboxID == "" {
			return false, "", errors.New("JMAP move destination has no mailbox identity")
		}
		toAccount, toMailbox, err := jmapAccountOf(session, m.ToMailboxID)
		if err != nil {
			return false, "", err
		}
		fromAccount, from, err := jmapAccountOf(session, m.FromMailboxID)
		if err != nil {
			return false, "", fmt.Errorf("find the mailbox the email leaves: %w", err)
		}
		if toAccount != account {
			// Across accounts the email is copied and the original removed
			// from the mailbox it leaves. Without that mailbox, in the
			// email's own account, the original would stay beside the copy.
			if from == "" || fromAccount != account {
				return false, "", errors.New("the mailbox the email leaves is unknown, so it was not moved to another account")
			}
			return moveJMAPEmailAcross(ctx, client, session, account, toAccount, emailIDs, from, toMailbox)
		}
		m.FromMailboxID, m.ToMailboxID = from, toMailbox
	}
	gone, err = applyJMAPMutationIn(ctx, client, session, account, emailIDs, m)
	return gone, "", err
}

// moveJMAPEmailAcross moves an email out of fromMailbox into a mailbox of
// another JMAP account: the server copies it there, keywords and all, and
// then the original goes, or, when it is in other mailboxes of its account
// too, only leaves fromMailbox. emailIDs are the email and further copies of
// the message in that mailbox, which go with it: a copy that says something
// else, such as one a mailing list added to, is copied too. Nothing goes
// before each email has its copy. A move tried again, after one that copied
// the email but could not remove the original, finds the copy it made and
// makes no second one.
func moveJMAPEmailAcross(ctx context.Context, client *jmap.Client, session *jmap.Session, fromAccount, toAccount string, emailIDs []string, fromMailbox, toMailbox string) (bool, string, error) {
	current, err := client.GetEmails(ctx, session, fromAccount, emailIDs, append([]string{"keywords", "mailboxIds", "receivedAt"}, jmapCompareProperties...))
	if err != nil {
		return false, "", err
	}
	var originals []jmap.Email
	for _, id := range emailIDs {
		if i := slices.IndexFunc(current.List, func(email jmap.Email) bool { return email.ID == id }); i >= 0 {
			originals = append(originals, current.List[i])
		}
	}
	if len(originals) == 0 || originals[0].ID != emailIDs[0] {
		return true, "", nil
	}
	move := jmapMoveAcross{client: client, session: session, fromAccount: fromAccount, toAccount: toAccount, toMailbox: toMailbox}
	ref := ""
	leave := map[string]jmap.PatchObject{}
	var left, destroy []string
	for i, original := range originals {
		copied := false
		for _, earlier := range originals[:i] {
			if copied, err = move.same(ctx, original, fromAccount, earlier); err != nil {
				return false, ref, err
			}
			if copied {
				break
			}
		}
		if !copied {
			moved, err := move.copy(ctx, original)
			if err != nil {
				return false, ref, err
			}
			if ref == "" {
				ref = jmapRefIn(session, toAccount, moved)
			}
		}
		elsewhere := false
		for mailbox, in := range original.MailboxIDs {
			if in && mailbox != fromMailbox {
				elsewhere = true
			}
		}
		if elsewhere {
			// Kept for its other mailboxes, it only leaves this one; it is
			// never destroyed.
			leave[original.ID] = jmap.PatchObject{"mailboxIds/" + fromMailbox: nil}
			left = append(left, original.ID)
		} else {
			destroy = append(destroy, original.ID)
		}
	}
	if len(left) > 0 {
		result, err := client.SetEmails(ctx, session, jmap.EmailSet{AccountID: fromAccount, Update: leave})
		if err == nil {
			err = jmapSetFailure(result.NotUpdated, left, false)
		}
		if err != nil {
			return false, ref, fmt.Errorf("take the email out of the mailbox it left: %w", err)
		}
	}
	if len(destroy) > 0 {
		result, err := client.SetEmails(ctx, session, jmap.EmailSet{AccountID: fromAccount, Destroy: destroy})
		if err == nil {
			err = jmapSetFailure(result.NotDestroyed, destroy, true)
		}
		if err != nil {
			return false, ref, fmt.Errorf("remove the original after the move: %w", err)
		}
	}
	return false, ref, nil
}

// jmapCompareProperties are the properties jmapMoveAcross.same needs.
var jmapCompareProperties = []string{"id", "blobId", "size", "messageId", "sentAt"}

// jmapMoveAcross copies the emails of one move to a mailbox of another JMAP
// account.
type jmapMoveAcross struct {
	client                 *jmap.Client
	session                *jmap.Session
	fromAccount, toAccount string
	toMailbox              string
	// digests are what the emails read so far say, by account and id.
	digests map[string]string
}

// copy makes sure the mailbox has the email and returns the id it has there.
// Different emails can have the same Message-ID, so one the account has
// already only counts when it says the same.
func (m *jmapMoveAcross) copy(ctx context.Context, original jmap.Email) (string, error) {
	if len(original.MessageID) > 0 {
		window := jmap.Window{From: original.ReceivedAt.Add(-time.Minute), To: original.ReceivedAt.Add(time.Minute)}
		ids, err := m.client.FindEmails(ctx, m.session, m.toAccount, m.toMailbox, original.MessageID[0], []jmap.Window{window})
		if err != nil {
			return "", fmt.Errorf("look for an earlier copy of the email: %w", err)
		}
		if len(ids) > 0 {
			found, err := m.client.GetEmails(ctx, m.session, m.toAccount, ids, jmapCompareProperties)
			if err != nil {
				return "", fmt.Errorf("look for an earlier copy of the email: %w", err)
			}
			for _, email := range found.List {
				same, err := m.same(ctx, original, m.toAccount, email)
				if err != nil {
					return "", err
				}
				if same {
					return email.ID, nil
				}
			}
		}
	}
	moved, err := m.client.CopyEmail(ctx, m.session, m.fromAccount, m.toAccount, original.ID, m.toMailbox, original.Keywords)
	var exists *jmap.SetError
	if !errors.As(err, &exists) || exists.Type != "alreadyExists" || exists.ExistingID == "" {
		return moved, err
	}
	// The other account has this message already, as a shared mailbox has
	// its own sent copy of a message sent to the login: it is put in the
	// mailbox moved to, and the original goes. A server that goes by the
	// Message-ID can also mean a different one; then the original stays.
	found, err := m.client.GetEmails(ctx, m.session, m.toAccount, []string{exists.ExistingID}, jmapCompareProperties)
	if err != nil {
		return "", fmt.Errorf("read the email already there: %w", err)
	}
	if len(found.List) == 0 {
		return "", errors.New("the JMAP server no longer has the email it answered with")
	}
	same, err := m.same(ctx, original, m.toAccount, found.List[0])
	if err != nil {
		return "", err
	}
	if !same {
		return "", ErrImportKeptOther
	}
	result, err := m.client.SetEmails(ctx, m.session, jmap.EmailSet{AccountID: m.toAccount, Update: map[string]jmap.PatchObject{
		exists.ExistingID: jmap.MovePatch("", m.toMailbox),
	}})
	if err == nil {
		err = jmapSetFailure(result.NotUpdated, []string{exists.ExistingID}, false)
	}
	if err != nil {
		return "", fmt.Errorf("put the email already there in the mailbox: %w", err)
	}
	return exists.ExistingID, nil
}

// same reports whether an email of an account is the same message as the one
// being moved. Emails sent at another time aren't, which saves reading them.
func (m *jmapMoveAcross) same(ctx context.Context, original jmap.Email, account string, email jmap.Email) (bool, error) {
	if !original.SentAt.Equal(email.SentAt) {
		return false, nil
	}
	own, err := m.digest(ctx, m.fromAccount, original)
	if err != nil {
		return false, err
	}
	other, err := m.digest(ctx, account, email)
	return err == nil && own == other, err
}

// digest returns what an email says, as message.ContentDigest does. One too
// large to read goes by its Message-ID, date and exact size, which a copy
// the server made shares.
func (m *jmapMoveAcross) digest(ctx context.Context, account string, email jmap.Email) (string, error) {
	key := account + ":" + email.ID
	if digest, ok := m.digests[key]; ok {
		return digest, nil
	}
	raw, err := downloadJMAPEmail(ctx, m.client, m.session, account, email)
	var tooLarge *message.TooLargeError
	var digest string
	switch {
	case errors.As(err, &tooLarge):
		digest = fmt.Sprintf("%q sent %d, %d bytes", email.MessageID, email.SentAt.Unix(), email.Size)
	case err != nil:
		return "", fmt.Errorf("read the email to compare it: %w", err)
	default:
		digest = message.ContentDigest(raw)
	}
	if m.digests == nil {
		m.digests = map[string]string{}
	}
	m.digests[key] = digest
	return digest, nil
}

// jmapSetFailure is the first of ids a set call did not change, as its
// response's notUpdated or notDestroyed lists them. With goneIsDone, an email
// already gone (notFound) counts as destroyed.
func jmapSetFailure(failed map[string]jmap.SetError, ids []string, goneIsDone bool) error {
	for _, id := range ids {
		failure, ok := failed[id]
		if !ok || (goneIsDone && failure.Type == "notFound") {
			continue
		}
		return fmt.Errorf("email %s: %w", id, &failure)
	}
	return nil
}

// applyJMAPMutationIn sends one change to emails of one JMAP account.
func applyJMAPMutationIn(ctx context.Context, client *jmap.Client, session *jmap.Session, account string, emailIDs []string, m JMAPMutation) (gone bool, err error) {
	var patch jmap.PatchObject
	switch m.Kind {
	case storage.MessageMutationRead:
		patch = jmap.KeywordPatch(jmap.KeywordSeen, m.TargetValue)
	case storage.MessageMutationStarred:
		patch = jmapStarredPatch(m.TargetValue, m.FlagColor)
	case storage.MessageMutationMove:
		if m.ToMailboxID == "" {
			return false, errors.New("JMAP move destination has no mailbox identity")
		}
		patch = jmap.MovePatch(m.FromMailboxID, m.ToMailboxID)
	case storage.MessageMutationDelete:
	default:
		return false, fmt.Errorf("unsupported JMAP mutation %q", m.Kind)
	}
	args := jmap.EmailSet{AccountID: account}
	if m.Kind == storage.MessageMutationDelete {
		args.Destroy = emailIDs
	} else {
		args.Update = map[string]jmap.PatchObject{}
		for _, id := range emailIDs {
			args.Update[id] = patch
		}
	}
	result, err := client.SetEmails(ctx, session, args)
	if err != nil {
		return false, err
	}
	gone = true
	for _, id := range emailIDs {
		failure, failed := result.NotUpdated[id]
		if m.Kind == storage.MessageMutationDelete {
			failure, failed = result.NotDestroyed[id]
		}
		switch {
		case !failed:
			gone = false
		case failure.Type != "notFound":
			return false, &failure
		}
	}
	return gone, nil
}

// JMAPBatchEmail is one message of a batched change: its email, and the
// further emails of the same message in that mailbox.
type JMAPBatchEmail struct {
	EmailID       string
	FolderCopyIDs []string
}

// jmapDefaultObjectsInSet is used when the server does not say how many
// objects one Email/set may name.
const jmapDefaultObjectsInSet = 500

// ApplyJMAPBatch sends one read, starred or delete change for many
// messages' emails, in as few Email/set requests as the server's
// maxObjectsInSet allows: read and starred patch their keywords, and a
// delete destroys the emails for good, as single changes do. failures[i] is
// nil when emails[i] changed or the server no longer has it, and gone[i]
// tells the latter apart. err is set when no request could be sent at all.
func ApplyJMAPBatch(ctx context.Context, cfg *models.AccountConfig, password string, mutation storage.MessageMutation, emails []JMAPBatchEmail) (failures []error, gone []bool, err error) {
	client, session, err := openJMAPSession(ctx, cfg, password)
	if err != nil {
		return nil, nil, err
	}
	// Each JMAP account, the login's own and every shared one, gets its own
	// requests, with its own ids.
	failures, gone = make([]error, len(emails)), make([]bool, len(emails))
	groups := map[string][]int{}
	var order []string
	byAccount := map[string][]JMAPBatchEmail{}
	for i, email := range emails {
		account, ids, err := jmapIDsIn(session, append([]string{email.EmailID}, email.FolderCopyIDs...))
		if err != nil {
			failures[i] = err
			continue
		}
		if _, ok := groups[account]; !ok {
			order = append(order, account)
		}
		groups[account] = append(groups[account], i)
		byAccount[account] = append(byAccount[account], JMAPBatchEmail{EmailID: ids[0], FolderCopyIDs: ids[1:]})
	}
	for _, account := range order {
		groupFailures, groupGone, err := applyJMAPBatchIn(ctx, client, session, account, mutation, byAccount[account])
		if err != nil {
			if len(order) == 1 {
				return nil, nil, err
			}
			for _, i := range groups[account] {
				failures[i] = err
			}
			continue
		}
		for n, i := range groups[account] {
			failures[i], gone[i] = groupFailures[n], groupGone[n]
		}
	}
	return failures, gone, nil
}

// applyJMAPBatchIn is ApplyJMAPBatch for emails of one JMAP account, by the
// server's ids.
func applyJMAPBatchIn(ctx context.Context, client *jmap.Client, session *jmap.Session, account string, mutation storage.MessageMutation, emails []JMAPBatchEmail) (failures []error, gone []bool, err error) {
	kind, target := mutation.Kind, mutation.TargetValue
	var patch jmap.PatchObject
	switch kind {
	case storage.MessageMutationRead:
		patch = jmap.KeywordPatch(jmap.KeywordSeen, target)
	case storage.MessageMutationStarred:
		patch = jmapStarredPatch(target, mutation.TargetFlagColor)
	case storage.MessageMutationDelete:
	default:
		return nil, nil, fmt.Errorf("unsupported JMAP batch mutation %q", kind)
	}
	limit := session.Core.MaxObjectsInSet
	if limit <= 0 {
		limit = jmapDefaultObjectsInSet
	}
	failures = make([]error, len(emails))
	gone = make([]bool, len(emails))
	var ids []string
	first := 0
	send := func(end int) {
		args := jmap.EmailSet{AccountID: account}
		if kind == storage.MessageMutationDelete {
			args.Destroy = ids
		} else {
			args.Update = map[string]jmap.PatchObject{}
			for _, id := range ids {
				args.Update[id] = patch
			}
		}
		result, err := client.SetEmails(ctx, session, args)
		for i := first; i < end; i++ {
			if err != nil {
				failures[i] = err
				continue
			}
			gone[i] = true
			for _, id := range append([]string{emails[i].EmailID}, emails[i].FolderCopyIDs...) {
				failure, failed := result.NotUpdated[id]
				if kind == storage.MessageMutationDelete {
					failure, failed = result.NotDestroyed[id]
				}
				switch {
				case !failed:
					gone[i] = false
				case failure.Type != "notFound":
					failures[i], gone[i] = &failure, false
				}
				if failures[i] != nil {
					break
				}
			}
		}
		ids = nil
	}
	for i, email := range emails {
		emailIDs := append([]string{email.EmailID}, email.FolderCopyIDs...)
		if len(ids) > 0 && len(ids)+len(emailIDs) > limit {
			send(i)
			first = i
		}
		ids = append(ids, emailIDs...)
	}
	if len(ids) > 0 {
		send(len(emails))
	}
	return failures, gone, nil
}

func jmapStarredPatch(starred bool, color keywords.FlagColor) jmap.PatchObject {
	patch := jmap.KeywordPatch(jmap.KeywordFlagged, starred)
	if starred && color == 0 {
		return patch
	}
	for i, name := range keywords.FlagBitKeywords() {
		on := starred && color.Valid() && int(color)&(1<<i) != 0
		maps.Copy(patch, jmap.KeywordPatch(strings.ToLower(name), on))
	}
	return patch
}

// openJMAPMail opens the account's JMAP session and gives its mail account.
func openJMAPMail(ctx context.Context, cfg *models.AccountConfig, password string) (*jmap.Client, *jmap.Session, string, error) {
	client, err := newJMAPAccountClient(cfg, password)
	if err != nil {
		return nil, nil, "", err
	}
	session, err := client.Session(ctx, cfg.JMAPSessionURL)
	if err != nil {
		return nil, nil, "", fmt.Errorf("JMAP session: %w", err)
	}
	account := session.PrimaryAccount(jmap.CapabilityMail)
	if account == "" {
		return nil, nil, "", errors.New("the JMAP server offers no mail account for this login")
	}
	return client, session, account, nil
}

// JMAPSpamKeyword gives the JMAP spelling of a spam training keyword, which
// IMAP spells $Junk and $NotJunk, and reports whether name is one.
func JMAPSpamKeyword(name string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "$junk":
		return "$junk", true
	case "$notjunk":
		return "$notjunk", true
	}
	return "", false
}

// SetJMAPKeyword adds a keyword label to JMAP emails, the copies of one
// message, or removes it. Servers may match keywords exactly, so a removal
// reads the emails' keywords first and clears the keyword in every casing
// each email carries. It reports gone when the server has none of the emails
// any more, which needs no retry.
func SetJMAPKeyword(ctx context.Context, cfg *models.AccountConfig, password string, emailIDs []string, keyword string, add bool) (gone bool, err error) {
	if len(emailIDs) == 0 || emailIDs[0] == "" {
		return false, errors.New("JMAP email identity is unavailable")
	}
	client, session, err := openJMAPSession(ctx, cfg, password)
	if err != nil {
		return false, err
	}
	account, emailIDs, err := jmapIDsIn(session, emailIDs)
	if err != nil {
		return false, err
	}
	update := map[string]jmap.PatchObject{}
	if add {
		for _, id := range emailIDs {
			update[id] = jmap.KeywordPatch(keyword, true)
		}
	} else {
		current, err := client.GetEmails(ctx, session, account, emailIDs, []string{"keywords"})
		if err != nil {
			return false, err
		}
		if len(current.List) == 0 {
			return true, nil
		}
		for _, email := range current.List {
			patch := jmap.PatchObject{}
			for name, on := range email.Keywords {
				if on && strings.EqualFold(name, keyword) {
					maps.Copy(patch, jmap.KeywordPatch(name, false))
				}
			}
			if len(patch) > 0 {
				update[email.ID] = patch
			}
		}
		if len(update) == 0 {
			return false, nil
		}
	}
	result, err := client.SetEmails(ctx, session, jmap.EmailSet{AccountID: account, Update: update})
	if err != nil {
		return false, err
	}
	gone = true
	for id := range update {
		failure, failed := result.NotUpdated[id]
		switch {
		case !failed:
			gone = false
		case failure.Type != "notFound":
			return false, &failure
		}
	}
	return gone, nil
}

// applyJMAPMutation replays one queued change of a JMAP account in a routed
// worker, then records it as IMAP changes are recorded.
func (s *UserIMAP) applyJMAPMutation(ctx context.Context, scope *userIMAPScope, mutation storage.MessageMutation, info storage.MessageMutationInfo) error {
	if mutation.AccountID != scope.id || info.AccountID != scope.id || mutation.ProviderType != storage.MessageMutationProviderJMAP || info.AccountProvider != "jmap" {
		return errors.New("queued mutation account or provider changed")
	}
	request := JMAPMutation{Kind: mutation.Kind, TargetValue: mutation.TargetValue, FlagColor: mutation.TargetFlagColor, EmailID: info.RemoteMessageID, FolderCopyIDs: info.FolderCopyIDs}
	if mutation.IsScopedFlagColor() {
		request.FolderCopyIDs = nil
	}
	if mutation.Kind == storage.MessageMutationMove {
		if err := scope.call(ctx, func(db *storage.DB) error {
			var err error
			if request.FromMailboxID, err = db.GetFolderProviderRemoteID(ctx, mutation.FolderID); err != nil {
				return err
			}
			request.ToMailboxID, err = db.GetFolderProviderRemoteID(ctx, mutation.DestinationFolderID)
			return err
		}); err != nil {
			return err
		}
	}
	gone, movedID, err := ApplyJMAPMutationMoving(ctx, scope.config, scope.password, request)
	if err != nil {
		return err
	}
	if movedID != "" {
		request.EmailID = movedID
	}
	return scope.call(ctx, func(db *storage.DB) error {
		switch {
		case gone && mutation.TargetFlagCopy != "":
			return db.DiscardMessageMutation(ctx, mutation.ID)
		case mutation.Kind == storage.MessageMutationDelete:
			if err := db.CompleteMessageDeleteMutation(ctx, mutation.ID); err != nil {
				return err
			}
			if gone {
				return db.ConfirmMessageDeleteMutation(ctx, mutation.ID)
			}
			return nil
		case mutation.Kind == storage.MessageMutationMove && !gone:
			// JMAP ids stay the same when an email changes mailbox.
			if err := db.AdvanceMessageMoveMutation(ctx, mutation.ID, mutation.DestinationFolderID, request.EmailID, 0); err != nil {
				return err
			}
		}
		return db.CompleteMessageMutation(ctx, mutation.ID)
	})
}
