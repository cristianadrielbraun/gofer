package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

var errComposeSenderIncomplete = errors.New("incomplete sender choice")

var errComposeIdentityNotFound = errors.New("identity not found")

// composeSender is who a message is sent as: an account's own address or one
// of its identities.
type composeSender struct {
	Name       string
	Email      string
	ReplyTo    []*mail.Address
	IdentityID string
	// GraphMailbox is empty for personal senders, including aliases.
	GraphMailbox string
	// OwnSMTP is set for an identity that sends through its own server.
	OwnSMTP bool
}

func accountComposeSender(account *models.Account) composeSender {
	return composeSender{Name: account.FromName(), Email: account.Email}
}

func identityComposeSender(identity models.Identity) composeSender {
	sender := composeSender{Name: identity.Name, Email: identity.Email, IdentityID: identity.ID, OwnSMTP: identity.HasOwnSMTP()}
	if identity.ReplyTo != "" {
		// Stored lists were checked when saved; a bad one sends without Reply-To.
		sender.ReplyTo, _ = message.ParseAddressList(identity.ReplyTo)
	}
	return sender
}

func (s composeSender) apply(msg *message.OutgoingMessage) {
	msg.FromName, msg.FromEmail, msg.ReplyTo = s.Name, s.Email, s.ReplyTo
	msg.IdentityID, msg.IdentitySMTP = s.IdentityID, s.OwnSMTP
}

// errComposeFromNotAllowed is a one-time From the chosen way of sending is
// known to refuse or rewrite.
var errComposeFromNotAllowed = errors.New("This account can't send from that address. Choose another way to send it, or another address.")

// errComposeSendViaUnavailable is a one-time From sent through an identity's
// server when that identity is gone or no longer has its own server.
var errComposeSendViaUnavailable = errors.New("That identity no longer sends through its own server. Choose another way to send it.")

// errComposeSharedMailboxOff is a From of a shared mailbox the user turned
// off, or that is no longer shared with the account, as in a draft written
// before.
var errComposeSharedMailboxOff = errors.New("That shared mailbox is turned off, so mail can't be sent from it. Turn it on, or choose another address.")

// composeSenderError is the status and message a compose request refused for
// err, an error of composeSenderFor, gets.
func composeSenderError(ctx context.Context, err error) (int, string) {
	var invalid composeFromAddressError
	switch {
	case errors.Is(err, errComposeSenderIncomplete):
		return http.StatusBadRequest, i18n.T(ctx, "js.compose.from.need_address")
	case errors.Is(err, errComposeIdentityNotFound):
		return http.StatusNotFound, i18n.T(ctx, "compose.outlook.identity")
	case errors.Is(err, storage.ErrOutlookConsent):
		return 409, i18n.T(ctx, "compose.outlook.consent")
	case errors.Is(err, storage.ErrOutlookUnavailable):
		return 409, i18n.T(ctx, "compose.outlook.off")
	case errors.As(err, &invalid), errors.Is(err, errComposeFromNotAllowed), errors.Is(err, errComposeSendViaUnavailable), errors.Is(err, errComposeSharedMailboxOff):
		return http.StatusBadRequest, err.Error()
	}
	return http.StatusInternalServerError, i18n.T(ctx, "compose.outlook.lookup")
}

// composeFromAddressError is a one-time From that is not an email address.
type composeFromAddressError struct{ email string }

func (e composeFromAddressError) Error() string {
	return fmt.Sprintf("%q is not an email address.", e.email)
}

func composeFromChanged(r *http.Request) bool {
	changed := r.FormValue("from_changed")
	return changed == "true" || changed == "account"
}

