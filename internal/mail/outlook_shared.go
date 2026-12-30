package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func sharedGraphEnabled(ctx context.Context, tokens TokenProvider, account string) bool {
	grant, ok := tokens.(interface {
		MicrosoftSharedEnabled(context.Context, string) bool
	})
	return ok && grant.MicrosoftSharedEnabled(ctx, account)
}

var errSharedGraphAccess = errors.New("shared Microsoft mail access is unavailable")

// Check the grant after obtaining or refreshing a Graph token. Microsoft can
// issue a personal token even when delegated access has been withdrawn.
func (s *userIMAPScope) checkGraphAccess(ctx context.Context, id string) error {
	if box, _ := providers.GraphObject(id); box != "" && !sharedGraphEnabled(ctx, s.tokens, s.id) {
		return errSharedGraphAccess
	}
	return nil
}

// A probe made after discovery failed must still belong to the same
// account, even if a reconnect happened during the Graph request.
type outlookSharedAccount struct {
	id, owner, subject, email string
}

func (o *SyncOrchestrator) outlookSharedMailboxes(ctx context.Context, accountID string) (outlookSharedAccount, []storage.SharedMailbox, error) {
	account := outlookSharedAccount{id: accountID}
	var boxes []storage.SharedMailbox
	err := o.withSyncStore(ctx, func(db *storage.DB) error {
		var err error
		boxes, err = db.ListSharedMailboxes(ctx, accountID)
		if err != nil || len(boxes) == 0 {
			return err
		}
		return db.Read().QueryRowContext(ctx, `SELECT user_id, provider_account_id, email_address FROM accounts
			WHERE id=? AND provider='outlook' AND email_sync_enabled=1 AND is_deleting=0`, accountID).
			Scan(&account.owner, &account.subject, &account.email)
	})
	return account, boxes, err
}

func outlookMailboxVerified(box storage.SharedMailbox) bool {
	return box.Enabled && box.State == storage.SharedMailboxActive && box.LastSeenAt.After(time.Unix(0, 0))
}

// outlookInboxShare gives one of the left Inboxes still to check its even
// share of the time ctx has left. Without a deadline there is nothing to
// share.
func outlookInboxShare(ctx context.Context, left int) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok || left <= 1 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, time.Until(deadline)/time.Duration(left))
}

func outlookMailboxReady(box storage.SharedMailbox) bool {
	return outlookMailboxVerified(box) && !box.RetryAt.After(time.Now())
}

// A personal push can wake the account many times a minute. Persist each
// delegated deadline because managed workers are short lived.
const outlookSharedInterval = 5 * time.Minute

func (o *SyncOrchestrator) syncOutlookShared(ctx context.Context, accountID, token string) {
	o.readOutlookShared(ctx, accountID, token, false)
}

