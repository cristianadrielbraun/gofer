package handler

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// An MCP token can be limited to some of the user's mailboxes: an account's
// own mail, and each shared mailbox it opens. A mailbox not allowed does not
// exist for the token: its folders, messages, unread mail and From addresses
// are left out everywhere, nothing in it can be changed or sent from it, and
// an ID of something in it is answered like an ID of nothing.
//
// A token for every mailbox, the default, also reaches the ones added later;
// a limited one only those chosen. A limited token cannot manage accounts or
// settings, which reach every mailbox.

func mcpOwnMailboxKey(accountID string) string { return "account:" + accountID }

func mcpSharedMailboxKey(accountID, mailbox string) string {
	return "shared:" + accountID + ":" + strings.ToLower(strings.TrimSpace(mailbox))
}

// mcpFolderMailboxKey is the mailbox a folder is in.
func mcpFolderMailboxKey(accountID, sharedMailbox string) string {
	if sharedMailbox != "" {
		return mcpSharedMailboxKey(accountID, sharedMailbox)
	}
	return mcpOwnMailboxKey(accountID)
}

// mcpIdentityMailboxKey is the mailbox a From address belongs to: a shared
// mailbox's for the identity made for it, else the account's own.
func mcpIdentityMailboxKey(accountID string, identity models.Identity) string {
	if identity.SharedMailbox != "" {
		return mcpSharedMailboxKey(accountID, identity.SharedMailbox)
	}
	return mcpOwnMailboxKey(accountID)
}

// mcpMailboxPolicy is what one token may reach.
type mcpMailboxPolicy struct {
	allowed map[string]bool // nil: every mailbox
}

func mcpPolicyFrom(keys []string) mcpMailboxPolicy {
	if len(keys) == 0 {
		return mcpMailboxPolicy{}
	}
	p := mcpMailboxPolicy{allowed: map[string]bool{}}
	for _, key := range keys {
		p.allowed[key] = true
	}
	return p
}

// Limited reports a token for some mailboxes only.
func (p mcpMailboxPolicy) Limited() bool { return p.allowed != nil }

func (p mcpMailboxPolicy) Allows(key string) bool { return p.allowed == nil || p.allowed[key] }

func (p mcpMailboxPolicy) AllowsFolder(accountID, sharedMailbox string) bool {
	return p.Allows(mcpFolderMailboxKey(accountID, sharedMailbox))
}

// AllowsAccount reports whether any mailbox of the account is allowed.
func (p mcpMailboxPolicy) AllowsAccount(accountID string) bool {
	return p.allowed == nil || len(p.mailboxesOf(accountID)) > 0
}

// AllowsWholeAccount reports whether every mailbox of the account is allowed.
func (p mcpMailboxPolicy) AllowsWholeAccount(account models.Account) bool {
	if !p.Allows(mcpOwnMailboxKey(account.ID)) {
		return false
	}
	for _, folder := range account.Folders {
		if !p.AllowsFolder(account.ID, folder.SharedMailbox) {
			return false
		}
	}
	return true
}

// mailboxesOf are the account's mailboxes a limited token may reach, as
// folders name them: "" for the account's own, else the shared mailbox's
// address.
func (p mcpMailboxPolicy) mailboxesOf(accountID string) []string {
	var mailboxes []string
	if p.allowed[mcpOwnMailboxKey(accountID)] {
		mailboxes = append(mailboxes, "")
	}
	for key := range p.allowed {
		if mailbox, ok := strings.CutPrefix(key, "shared:"+accountID+":"); ok {
			mailboxes = append(mailboxes, mailbox)
		}
	}
	return mailboxes
}

type mcpPolicyKey struct{}

// withMCPPolicy puts what a token may reach in ctx, for the tools and for the
// changes storage makes to every copy of a message.
func withMCPPolicy(ctx context.Context, p mcpMailboxPolicy) context.Context {
	if p.Limited() {
		ctx = storage.WithMailboxLimit(ctx, p.mailboxesOf)
	}
	return context.WithValue(ctx, mcpPolicyKey{}, p)
}

func mcpPolicy(ctx context.Context) mcpMailboxPolicy {
	p, _ := ctx.Value(mcpPolicyKey{}).(mcpMailboxPolicy)
	return p
}