// composeSenderFor returns who a compose form sends as: a one-time From
// typed into it (from_name, from_email), the identity named by identity_id,
// which must be one of the account's, or else the account. Only a message
// being sent has its one-time From checked against the way it is sent: a
// draft may keep an address that can't be sent yet. Nothing is sent from a
// shared mailbox that is turned off.
func (h *Handler) composeSenderFor(ctx context.Context, account *models.Account, r *http.Request, sending bool) (composeSender, error) {
	// Older editors dropped the empty custom fields on autosave but
	// still posted from_changed=true. Only an explicit account choice
	// may switch a shared draft back to its personal sender.
	changed := r.FormValue("from_changed")
	custom := strings.TrimSpace(r.FormValue("from_email")) != ""
	identity := strings.TrimSpace(r.FormValue("identity_id")) != ""
	if (!custom && (r.FormValue("one_time_from") != "" || r.FormValue("send_via") != "" || r.FormValue("from_name") != "")) ||
		(changed == "true" && !identity && !custom) ||
		(changed == "account" && (identity || custom)) ||
		(changed != "" && r.FormValue("account_id") == "") {
		return composeSender{}, errComposeSenderIncomplete
	}
	sender, err := h.chosenComposeSender(ctx, account, r, sending)
	if err != nil {
		return sender, err
	}
	// A reply or reopened draft can outlive the From menu that opened it.
	// Only an explicit change of sender clears its expected mailbox.
	expected := strings.TrimSpace(r.FormValue("shared_from"))
	if expected != "" && (account.Provider != providers.ProviderOutlook || sender.IdentityID == "" || !strings.EqualFold(expected, sender.Email)) {
		return composeSender{}, errComposeIdentityNotFound
	}
	if account.Provider == providers.ProviderOutlook {
		box, err := h.db.OutlookSenderMailbox(ctx, account.ID, sender.Email)
		if err != nil {
			return composeSender{}, err
		}
		if expected != "" && !strings.EqualFold(box, expected) {
			return composeSender{}, errComposeSharedMailboxOff
		}
		if box != "" {
			sender.GraphMailbox = box
			sender.OwnSMTP = false
		}
	}
	if !sending {
		return sender, nil
	}
	off, err := h.db.SharedMailboxOff(ctx, account.ID, sender.Email)
	if err != nil {
		return composeSender{}, err
	}
	if off {
		return composeSender{}, errComposeSharedMailboxOff
	}
	return sender, nil
}

func (h *Handler) chosenComposeSender(ctx context.Context, account *models.Account, r *http.Request, sending bool) (composeSender, error) {
	if strings.TrimSpace(r.FormValue("from_email")) != "" {
		return h.oneTimeComposeSender(ctx, account, r.FormValue("from_name"), r.FormValue("from_email"), r.FormValue("send_via"), sending)
	}
	identityID := strings.TrimSpace(r.FormValue("identity_id"))
	if identityID == "" {
		return accountComposeSender(account), nil
	}
	identity, err := h.db.GetAccountIdentity(ctx, h.userID(ctx), account.ID, identityID)
	if errors.Is(err, sql.ErrNoRows) {
		return composeSender{}, errComposeIdentityNotFound
	}
	if err != nil {
		return composeSender{}, err
	}
	if account.Provider == providers.ProviderOutlook && identity.SharedMailbox != "" {
		if !strings.EqualFold(identity.SharedMailbox, identity.Email) {
			return composeSender{}, errComposeIdentityNotFound
		}
		if !identity.Usable() {
			if _, err := h.db.OutlookSenderMailbox(ctx, account.ID, identity.Email); err != nil {
				return composeSender{}, err
			}
			return composeSender{}, errComposeIdentityNotFound
		}
	}
	return identityComposeSender(identity), nil
}