// The active poll can overlap a scheduled receive in single-store mode. Serialize just the delegated work, before reading any
// cursors. Managed receives already hold the owner's account gate.
// It reports whether at least one active Inbox check succeeded.
func (o *SyncOrchestrator) readOutlookShared(ctx context.Context, accountID, token string, inboxOnly bool) bool {
	if o.imapScope == nil {
		done := make(chan struct{})
		for {
			current, busy := o.outlookSharedRuns.LoadOrStore(accountID, done)
			if !busy {
				break
			}
			select {
			case <-ctx.Done():
				return false
			case <-current.(chan struct{}):
			}
		}
		defer func() {
			o.outlookSharedRuns.Delete(accountID)
			close(done)
		}()
	}
	account, boxes, err := o.outlookSharedMailboxes(ctx, accountID)
	if err != nil {
		log.Printf("outlook %s: list shared mailboxes: %v", accountID, err)
		return false
	}
	if len(boxes) == 0 {
		return false
	}
	markMissingConsent := func() {
		var changed bool
		err := o.withSyncStore(ctx, func(db *storage.DB) error {
			var saveErr error
			changed, saveErr = db.MarkOutlookConsentMissing(ctx, accountID)
			return saveErr
		})
		if err != nil {
			log.Printf("outlook %s: save shared consent status: %v", accountID, err)
		} else if changed {
			o.publishOutlookMailboxStatus(accountID)
		}
	}
	if !sharedGraphEnabled(ctx, o.tokenProvider, accountID) {
		markMissingConsent()
		return false
	}
	var inboxes map[string]storage.FolderSyncInfo
	if inboxOnly {
		folders, err := o.outlookRepository().GetFoldersForAccount(ctx, accountID)
		if err != nil {
			log.Printf("outlook %s: list shared Inboxes: %v", accountID, err)
			return false
		}
		inboxes = sharedOutlookInboxes(folders)
	}
	due := func(box storage.SharedMailbox) (string, bool) {
		if !box.Enabled || box.RetryAt.After(time.Now()) || (!inboxOnly && box.NextPoll.After(time.Now())) {
			return "", false
		}
		address, err := providers.OutlookSharedAddress(box.Email, account.email)
		if err != nil || address != box.Email {
			log.Printf("outlook %s: invalid shared address", accountID)
			return "", false
		}
		if inboxOnly {
			if _, ok := inboxes[address]; !ok || !outlookMailboxReady(box) {
				return "", false
			}
		}
		return address, true
	}
	// The active check has a short deadline for all of the account's
	// Inboxes. Each one gets its share of the time left, so a backlog in one
	// mailbox is left to its full poll instead of keeping the others from
	// being checked at all.
	left := 0
	if inboxOnly {
		for _, box := range boxes {
			if _, ok := due(box); ok {
				left++
			}
		}
	}
	checked := false
	for _, box := range boxes {
		// A managed cooldown replays an earlier request's error without
		// contacting Graph. It says nothing about another mailbox.
		if ctx.Err() != nil || o.userGraphRetryErr != nil {
			return false
		}
		address, ok := due(box)
		if !ok {
			continue
		}
		var err error
		if inboxOnly {
			boxCtx, cancel := outlookInboxShare(ctx, left)
			left--
			err = o.pollOutlookSharedInbox(boxCtx, account, token, inboxes[address])
			outOfTime := boxCtx.Err() != nil && ctx.Err() == nil
			cancel()
			if outOfTime {
				log.Printf("outlook %s: shared Inbox check ran out of time; the mailbox's full poll reads the rest", accountID)
				continue
			}
			if err == nil {
				checked = true
			}
			if err == nil || errors.Is(err, storage.ErrSharedMailboxNotFound) {
				// A successful Inbox delta says nothing about a partial
				// hierarchy or another folder's error.
				continue
			}
		} else {
			if err := o.withSyncStore(ctx, func(db *storage.DB) error {
				return db.SaveLabelSyncCursor(ctx, accountID, "outlook-poll", address, time.Now().Add(outlookSharedInterval).UTC().Format(time.RFC3339Nano))
			}); err != nil {
				log.Printf("outlook %s: save shared poll time: %v", accountID, err)
				continue
			}
			err = o.pollOutlookMailbox(ctx, account, token, address, !outlookMailboxReady(box))
		}
		if ctx.Err() == nil && !sharedGraphEnabled(ctx, o.tokenProvider, accountID) {
			markMissingConsent()
			return false
		}
		if ctx.Err() != nil || errors.Is(err, errSharedGraphAccess) {
			return false
		}
		revoked := errors.Is(err, errOutlookMailboxRevoked)
		stale := err != nil
		retryAt := OutlookMailboxRetryAt(err)
		if !revoked && stale == box.SyncStale && retryAt.IsZero() {
			continue
		}
		if saveErr := o.withSyncStore(ctx, func(db *storage.DB) error {
			if revoked {
				return db.SuspendOutlookMailbox(ctx, accountID, address)
			}
			return db.SetOutlookMailboxStale(ctx, accountID, address, stale, retryAt)
		}); saveErr != nil {
			log.Printf("outlook %s: save shared mailbox status: %v", accountID, saveErr)
			continue
		}
		o.publishOutlookMailboxStatus(accountID)
	}
	if inboxOnly {
		return checked
	}
	// The owner may have opted in since discovery. No new Graph check
	// is needed to fill missing senders for already verified mailboxes.
	var created bool
	if err := o.withSyncStore(ctx, func(db *storage.DB) error {
		var err error
		created, err = db.BackfillOutlookSenders(ctx, accountID, account.subject)
		return err
	}); err != nil {
		log.Printf("outlook %s: add missing shared senders: %v", accountID, err)
	} else if created {
		o.publishOutlookMailboxStatus(accountID)
	}
	return false
}