// errMCPNotInMailboxes is a limited token's answer to an ID it can't use. It
// is the same for something in another mailbox and for nothing at all, so the
// token can't find out what the other mailboxes hold by trying IDs.
func errMCPNotInMailboxes(what string) error {
	return fmt.Errorf("no %s with that ID in the mailboxes this token may reach (Settings > Advanced > AI access)", what)
}

// errMCPLimitedToken is a tool that reaches every mailbox, refused to a token
// limited to some.
var errMCPLimitedToken = errors.New("this token is limited to some mailboxes, so it cannot reach contacts or manage accounts or settings, which span every mailbox")

// mcpCheckFolder refuses a folder of a mailbox the token may not reach. A
// folder of every account ("inbox", "starred" and the like) is refused to a
// limited token even with an account: it holds that account's shared
// mailboxes too, and Starred every account's starred mail.
func (h *Handler) mcpCheckFolder(ctx context.Context, userID, folderID string) error {
	p := mcpPolicy(ctx)
	if !p.Limited() {
		return nil
	}
	// The routes the tools run through ignore space around an ID.
	folderID = strings.TrimSpace(folderID)
	if isCombinedFolderID(folderID) {
		return errors.New("this token is limited to some mailboxes, so it cannot open folders that combine mailboxes: give the folder's own ID (list_folders)")
	}
	var folderAccount, mailbox string
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		if folderAccount, err = db.GetFolderAccountID(ctx, folderID); err != nil || folderAccount == "" {
			return err
		}
		mailbox, err = db.FolderSharedMailbox(ctx, folderID)
		return err
	})
	if err != nil {
		return err
	}
	if folderAccount == "" || !p.AllowsFolder(folderAccount, mailbox) {
		return errMCPNotInMailboxes("folder")
	}
	return nil
}

// isCombinedFolderID reports a folder of every account.
func isCombinedFolderID(folderID string) bool {
	switch folderID {
	case "inbox", "starred", "sent", "drafts", "scheduled", "archive", "all", "spam", "trash":
		return true
	}
	return false
}

// mcpReachMessages refuses targets in a mailbox the token may not reach, and
// points each at the message's copy in one it may, so a message that is in
// other mailboxes too changes only there. A limited token acts on messages
// one by one, not whole conversations, which can reach into other mailboxes.
func (h *Handler) mcpReachMessages(ctx context.Context, userID string, targets []messageBulkTarget) error {
	if !mcpPolicy(ctx).Limited() {
		return nil
	}
	for i, target := range targets {
		if target.Thread {
			return errors.New("this token is limited to some mailboxes, so it acts on messages, not whole conversations: leave thread out")
		}
		id, err := strconv.ParseInt(target.ID, 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("%q is not a message ID", target.ID)
		}
		if targets[i].FolderID, err = h.mcpMessageFolder(ctx, userID, id); err != nil {
			return err
		}
	}
	return nil
}

// mcpMessageFolder is the folder of the copy of a message a limited token
// may reach, its Inbox before others. A message with no such copy is refused.
// For a token that reaches every mailbox it is "", any copy.
func (h *Handler) mcpMessageFolder(ctx context.Context, userID string, id int64) (string, error) {
	info, err := h.mcpReachableCopy(ctx, userID, id)
	if err != nil || info == nil {
		return "", err
	}
	return info.FolderID, nil
}

