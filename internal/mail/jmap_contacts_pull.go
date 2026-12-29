package mail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// ErrJMAPNoContacts means the login reaches the JMAP server but is not
// offered contacts, as with an API token made without the contacts
// permission or a server without JMAP for Contacts.
var ErrJMAPNoContacts = errors.New("the JMAP server doesn't offer contacts for this login; if you signed in with an API token, create one that also has the contacts permission")

const (
	// jmapContactPageSize is how many cards are fetched per request when the
	// server sets no lower limit.
	jmapContactPageSize = 500
	// jmapContactPhotoMaxBytes caps a downloaded contact photo; larger ones
	// are left out rather than stored.
	jmapContactPhotoMaxBytes = 1 << 20
	// jmapPullMaxPhotoBytes caps the photos downloaded in one pull; those of
	// the remaining contacts are left out.
	jmapPullMaxPhotoBytes = 128 << 20
	// jmapPullMaxBytes caps all that one pull of contacts or calendar events
	// reads from the server.
	jmapPullMaxBytes = 256 << 20
	// jmapPullMaxItems caps the contacts or calendar events of one pull. A
	// server can name new ones without end.
	jmapPullMaxItems = 100000
)

// errJMAPTooManyContacts is a pull past jmapPullMaxItems.
var errJMAPTooManyContacts = fmt.Errorf("the JMAP server lists more than %d contacts", jmapPullMaxItems)

// JMAPContact is one card from a JMAP address book Gofer syncs.
// AddressBookID is the JMAP id of the first synced book the card is in.
type JMAPContact struct {
	ID            string
	AddressBookID string
	Contact       models.Contact
}

// JMAPContactsPage is what changed in an account's synced address books.
// Contacts holds the new or changed cards; Removed the cards destroyed or no
// longer in a synced book. Full means the whole account was listed instead,
// and every card not in Seen is gone. State is where the next pull starts.
type JMAPContactsPage struct {
	Contacts []JMAPContact
	Removed  []string
	Seen     []string
	Full     bool
	State    string
	// Kept are the id prefixes ("a2:") of shared accounts that could not be
	// read this time: their cards stay as they are, listed whole or not, and
	// they are read again from where they were next time.
	Kept []string
}

// Keeps reports whether the card remoteID is in an account the pull could
// not read, which is kept as it is.
func (p *JMAPContactsPage) Keeps(remoteID string) bool {
	for _, prefix := range p.Kept {
		if strings.HasPrefix(remoteID, prefix) {
			return true
		}
	}
	return false
}

// JMAPAddressBooks lists the address books of a JMAP account: the login's
// own, then those of the mailboxes shared with it, whose ids carry their
// account. A shared account whose address books can't be read is logged and
// left out of the list, and unread gives the id prefix of each such account:
// the caller must keep the books it has chosen under those prefixes rather
// than take them as gone.
func JMAPAddressBooks(ctx context.Context, cfg *models.AccountConfig, password string) (list []jmap.AddressBook, unread []string, err error) {
	client, session, account, err := jmapContactsSession(ctx, cfg, password)
	if err != nil {
		return nil, nil, err
	}
	books, err := client.GetAddressBooks(ctx, session, account)
	if err != nil {
		return nil, nil, err
	}
	list = books.List
	for _, shared := range jmapSharedAccountsWith(session, jmap.CapabilityContacts) {
		theirs, err := client.GetAddressBooks(ctx, session, shared)
		if err != nil {
			log.Printf("jmap contacts %s: list the shared account %s: %v", cfg.AccountID, shared, err)
			unread = append(unread, shared+jmapSharedSeparator)
			continue
		}
		for _, book := range theirs.List {
			book.ID = jmapCapabilityRef(session, jmap.CapabilityContacts, shared, book.ID)
			list = append(list, book)
		}
	}
	return list, unread, nil
}

// CreateJMAPAddressBook makes an address book named name on the account's
// JMAP server and returns its id.
func CreateJMAPAddressBook(ctx context.Context, cfg *models.AccountConfig, password, name string) (string, error) {
	client, session, account, err := jmapContactsSession(ctx, cfg, password)
	if err != nil {
		return "", err
	}
	return client.CreateAddressBook(ctx, session, account, name)
}

// RenameJMAPAddressBook gives an address book on the account's JMAP server a
// new name, and DeleteJMAPAddressBook deletes it with its contacts.
func RenameJMAPAddressBook(ctx context.Context, cfg *models.AccountConfig, password, id, name string) error {
	client, session, _, err := jmapContactsSession(ctx, cfg, password)
	if err != nil {
		return err
	}
	account, id, err := jmapCapabilityAccountOf(session, jmap.CapabilityContacts, id)
	if err != nil {
		return err
	}
	return client.RenameAddressBook(ctx, session, account, id, name)
}