// A display name, an ambiguous role or an unfinished baseline cannot
// identify a mailbox for an incremental read.
func sharedOutlookInboxes(folders []storage.FolderSyncInfo) map[string]storage.FolderSyncInfo {
	inboxes := make(map[string]storage.FolderSyncInfo)
	seen := make(map[string]bool)
	for _, f := range folders {
		if !f.GraphInbox || f.GraphMailbox == "" {
			continue
		}
		box := f.GraphMailbox
		if seen[box] {
			delete(inboxes, box)
			continue
		}
		seen[box] = true
		address, raw := providers.GraphObject(f.ProviderRemoteID)
		if address == box && raw != "" && f.ID == storage.FolderIDForIdentity(f.AccountID, providers.ProviderOutlook, f.ProviderRemoteID) &&
			!outlookGraphFolderNeedsFullReconcile(f) {
			inboxes[box] = f
		}
	}
	return inboxes
}

// A quiet Inbox costs one delta request and no writes. On a change, verify
// the Inbox and its counts, then feed the page to the normal delta importer.
// Never replay a page from another mailbox or promote a failed delta to a
// full discovery. Only a separate denial at the Inbox can suspend access.
func (o *SyncOrchestrator) pollOutlookSharedInbox(ctx context.Context, account outlookSharedAccount, token string, f storage.FolderSyncInfo) error {
	box := f.GraphMailbox
	if err := o.checkOutlookInboxScope(ctx, account, box); err != nil {
		return err
	}
	cursor := strings.TrimSpace(f.SyncCursor)
	collection := outlookGraphMessagesDeltaEndpoint(f.ProviderRemoteID, false)
	if err := validateSharedDeltaLink(cursor, collection, "deltatoken"); err != nil {
		return err
	}
	var page outlookGraphMessagesDeltaResponse
	err := o.outlookJSON(ctx, http.MethodGet, cursor, token, outlookGraphHeaders(outlookGraphMessagePageSize), nil, &page)
	if err == nil {
		if err := validateSharedDeltaPage(page, collection, map[string]bool{cursor: true}); err != nil {
			return err
		}
		if len(page.Value) == 0 && page.NextLink == "" {
			return nil
		}
	} else if !outlookAccessDenied(err) {
		return err
	}
	if guard := o.checkOutlookInboxScope(ctx, account, box); guard != nil {
		return guard
	}
	inbox := outlookGraphFolder{Role: "inbox", TotalItemCount: -1, UnreadItemCount: -1}
	endpoint := outlookGraphWellKnownFolderEndpoint(providers.GraphID(box, "inbox"))
	check := o.outlookJSON(ctx, http.MethodGet, endpoint, token, outlookGraphHeaders(0), nil, &inbox)
	if guard := o.checkOutlookInboxScope(ctx, account, box); guard != nil {
		return guard
	}
	if check != nil {
		if outlookAccessDenied(check) {
			return errOutlookMailboxRevoked
		}
		return check
	}
	if err != nil {
		return err
	}
	inbox.ID = providers.GraphID(box, inbox.ID)
	if inbox.ID != f.ProviderRemoteID || inbox.IsHidden {
		return errOutlookMailboxIncomplete
	}
	target := outlookGraphFolderSyncTarget{
		Folder: f, Graph: inbox, firstPage: &page,
		checkInbox: func(ctx context.Context) error { return o.checkOutlookInboxScope(ctx, account, box) },
	}
	return o.syncOutlookGraphFolder(ctx, account.id, token, target, nil, 1, 1)
}