// mcpReachableCopy is mcpMessageFolder with what is known of the copy, nil
// for a token that reaches every mailbox.
func (h *Handler) mcpReachableCopy(ctx context.Context, userID string, id int64) (*storage.MessageMutationInfo, error) {
	p := mcpPolicy(ctx)
	if !p.Limited() {
		return nil, nil
	}
	var info *storage.MessageMutationInfo
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		// Every copy of a message is in the same account.
		found, err := db.GetMessageMutationInfoForUser(ctx, id, userID)
		if err != nil || found == nil {
			return err
		}
		info, err = db.GetMessageMutationInfoInMailboxesForUser(ctx, id, p.mailboxesOf(found.AccountID), userID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if info == nil {
		return nil, errMCPNotInMailboxes("message")
	}
	return info, nil
}

// mcpCheckEveryCopy refuses, for a limited token, a change that goes to every
// copy of a message when one is in a mailbox the token may not reach. applies
// says for which messages the change is such a one, and why is the reason the
// refusal gives.
func (h *Handler) mcpCheckEveryCopy(ctx context.Context, userID string, targets []messageBulkTarget, why string, applies func(storage.MessageMutationInfo) bool) error {
	p := mcpPolicy(ctx)
	if !p.Limited() {
		return nil
	}
	for _, target := range targets {
		id, err := strconv.ParseInt(target.ID, 10, 64)
		if err != nil {
			return fmt.Errorf("%q is not a message ID", target.ID)
		}
		info, err := h.mcpReachableCopy(ctx, userID, id)
		if err != nil {
			return err
		}
		if !applies(*info) {
			continue
		}
		var mailboxes []string
		err = h.withMCPStore(ctx, func(db *storage.DB) error {
			var err error
			mailboxes, err = db.MessageMailboxes(ctx, id)
			return err
		})
		if err != nil {
			return err
		}
		if slices.ContainsFunc(mailboxes, func(mailbox string) bool { return !p.AllowsFolder(info.AccountID, mailbox) }) {
			return fmt.Errorf("message %s is also in a mailbox this token may not reach, so this token can't do this: %s", target.ID, why)
		}
	}
	return nil
}

// mcpEmail loads a message as it is in folderID, which mcpMessageFolder gave,
// or for "" in any of its folders.
func mcpEmail(ctx context.Context, db *storage.DB, id int64, folderID, userID string) (*models.Email, error) {
	email, err := db.GetEmailByIDForFolderForUser(ctx, strconv.FormatInt(id, 10), folderID, userID)
	if err != nil || email == nil {
		return nil, err
	}
	// Moved since it was looked up, it would come from another folder.
	if folderID != "" && email.FolderID != folderID {
		return nil, errMCPNotInMailboxes("message")
	}
	return email, nil
}

// mcpLimitedConversation counts, for a limited token, the messages of an
// email's conversation in the mailboxes the token may reach, and says whether
// all of those are read. Storage counts the account's whole conversation,
// which can reach into other mailboxes.
func mcpLimitedConversation(ctx context.Context, db *storage.DB, email models.Email) (count int, read bool, err error) {
	return db.ConversationInMailboxes(ctx, email.AccountID, email.ThreadID, mcpPolicy(ctx).mailboxesOf(email.AccountID))
}

// mcpSenders tells which From addresses of an account a token may send as. An
// address belongs to the shared mailbox whose identity or address it is,
// turned off or no longer shared too, and else to the account's own mailbox:
// the account's address, its other identities and any address typed for one
// message.
func (h *Handler) mcpSenders(ctx context.Context, account *models.Account) (func(address string) bool, error) {
	p := mcpPolicy(ctx)
	if !p.Limited() {
		return func(string) bool { return true }, nil
	}
	var shared []string
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		shared, err = db.SharedMailboxAddresses(ctx, account.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return func(address string) bool {
		address = strings.TrimSpace(address)
		for _, identity := range account.Identities {
			if identity.SharedMailbox != "" && strings.EqualFold(strings.TrimSpace(identity.Email), address) {
				return p.Allows(mcpIdentityMailboxKey(account.ID, identity))
			}
		}
		for _, mailbox := range shared {
			if strings.EqualFold(mailbox, address) {
				return p.Allows(mcpSharedMailboxKey(account.ID, mailbox))
			}
		}
		return p.Allows(mcpOwnMailboxKey(account.ID))
	}, nil
}

// mcpUnknownSender is the refusal of a From address: one that no account or
// identity has and, for a limited token, one of a mailbox it may not reach.
// It is the same for both, so trying addresses doesn't tell which exist.
func mcpUnknownSender(in mcpComposeIn) error {
	switch {
	case strings.TrimSpace(in.From) == "":
		return errors.New("say which address to send from (from): this token may send only as its shared mailboxes")
	case in.AccountID == "":
		return fmt.Errorf("no account or identity has the address %s (see list_accounts): give account_id to send as it through that account", in.From)
	}
	return fmt.Errorf("this token may not send as %s through that account (see list_accounts)", in.From)
}

// mcpCheckDraft refuses, for a token limited to some mailboxes, a draft in
// a mailbox it may not reach, or one the account doesn't have. What counts is
// where the draft is now, not where it was written, and as saving over it or
// discarding it changes every copy, all of them must be within reach.
func (h *Handler) mcpCheckDraft(ctx context.Context, accountID, draftID string) error {
	p := mcpPolicy(ctx)
	if !p.Limited() {
		return nil
	}
	var info *storage.DraftProviderInfo
	var mailboxes []string
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		if info, err = db.GetDraftProviderInfoInternal(ctx, accountID, draftID); err != nil || info == nil {
			return err
		}
		mailboxes, err = db.DraftMailboxes(ctx, accountID, draftID)
		return err
	})
	if err != nil {
		return err
	}
	outside := func(mailbox string) bool { return !p.AllowsFolder(accountID, mailbox) }
	if len(mailboxes) == 0 || slices.ContainsFunc(mailboxes, outside) {
		return errMCPNotInMailboxes("draft")
	}
	return nil
}