func DeleteJMAPAddressBook(ctx context.Context, cfg *models.AccountConfig, password, id string) error {
	client, session, _, err := jmapContactsSession(ctx, cfg, password)
	if err != nil {
		return err
	}
	account, id, err := jmapCapabilityAccountOf(session, jmap.CapabilityContacts, id)
	if err != nil {
		return err
	}
	return client.DestroyAddressBook(ctx, session, account, id)
}

// PullJMAPContacts fetches the cards in the given address books (JMAP ids)
// that changed since sinceState, or all of them when sinceState is empty or
// the server can no longer tell what changed since then.
func PullJMAPContacts(ctx context.Context, cfg *models.AccountConfig, password, sinceState string, books []string) (*JMAPContactsPage, error) {
	client, session, own, err := jmapContactsSession(ctx, cfg, password)
	if err != nil {
		return nil, err
	}
	client.MaxRead = jmapPullMaxBytes
	// Books of mailboxes shared with the login are in accounts of their own,
	// each with its own state.
	byAccount := map[string][]string{}
	var accounts []string
	for _, ref := range books {
		account, id, err := jmapCapabilityAccountOf(session, jmap.CapabilityContacts, ref)
		if err != nil {
			// A book of a mailbox no longer shared: its cards go.
			continue
		}
		if _, ok := byAccount[account]; !ok {
			accounts = append(accounts, account)
		}
		byAccount[account] = append(byAccount[account], id)
	}
	if len(accounts) == 0 {
		accounts = []string{own}
	}
	states := jmapContactStates(sinceState, own)
	// Changes come per account; when any account must be listed whole, all
	// are, since a whole listing removes every card it doesn't see.
	full := false
	for _, account := range accounts {
		if states[account] == "" {
			full = true
		}
	}
	// A shared account that fails is left out, its cards kept, and the
	// login's own and the other accounts still sync; only the login's own
	// failing fails the pull.
	pages := make([]*JMAPContactsPage, len(accounts))
	if !full {
		for i, account := range accounts {
			puller := jmapContactPuller{client: client, session: session, account: account, books: byAccount[account]}
			page, err := puller.changes(ctx, states[account])
			if jmap.IsCannotCalculateChanges(err) {
				full = true
				break
			}
			if err != nil && account == own {
				return nil, err
			}
			pages[i] = page
		}
	}
	if full {
		for i, account := range accounts {
			puller := jmapContactPuller{client: client, session: session, account: account, books: byAccount[account]}
			page, err := puller.full(ctx)
			if err != nil && account == own {
				return nil, err
			}
			pages[i] = page
		}
	}
	if len(accounts) == 1 && accounts[0] == own {
		return pages[0], nil
	}
	merged := &JMAPContactsPage{Full: full}
	newStates := map[string]string{}
	for i, account := range accounts {
		page := pages[i]
		if page == nil {
			merged.Kept = append(merged.Kept, account+jmapSharedSeparator)
			newStates[account] = states[account]
			continue
		}
		ref := func(id string) string { return jmapCapabilityRef(session, jmap.CapabilityContacts, account, id) }
		for _, contact := range page.Contacts {
			contact.ID, contact.AddressBookID = ref(contact.ID), ref(contact.AddressBookID)
			merged.Contacts = append(merged.Contacts, contact)
		}
		for _, id := range page.Removed {
			merged.Removed = append(merged.Removed, ref(id))
		}
		for _, id := range page.Seen {
			merged.Seen = append(merged.Seen, ref(id))
		}
		newStates[account] = page.State
	}
	merged.State = jmapContactStateString(newStates, own)
	return merged, nil
}

// jmapContactStates reads the state a pull saved: one account's state as the
// server gave it, or, for books in several accounts, each account's.
func jmapContactStates(saved, own string) map[string]string {
	states := map[string]string{}
	if strings.HasPrefix(saved, "{") {
		_ = json.Unmarshal([]byte(saved), &states)
		return states
	}
	if saved != "" {
		states[own] = saved
	}
	return states
}

// jmapContactStateString writes the states of several accounts as one.
func jmapContactStateString(states map[string]string, own string) string {
	if len(states) == 1 && states[own] != "" {
		return states[own]
	}
	data, _ := json.Marshal(states)
	return string(data)
}

func jmapContactsSession(ctx context.Context, cfg *models.AccountConfig, password string) (*jmap.Client, *jmap.Session, string, error) {
	client, err := newJMAPAccountClient(cfg, password)
	if err != nil {
		return nil, nil, "", err
	}
	session, err := client.Session(ctx, cfg.JMAPSessionURL)
	if err != nil {
		return nil, nil, "", fmt.Errorf("JMAP session: %w", jmapLoginError(err))
	}
	account := session.PrimaryAccount(jmap.CapabilityContacts)
	if _, ok := session.Capabilities[jmap.CapabilityContacts]; !ok || account == "" {
		return nil, nil, "", ErrJMAPNoContacts
	}
	return client, session, account, nil
}

type jmapContactPuller struct {
	client  *jmap.Client
	session *jmap.Session
	account string
	books   []string
	photos  int // The bytes of the photos downloaded so far.
}