func (o *SyncOrchestrator) publishOutlookMailboxStatus(accountID string) {
	o.publishEvent(Event{Type: EventAccountSyncStatus, AccountID: accountID, Payload: map[string]any{"status": "folders_changed", "folders_changed": true}})
}

// Only a denial at the mailbox root or the well-known Inbox establishes
// loss of access. A status on a page, message or child folder cannot do so.
var errOutlookMailboxRevoked = errors.New("shared Outlook mailbox access lost")
var errOutlookMailboxIncomplete = errors.New("shared Outlook sync incomplete")

func outlookAccessDenied(err error) bool {
	api, ok := err.(*providerAPIError)
	return ok && (api.StatusCode == http.StatusForbidden || api.StatusCode == http.StatusNotFound)
}

// A service response for a delegated mailbox can request a pause just
// for that resource. Do not feed this delay into the account retry gate.
type outlookMailboxRetry struct{ at time.Time }

func (e *outlookMailboxRetry) Error() string { return "shared Outlook mailbox temporarily unavailable" }

// OutlookMailboxRetryAt returns a delegated request's retry deadline.
// An unrelated error has no mailbox deadline.
func OutlookMailboxRetryAt(err error) time.Time {
	var retry *outlookMailboxRetry
	if errors.As(err, &retry) {
		return retry.at
	}
	return time.Time{}
}

// Convert before the managed account gate sees the provider response.
// A token refresh and personal requests retain the account-wide policy.
func outlookDelegatedError(err error) error {
	var api *providerAPIError
	if errors.As(err, &api) && (api.StatusCode == http.StatusTooManyRequests || api.StatusCode == http.StatusServiceUnavailable) {
		if api.RetryAt.After(time.Now()) {
			return &outlookMailboxRetry{at: api.RetryAt}
		}
		if api.StatusCode == http.StatusTooManyRequests {
			return &outlookMailboxRetry{at: time.Now().Add(outlookThrottleFallback)}
		}
	}
	return err
}

// Only a direct failure of a child collection or an optional well-known
// folder can take this path. Never expose the partial listing to reconciliation.
type outlookOptionalFolderError struct {
	listed map[string]outlookGraphFolder
}

func (*outlookOptionalFolderError) Error() string { return "incomplete Outlook folder discovery" }

func outlookOptionalFolderFailure(err error, listed map[string]outlookGraphFolder) error {
	if outlookAccessDenied(err) {
		return &outlookOptionalFolderError{listed: listed}
	}
	return err
}

// Recheck authorization on both sides of the probe without holding a user
// store across HTTP. A cached provider failure is not an Inbox response.
func (o *SyncOrchestrator) checkOutlookInboxScope(ctx context.Context, account outlookSharedAccount, address string) error {
	if o.userGraphRetryErr != nil || o.sharedOutlookRetryDeferred(account.id) != nil {
		return errSharedGraphAccess
	}
	retry, err := o.currentOutlookMailbox(ctx, account, address)
	if err != nil {
		return err
	}
	if retry.After(time.Now()) {
		return &outlookMailboxRetry{at: retry}
	}
	return nil
}