// mcpMailboxChoices lists the user's mailboxes, for choosing what a token
// may reach.
func (h *Handler) mcpMailboxChoices(ctx context.Context, userID string) ([]views.MCPMailboxChoice, error) {
	accounts, err := h.mcpAccounts(ctx, userID, "")
	if err != nil {
		return nil, err
	}
	var out []views.MCPMailboxChoice
	for _, a := range accounts {
		label := a.Email
		if label == "" {
			label = a.Name
		}
		out = append(out, views.MCPMailboxChoice{Key: mcpOwnMailboxKey(a.ID), Label: label, Account: a.Name})
		seen := map[string]bool{}
		for _, f := range a.Folders {
			if f.SharedMailbox != "" && !seen[f.SharedMailbox] {
				seen[f.SharedMailbox] = true
				out = append(out, views.MCPMailboxChoice{Key: mcpSharedMailboxKey(a.ID, f.SharedMailbox), Label: f.SharedMailbox, Account: a.Name, Shared: true})
			}
		}
	}
	return out, nil
}

// mcpWithRemovedMailboxes adds to choices the mailboxes of keys that are no
// longer in Gofer, such as a shared mailbox turned off for now. Changing a
// token shows them, so that it doesn't lose one without the person noticing.
func mcpWithRemovedMailboxes(ctx context.Context, choices []views.MCPMailboxChoice, keys []string) []views.MCPMailboxChoice {
	out := slices.Clone(choices)
	for _, key := range keys {
		if !slices.ContainsFunc(choices, func(c views.MCPMailboxChoice) bool { return c.Key == key }) {
			out = append(out, views.MCPMailboxChoice{Key: key, Label: i18n.T(ctx, "settings.mcp.mailbox_removed"), Removed: true})
		}
	}
	return out
}

// mcpChosenMailboxes keeps the chosen keys that are the user's mailboxes;
// all means every mailbox, which is stored as none. current are the keys a
// token already has: one no longer in Gofer can still be chosen from them.
func (h *Handler) mcpChosenMailboxes(ctx context.Context, userID string, all bool, chosen, current []string) ([]string, error) {
	if all {
		return nil, nil
	}
	choices, err := h.mcpMailboxChoices(ctx, userID)
	if err != nil {
		return nil, err
	}
	choices = mcpWithRemovedMailboxes(ctx, choices, current)
	want := map[string]bool{}
	for _, key := range chosen {
		want[key] = true
	}
	var keys []string
	for _, c := range choices {
		if want[c.Key] {
			keys = append(keys, c.Key)
		}
	}
	if len(keys) == 0 {
		return nil, errors.New("choose at least one mailbox")
	}
	return keys, nil
}

// mcpMailboxLabels names the mailboxes of keys, for showing a token or an
// app. A mailbox no longer in Gofer, its account removed or its sharing
// turned off, is named as removed: its key means nothing to people.
func (h *Handler) mcpMailboxLabels(ctx context.Context, userID string, keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	choices, _ := h.mcpMailboxChoices(ctx, userID)
	names := map[string]string{}
	for _, c := range choices {
		names[c.Key] = c.Label
	}
	var out []string
	for _, key := range keys {
		if name := names[key]; name != "" {
			out = append(out, name)
		} else {
			out = append(out, i18n.T(ctx, "settings.mcp.mailbox_removed"))
		}
	}
	return out
}

// mcpFormAllMailboxes reports whether a token or consent form chose every
// mailbox. The chooser marks its forms with mailbox_choice, since an
// unticked box sends nothing; a form without it, as before the chooser,
// means every mailbox.
func mcpFormAllMailboxes(form url.Values) bool {
	if form.Get("mailbox_choice") == "" {
		return true
	}
	return form.Get("mailbox_all") == "1"
}