// oneTimeComposeSender is a From typed for one message, sent the account's
// way, or through the own server of the identity named by sendVia. It has no
// Reply-To and takes nothing else from that identity. When sending, the way
// of sending must not be one known to refuse the address.
func (h *Handler) oneTimeComposeSender(ctx context.Context, account *models.Account, name, typed, sendVia string, sending bool) (composeSender, error) {
	email, _, err := storage.NormalizeIdentityAddresses(typed, "")
	if err != nil {
		return composeSender{}, composeFromAddressError{email: strings.TrimSpace(typed)}
	}
	sender := composeSender{Name: strings.TrimSpace(name), Email: email}
	if sendVia = strings.TrimSpace(sendVia); sendVia != "" {
		identity, err := h.db.GetAccountIdentity(ctx, h.userID(ctx), account.ID, sendVia)
		if errors.Is(err, sql.ErrNoRows) {
			return composeSender{}, errComposeSendViaUnavailable
		}
		if err != nil {
			return composeSender{}, err
		}
		if !identity.HasOwnSMTP() {
			return composeSender{}, errComposeSendViaUnavailable
		}
		sender.IdentityID, sender.OwnSMTP = identity.ID, true
		return sender, nil
	}
	if !sending {
		return sender, nil
	}
	rule, err := h.accountFromRule(ctx, account)
	if err != nil {
		return composeSender{}, err
	}
	if !rule.Accepts(email) {
		listed, err := h.providerListsAddress(ctx, account, email)
		if err != nil {
			return composeSender{}, err
		}
		if !listed {
			return composeSender{}, errComposeFromNotAllowed
		}
	}
	return sender, nil
}