// An IMAP connection may stay open during a Graph cooldown. Losing
// consent or the mailbox itself invalidates both kinds of access.
func (o *SyncOrchestrator) currentOutlookMailbox(ctx context.Context, account outlookSharedAccount, address string) (time.Time, error) {
	if ctx.Err() != nil || account.owner == "" || account.subject == "" || !sharedGraphEnabled(ctx, o.tokenProvider, account.id) {
		return time.Time{}, errSharedGraphAccess
	}
	var retry time.Time
	err := o.withSyncStore(ctx, func(db *storage.DB) error {
		var err error
		retry, err = db.CheckOutlookMailbox(ctx, account.id, account.owner, account.subject, account.email, address)
		return err
	})
	// A disabled or missing mailbox must not interrupt its siblings.
	if err != nil && !errors.Is(err, storage.ErrSharedMailboxNotFound) {
		return time.Time{}, errSharedGraphAccess
	}
	return retry, err
}

// listedOutlookInbox looks the mailbox's Inbox up by its well-known name and
// finds it in a listing that stopped at a folder the user can't open. A
// denied Inbox is errOutlookMailboxRevoked, and one missing from the listing,
// hidden or listed with another role is errOutlookMailboxIncomplete.
func (o *SyncOrchestrator) listedOutlookInbox(ctx context.Context, token, address string, partial *outlookOptionalFolderError) (outlookGraphFolder, error) {
	var inbox outlookGraphFolder
	endpoint := outlookGraphWellKnownFolderEndpoint(providers.GraphID(address, "inbox"))
	if err := o.outlookJSON(ctx, http.MethodGet, endpoint, token, outlookGraphHeaders(0), nil, &inbox); err != nil {
		if outlookAccessDenied(err) {
			return inbox, errOutlookMailboxRevoked
		}
		return inbox, err
	}
	// Match the exact opaque ID, never the display name. Graph can omit
	// counts in a well-known lookup, so keep them from this poll's listing.
	listed, ok := partial.listed[inbox.ID]
	if !ok || inbox.IsHidden || listed.IsHidden || (listed.Role != "" && listed.Role != "inbox") {
		return inbox, errOutlookMailboxIncomplete
	}
	inbox.fillFromListing(listed)
	return inbox, nil
}

func (o *SyncOrchestrator) verifiedOutlookInbox(ctx context.Context, account outlookSharedAccount, token, address string, partial *outlookOptionalFolderError) (outlookGraphFolderSyncTarget, error) {
	var target outlookGraphFolderSyncTarget
	if err := o.checkOutlookInboxScope(ctx, account, address); err != nil {
		return target, err
	}
	inbox, err := o.listedOutlookInbox(ctx, token, address, partial)
	if err != nil && !errors.Is(err, errOutlookMailboxRevoked) && !errors.Is(err, errOutlookMailboxIncomplete) {
		return target, err
	}
	if err := o.checkOutlookInboxScope(ctx, account, address); err != nil {
		return target, err
	}
	if err != nil {
		return target, err
	}
	inbox.ID = providers.GraphID(address, inbox.ID)
	inbox.ParentFolderID = providers.GraphID(address, inbox.ParentFolderID)
	inbox.Role = "inbox"
	err = o.withSyncStore(ctx, func(db *storage.DB) error {
		id, _, found, err := db.SharedMailboxFolder(ctx, account.id, address, "inbox")
		if err != nil {
			return err
		}
		if !found || id != outlookGraphLocalFolderID(account.id, inbox) {
			return errOutlookMailboxIncomplete
		}
		folders, err := db.GetFoldersForAccount(ctx, account.id)
		if err != nil {
			return err
		}
		for _, f := range folders {
			if f.ID == id && f.AccountID == account.id && f.GraphMailbox == address && f.ProviderRemoteID == inbox.ID {
				target = outlookGraphFolderSyncTarget{Folder: f, Graph: inbox}
				return nil
			}
		}
		return errOutlookMailboxIncomplete
	})
	return target, err
}