// full lists every card. The state is read before the listing, so a card
// changed while it runs is fetched again by the next pull rather than missed.
func (p *jmapContactPuller) full(ctx context.Context) (*JMAPContactsPage, error) {
	current, err := p.client.GetContactCards(ctx, p.session, p.account, []string{})
	if err != nil {
		return nil, err
	}
	if current.State == "" {
		return nil, errors.New("ContactCard/get: the server sent no state")
	}
	page := &JMAPContactsPage{Full: true, State: current.State}
	limit := p.pageSize()
	for position := 0; ; {
		query, err := p.client.QueryContactCards(ctx, p.session, p.account, position, limit)
		if err != nil {
			return nil, err
		}
		if position+len(query.IDs) > jmapPullMaxItems {
			return nil, errJMAPTooManyContacts
		}
		if err := p.fetch(ctx, query.IDs, page); err != nil {
			return nil, err
		}
		position += len(query.IDs)
		// A server that leaves out the total is read until a page is empty.
		if len(query.IDs) == 0 || (query.Total > 0 && position >= query.Total) {
			return page, nil
		}
	}
}

func (p *jmapContactPuller) changes(ctx context.Context, sinceState string) (*JMAPContactsPage, error) {
	page := &JMAPContactsPage{State: sinceState}
	var changed, destroyed []string
	for rounds := 1; ; rounds++ {
		changes, err := p.client.GetContactCardChanges(ctx, p.session, p.account, page.State, 0)
		if err != nil {
			return nil, err
		}
		if changes.NewState == "" {
			return nil, errors.New("ContactCard/changes: the server sent no new state")
		}
		changed = append(changed, changes.Created...)
		changed = append(changed, changes.Updated...)
		destroyed = append(destroyed, changes.Destroyed...)
		// The rounds count too, as a server can send empty ones without end.
		if len(changed)+len(destroyed)+rounds > jmapPullMaxItems {
			return nil, errJMAPTooManyContacts
		}
		page.State = changes.NewState
		if !changes.HasMoreChanges || changes.NewState == changes.OldState {
			break
		}
	}
	gone := make(map[string]bool, len(destroyed))
	for _, id := range destroyed {
		gone[id] = true
	}
	changed = slices.DeleteFunc(dedupeStrings(changed), func(id string) bool { return gone[id] })
	page.Removed = dedupeStrings(destroyed)
	limit := p.pageSize()
	for start := 0; start < len(changed); start += limit {
		if err := p.fetch(ctx, changed[start:min(start+limit, len(changed))], page); err != nil {
			return nil, err
		}
	}
	return page, nil
}

// fetch reads cards into the page: those in a synced book as contacts (or
// as seen, when Gofer can't use them), the rest as removed, since a card
// moved out of every synced book is gone as far as Gofer is concerned.
func (p *jmapContactPuller) fetch(ctx context.Context, ids []string, page *JMAPContactsPage) error {
	if len(ids) == 0 {
		return nil
	}
	cards, err := p.client.GetContactCards(ctx, p.session, p.account, ids)
	if err != nil {
		return err
	}
	page.Removed = append(page.Removed, cards.NotFound...)
	for _, card := range cards.List {
		book := p.bookOf(card)
		if book == "" {
			page.Removed = append(page.Removed, card.ID)
			continue
		}
		page.Seen = append(page.Seen, card.ID)
		contact, photo, ok := JMAPContactFromCard(card)
		if !ok {
			continue
		}
		if contact.AvatarURL == "" && photo.BlobID != "" {
			contact.AvatarURL = p.photoDataURL(ctx, photo)
		}
		page.Contacts = append(page.Contacts, JMAPContact{ID: card.ID, AddressBookID: book, Contact: contact})
	}
	return nil
}

func (p *jmapContactPuller) bookOf(card jmap.ContactCard) string {
	for _, book := range p.books {
		if card.AddressBookIDs[book] {
			return book
		}
	}
	return ""
}

func (p *jmapContactPuller) pageSize() int {
	if limit := p.session.Core.MaxObjectsInGet; limit > 0 && limit < jmapContactPageSize {
		return limit
	}
	return jmapContactPageSize
}

// photoDataURL downloads a photo blob as a data URL. A photo that fails to
// download, isn't an image or is too large is left out; the rest of the
// contact still syncs.
func (p *jmapContactPuller) photoDataURL(ctx context.Context, photo jmap.ContactMedia) string {
	mediaType := strings.ToLower(strings.TrimSpace(photo.MediaType))
	if !strings.HasPrefix(mediaType, "image/") || p.photos >= jmapPullMaxPhotoBytes {
		return ""
	}
	body, err := p.client.DownloadBlob(ctx, p.session, p.account, photo.BlobID, "photo", mediaType)
	if err != nil {
		return ""
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, jmapContactPhotoMaxBytes+1))
	p.photos += len(data)
	if err != nil || len(data) == 0 || len(data) > jmapContactPhotoMaxBytes {
		return ""
	}
	return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func dedupeStrings(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}