// providerListsAddress reports whether email is the account's own address or
// one of the identities its provider reported, which the account's way of
// sending takes under any name.
func (h *Handler) providerListsAddress(ctx context.Context, account *models.Account, email string) (bool, error) {
	if strings.EqualFold(account.Email, email) {
		return true, nil
	}
	identities, err := h.db.ListAccountIdentities(ctx, h.userID(ctx), account.ID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(identities, func(identity models.Identity) bool {
		if !strings.EqualFold(identity.Email, email) {
			return false
		}
		return identity.Source == models.IdentitySourceProvider || sharedMailboxSendsAs(identity)
	}), nil
}

// sharedMailboxSendsAs reports whether an identity is a shared mailbox's own
// address, in use, which that mailbox sends from: over JMAP from its own
// account, over SMTP as the server allows (its sender check says).
func sharedMailboxSendsAs(identity models.Identity) bool {
	return identity.SharedMailbox != "" && identity.Usable() && strings.EqualFold(identity.Email, identity.SharedMailbox)
}

// accountFromRule is the rule for the From addresses the account's own way of
// sending takes.
func (h *Handler) accountFromRule(ctx context.Context, account *models.Account) (models.FromRule, error) {
	cfg, err := h.accountStore.GetConfig(ctx, account.ID)
	if err != nil {
		return models.FromRule{}, err
	}
	domains, err := h.db.CatchAllIdentityDomains(ctx, h.userID(ctx), account.ID)
	if err != nil {
		return models.FromRule{}, err
	}
	return providers.AccountFromRule(account.Provider, cfg.SMTPHost, domains), nil
}

// matchSenderIdentity finds the identity a saved From address stands for,
// preferring one with the same name too. An address that is the account's
// own matches no identity unless an identity has the same name as well.
func matchSenderIdentity(account *models.Account, identities []models.Identity, name, email string) (models.Identity, bool) {
	email, name = strings.TrimSpace(email), strings.TrimSpace(name)
	if email == "" {
		return models.Identity{}, false
	}
	for _, identity := range identities {
		if strings.EqualFold(identity.Email, email) && identity.Name == name {
			return identity, true
		}
	}
	if account != nil && strings.EqualFold(account.Email, email) {
		return models.Identity{}, false
	}
	for _, identity := range identities {
		if strings.EqualFold(identity.Email, email) {
			return identity, true
		}
	}
	return models.Identity{}, false
}

// draftSender is who a saved draft whose From is name and email goes out as:
// the identity it names, the account for its own address, or else a one-time
// From, reported by oneTime. A draft keeps no way of sending, so a one-time
// From goes through the own server of the first identity at the same domain
// that has one, or else the account's way.
func draftSender(account *models.Account, identities []models.Identity, name, email string) (sender composeSender, oneTime bool) {
	if identity, ok := matchSenderIdentity(account, identities, name, email); ok {
		return identityComposeSender(identity), false
	}
	email = strings.TrimSpace(email)
	if email == "" || strings.EqualFold(email, account.Email) {
		return accountComposeSender(account), false
	}
	sender = composeSender{Name: strings.TrimSpace(name), Email: email}
	domain := email[strings.LastIndex(email, "@")+1:]
	for _, identity := range identities {
		if identity.HasOwnSMTP() && strings.EqualFold(identity.Email[strings.LastIndex(identity.Email, "@")+1:], domain) {
			sender.IdentityID, sender.OwnSMTP = identity.ID, true
			break
		}
	}
	return sender, true
}

// replySender is who a reply goes out as by default: one of the account's
// identities, or an address at one of its catch-all domains, sent as a
// one-time From. Neither means the account's own address. CatchAll lists
// the message's recipients at those domains, which are the account's own
// as much as its identities are.
type replySender struct {
	Identity models.Identity
	Address  string
	CatchAll []string
}

// replyFrom finds who a reply to email goes out as. A message in a shared
// mailbox's folder (folderMailbox) is answered as that mailbox, by the
// identity made for it or one with its address. Otherwise a message sent
// from one of the account's identities is answered as that identity, or the
// first of the account's addresses in To, then Cc, decides: the account's
// own address there means replying as the account, and an address at one
// of catchAllDomains, which no identity has, replying from that address.
// Identities put aside are never chosen.
func replyFrom(account *models.Account, identities []models.Identity, email *models.Email, folderMailbox string, catchAllDomains []string) replySender {
	if account == nil || email == nil {
		return replySender{}
	}
	from := replySender{CatchAll: catchAllRecipients(email, catchAllDomains)}
	identities = slices.DeleteFunc(slices.Clone(identities), func(identity models.Identity) bool { return !identity.Usable() })
	folderMailbox = strings.TrimSpace(folderMailbox)
	// An Outlook shared folder must never fall back to a recipient's
	// identity or a catch-all address, even when its sender is unavailable.
	if account.Provider == providers.ProviderOutlook && folderMailbox != "" {
		var match models.Identity
		for _, identity := range identities {
			if strings.EqualFold(identity.Email, folderMailbox) && (identity.SharedMailbox == "" || strings.EqualFold(identity.SharedMailbox, folderMailbox)) {
				if match.ID != "" {
					return from
				}
				match = identity
			}
		}
		from.Identity = match
		return from
	}
	if folderMailbox != "" {
		for _, identity := range identities {
			if strings.EqualFold(identity.SharedMailbox, folderMailbox) {
				from.Identity = identity
				return from
			}
		}
		for _, identity := range identities {
			if strings.EqualFold(identity.Email, folderMailbox) {
				from.Identity = identity
				return from
			}
		}
	}
	if identity, ok := matchSenderIdentity(account, identities, email.From.Name, email.From.Email); ok {
		from.Identity = identity
		return from
	}
	if strings.EqualFold(strings.TrimSpace(email.From.Email), account.Email) {
		return from
	}
	for _, recipients := range [][]models.Contact{email.To, email.CC} {
		for _, recipient := range recipients {
			address := strings.TrimSpace(recipient.Email)
			if address == "" {
				continue
			}
			if strings.EqualFold(address, account.Email) {
				return from
			}
			for _, identity := range identities {
				if strings.EqualFold(identity.Email, address) {
					from.Identity = identity
					return from
				}
			}
			if atCatchAllDomain(address, catchAllDomains) {
				from.Address = address
				return from
			}
		}
	}
	return from
}

// accountForReply finds which of the user's accounts a reply to email goes
// out from: the one the mail is in, or nil when it isn't in accounts. Mail in
// Local folders, which send nothing, is answered from the first account that
// has its sender's address, or else one in To, then Cc, or that has a
// catch-all domain (catchAllDomains) it was sent to. Without any, the first
// account that can send is used, as for a new message.
func accountForReply(accounts []models.Account, email *models.Email, catchAllDomains func(accountID string) []string) *models.Account {
	i := slices.IndexFunc(accounts, func(account models.Account) bool { return account.ID == email.AccountID })
	if i < 0 {
		return nil
	}
	sending := views.SendingAccounts(accounts)
	if accounts[i].Provider != providers.ProviderLocal || len(sending) == 0 {
		return &accounts[i]
	}
	for _, contact := range slices.Concat([]models.Contact{email.From}, email.To, email.CC) {
		address := strings.TrimSpace(contact.Email)
		if address == "" {
			continue
		}
		for j := range sending {
			if strings.EqualFold(sending[j].Email, address) || slices.ContainsFunc(sending[j].Identities, func(identity models.Identity) bool {
				return identity.Usable() && strings.EqualFold(identity.Email, address)
			}) {
				return &sending[j]
			}
		}
	}
	for j := range sending {
		if len(catchAllRecipients(email, catchAllDomains(sending[j].ID))) > 0 {
			return &sending[j]
		}
	}
	return &sending[0]
}

// atCatchAllDomain reports whether address is at one of domains.
func atCatchAllDomain(address string, domains []string) bool {
	at := strings.LastIndex(address, "@")
	return at > 0 && slices.ContainsFunc(domains, func(domain string) bool { return strings.EqualFold(domain, address[at+1:]) })
}

// catchAllRecipients lists the addresses in email's To and Cc at one of
// domains, lowercased, once each.
func catchAllRecipients(email *models.Email, domains []string) []string {
	addresses := []string{}
	if len(domains) == 0 {
		return addresses
	}
	for _, recipients := range [][]models.Contact{email.To, email.CC} {
		for _, recipient := range recipients {
			address := strings.ToLower(strings.TrimSpace(recipient.Email))
			if atCatchAllDomain(address, domains) && !slices.Contains(addresses, address) {
				addresses = append(addresses, address)
			}
		}
	}
	return addresses
}

// ownAddresses lists the account's address and its identities' addresses,
// lowercased, for leaving them out of a reply-all.
func ownAddresses(account *models.Account, identities []models.Identity) []string {
	seen := map[string]bool{}
	addresses := []string{}
	add := func(address string) {
		address = strings.ToLower(strings.TrimSpace(address))
		if address != "" && !seen[address] {
			seen[address] = true
			addresses = append(addresses, address)
		}
	}
	if account != nil {
		add(account.Email)
	}
	for _, identity := range identities {
		add(identity.Email)
	}
	return addresses
}

// errIdentitySMTPUnavailable is a message queued to go through an identity's
// own server when that server can't be used: it is never sent the account's
// way instead, where the From would likely be refused or rewritten.
var errIdentitySMTPUnavailable = errors.New("This identity's SMTP server is no longer set up, so the message wasn't sent.")

var errIdentitySMTPNoPassword = errors.New("This identity's SMTP server has no password stored, so the message wasn't sent. Enter it in the account's Identities and send again.")

// identitySMTPRoute is the server and password a message sent as identityID
// goes out through.
func identitySMTPRoute(ctx context.Context, accounts *config.AccountStore, identities []models.Identity, identityID string) (*models.AccountConfig, string, error) {
	index := slices.IndexFunc(identities, func(identity models.Identity) bool { return identity.ID == identityID })
	if index < 0 || !identities[index].HasOwnSMTP() {
		return nil, "", errIdentitySMTPUnavailable
	}
	identity := identities[index]
	password, err := accounts.DecryptIdentitySMTPPassword(ctx, identity.AccountID, identity.ID)
	if err != nil {
		return nil, "", err
	}
	if password == "" {
		return nil, "", errIdentitySMTPNoPassword
	}
	cfg, err := accounts.IdentitySMTPConfig(ctx, identity)
	if err != nil {
		return nil, "", err
	}
	return cfg, password, nil
}