// Keep syncing healthy folders. Only a complete poll clears the warning,
// including when a later folder succeeds after an earlier failure.
func (o *SyncOrchestrator) pollOutlookMailbox(ctx context.Context, account outlookSharedAccount, token, address string, verify bool) error {
	accountID := account.id
	folders, failure := listOutlookMailboxFolders(ctx, token, address, o.outlookJSON)
	if verify {
		// Imports and suspended boxes have no usable sender until the root
		// listing and its well-known Inbox have both been verified. A folder
		// the user can't open, a private subfolder say, doesn't hold the
		// mailbox back once its Inbox checks out.
		if partial, ok := failure.(*outlookOptionalFolderError); ok {
			if _, err := o.listedOutlookInbox(ctx, token, address, partial); err != nil {
				return err
			}
		} else if failure != nil {
			return failure
		}
		if account.owner == "" || account.subject == "" || !sharedGraphEnabled(ctx, o.tokenProvider, accountID) {
			return errSharedGraphAccess
		}
		if err := o.withSyncStore(ctx, func(db *storage.DB) error { return db.ConfirmOutlookMailbox(ctx, accountID, account.subject, address) }); err != nil {
			return err
		}
		o.publishOutlookMailboxStatus(accountID)
	}
	var targets []outlookGraphFolderSyncTarget
	if failure == nil {
		targets, failure = o.storeListedOutlookFolders(ctx, accountID, address, folders)
	}
	if partial, ok := failure.(*outlookOptionalFolderError); ok {
		inbox, err := o.verifiedOutlookInbox(ctx, account, token, address, partial)
		if err != nil {
			return err
		}
		// A successful Inbox delta must not clear the discovery warning.
		targets = []outlookGraphFolderSyncTarget{inbox}
	} else if failure != nil {
		return failure
	}
	if len(targets) == 0 {
		return errOutlookMailboxIncomplete
	}
	for i, target := range targets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := o.syncOutlookGraphFolder(ctx, accountID, token, target, nil, i+1, len(targets)); err != nil {
			if errors.Is(err, errOutlookMailboxRevoked) || o.userGraphRetryErr != nil || !OutlookMailboxRetryAt(err).IsZero() {
				return err
			}
			failure = err
			if saveErr := o.setOutlookFolderError(ctx, target.Folder.ID, errOutlookMailboxIncomplete); saveErr != nil {
				log.Printf("record shared folder failure: %v", saveErr)
			}
		}
	}
	if failure == nil {
		return o.syncOutlookSharedColors(ctx, accountID, token, address)
	}
	return failure
}

// Category names belong to the message, but their preset colors live in
// each mailbox's own catalog. Some delegates can read mail without access
// to the catalog. In that case keep the last colors or Gofer's defaults.
func (o *SyncOrchestrator) syncOutlookSharedColors(ctx context.Context, account, token, box string) error {
	var used bool
	if err := o.withSyncStore(ctx, func(db *storage.DB) error {
		return db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages m JOIN message_labels ml ON ml.message_id=m.id
   JOIN labels l ON l.id=ml.label_id WHERE m.account_id=? AND m.graph_mailbox=? AND l.provider_type='outlook')`, account, box).Scan(&used)
	}); err != nil || !used {
		return err
	}
	var catalog outlookCategoriesResponse
	if err := o.outlookJSON(ctx, http.MethodGet, outlookGraphBaseURL+providers.GraphRoot(box)+"/outlook/masterCategories", token, outlookImmutableIDHeaders(), nil, &catalog); err != nil {
		if !OutlookMailboxRetryAt(err).IsZero() || errors.Is(err, errSharedGraphAccess) {
			return err
		}
		return nil
	}
	colors := make(map[string]string)
	for _, c := range catalog.Value {
		colors[strings.ToLower(strings.TrimSpace(c.DisplayName))] = c.Color
	}
	data, err := json.Marshal(colors)
	if err != nil {
		return err
	}
	return o.withSyncStore(ctx, func(db *storage.DB) error {
		_, err := db.Write().ExecContext(ctx, `INSERT INTO label_sync_state(account_id,provider_type,scope,cursor) VALUES(?,'outlook-colors',?,?)
   ON CONFLICT(account_id,provider_type,scope) DO UPDATE SET cursor=excluded.cursor,updated_at=CURRENT_TIMESTAMP WHERE cursor!=excluded.cursor`, account, box, string(data))
		return err
	})
}

// Validate a page before applying even its removals. A missing value is
// different from an empty page, especially during a full reconciliation.
func validateSharedDeltaPage(page outlookGraphMessagesDeltaResponse, collection string, seen map[string]bool) error {
	if page.Value == nil || (page.NextLink == "") == (page.DeltaLink == "") {
		return errOutlookMailboxIncomplete
	}
	for _, msg := range page.Value {
		if strings.TrimSpace(msg.ID) == "" {
			return errOutlookMailboxIncomplete
		}
	}
	link, key := page.DeltaLink, "deltatoken"
	if page.NextLink != "" {
		link, key = page.NextLink, "skiptoken"
		if seen[link] {
			return errOutlookMailboxIncomplete
		}
	}
	return validateSharedDeltaLink(link, collection, key)
}

func validateSharedDeltaLink(link, collection, key string) error {
	if err := validateGraphContinuation(link, collection); err != nil {
		return err
	}
	u, err := url.Parse(link)
	if err != nil {
		return err
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return errOutlookMailboxIncomplete
	}
	found := false
	for name, tokens := range query {
		name = strings.ToLower(strings.TrimPrefix(name, "$"))
		if name == "skiptoken" || name == "deltatoken" {
			if found || name != key || len(tokens) != 1 || strings.TrimSpace(tokens[0]) == "" {
				return errOutlookMailboxIncomplete
			}
			found = true
		}
	}
	if !found {
		return errOutlookMailboxIncomplete
	}
	return nil
}

// A continuation is opaque, but must still address the collection that
// issued it. Never replay a shared link against /me or a sibling mailbox.
func validateGraphContinuation(endpoint, collection string) error {
	if err := validateUserGraphEndpoint(endpoint); err != nil {
		return err
	}
	target, err := url.Parse(endpoint)
	if err != nil {
		return err
	}
	expected, err := url.Parse(collection)
	if err != nil {
		return err
	}
	// Graph can lowercase collection names on continuation links. Keep
	// mailbox addresses and opaque object IDs case-sensitive.
	normalize := func(path string) string {
		return strings.NewReplacer("/mailFolders/", "/mailfolders/", "/mailFolders(", "/mailfolders(", "/childFolders/", "/childfolders/").Replace(path + "/")
	}
	path, want := normalize(target.Path), normalize(expected.Path)
	if path == want {
		return nil
	}
	// Graph can spell the folder key as an OData segment on the next page.
	// Accept only the very same opaque key under the original mailbox.
	if root, rest, ok := strings.Cut(want, "/mailfolders/"); ok {
		if id, suffix, ok := strings.Cut(rest, "/"); ok && id != "" && path == root+"/mailfolders('"+id+"')/"+suffix {
			return nil
		}
	}
	return fmt.Errorf("Graph continuation changed collection")
}

func (o *SyncOrchestrator) syncOutlookMailboxFolders(ctx context.Context, accountID, token, box string) ([]outlookGraphFolderSyncTarget, error) {
	folders, err := listOutlookMailboxFolders(ctx, token, box, o.outlookJSON)
	if err != nil {
		return nil, err
	}
	return o.storeListedOutlookFolders(ctx, accountID, box, folders)
}

func (o *SyncOrchestrator) storeListedOutlookFolders(ctx context.Context, accountID, box string, folders []outlookGraphFolder) ([]outlookGraphFolderSyncTarget, error) {
	if box != "" {
		for i := range folders {
			f := &folders[i]
			f.ID = providers.GraphID(box, f.ID)
			f.ParentFolderID = providers.GraphID(box, f.ParentFolderID)
			// Only the well-known folder lookup can assign a shared role.
			if f.Role == "" {
				f.Role = "custom"
			}
		}
	}
	return o.storeOutlookFolders(ctx, accountID, box, folders)
}
