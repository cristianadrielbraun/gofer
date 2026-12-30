package mail

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	netmail "net/mail"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const (
	outlookGraphMessagePageSize = 250
)

type outlookGraphFolder struct {
	ID               string `json:"id"`
	DisplayName      string `json:"displayName"`
	ParentFolderID   string `json:"parentFolderId"`
	ChildFolderCount int    `json:"childFolderCount"`
	TotalItemCount   int    `json:"totalItemCount"`
	UnreadItemCount  int    `json:"unreadItemCount"`
	IsHidden         bool   `json:"isHidden"`
	Role             string `json:"-"`
	DisplayPath      string `json:"-"`
}

type outlookGraphFoldersResponse struct {
	Value    []outlookGraphFolder `json:"value"`
	NextLink string               `json:"@odata.nextLink"`
}

type outlookGraphEmailAddress struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

type outlookGraphRecipient struct {
	EmailAddress outlookGraphEmailAddress `json:"emailAddress"`
}

type outlookGraphBody struct {
	ContentType string `json:"contentType"`
	Content     string `json:"content"`
}

type outlookGraphFlag struct {
	FlagStatus string `json:"flagStatus"`
}

type outlookGraphHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type outlookGraphRemoved struct {
	Reason string `json:"reason"`
}

type outlookGraphMessage struct {
	ID                     string                  `json:"id"`
	InternetMessageID      string                  `json:"internetMessageId"`
	ConversationID         string                  `json:"conversationId"`
	ParentFolderID         string                  `json:"parentFolderId"`
	Subject                string                  `json:"subject"`
	BodyPreview            string                  `json:"bodyPreview"`
	Body                   outlookGraphBody        `json:"body"`
	Categories             []string                `json:"categories"`
	From                   outlookGraphRecipient   `json:"from"`
	Sender                 outlookGraphRecipient   `json:"sender"`
	ToRecipients           []outlookGraphRecipient `json:"toRecipients"`
	CCRecipients           []outlookGraphRecipient `json:"ccRecipients"`
	BCCRecipients          []outlookGraphRecipient `json:"bccRecipients"`
	ReceivedDateTime       time.Time               `json:"receivedDateTime"`
	SentDateTime           time.Time               `json:"sentDateTime"`
	IsRead                 bool                    `json:"isRead"`
	IsDraft                bool                    `json:"isDraft"`
	HasAttachments         bool                    `json:"hasAttachments"`
	Flag                   outlookGraphFlag        `json:"flag"`
	InternetMessageHeaders []outlookGraphHeader    `json:"internetMessageHeaders"`
	Removed                *outlookGraphRemoved    `json:"@removed,omitempty"`
}

type outlookGraphMessagesDeltaResponse struct {
	Value     []outlookGraphMessage `json:"value"`
	NextLink  string                `json:"@odata.nextLink"`
	DeltaLink string                `json:"@odata.deltaLink"`
}

type outlookGraphAttachment struct {
	ODataType   string `json:"@odata.type"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
	IsInline    bool   `json:"isInline"`
	ContentID   string `json:"contentId"`
}

type outlookGraphAttachmentsResponse struct {
	Value    []outlookGraphAttachment `json:"value"`
	NextLink string                   `json:"@odata.nextLink"`
}

type outlookGraphFolderSyncTarget struct {
	Folder storage.FolderSyncInfo
	Graph  outlookGraphFolder
	// A quick Inbox check already fetched this page. Only the scheduled
	// poll may start or restart a baseline.
	firstPage  *outlookGraphMessagesDeltaResponse
	checkInbox func(context.Context) error
}

func (o *SyncOrchestrator) shouldUseOutlookGraphMail(cfg *models.AccountConfig) bool {
	return cfg != nil && strings.TrimSpace(cfg.Provider) == providers.ProviderOutlook
}

func (o *SyncOrchestrator) syncOutlookGraphAccount(ctx context.Context, accountID string, includeIDLEFolders bool) error {
	graphTokens, ok := o.tokenProvider.(graphMailTokenProvider)
	if !ok {
		return fmt.Errorf("outlook graph mail token provider is unavailable")
	}
	token, err := graphTokens.GetMicrosoftGraphMailTokenForAccount(ctx, accountID)
	if err != nil {
		return o.recordOutlookRetry(ctx, err)
	}

	if o.imapScope != nil {
		o.userGraphToken = token
	}
	targets, err := o.syncOutlookGraphFolders(ctx, accountID, token)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		o.syncOutlookShared(ctx, accountID, token)
		o.publishEvent(Event{Type: EventAccountSyncStatus, AccountID: accountID, Payload: accountSyncProgressPayload(ctx, accountSyncBackground, map[string]any{
			"status":                "ok",
			"account_folders_total": 0,
			"provider":              "graph",
		})})
		return nil
	}

	o.backfillOutlookGraphMessageIDs(ctx, accountID, token, 250)

	categoriesByName, err := o.syncOutlookCategoryCatalog(ctx, accountID, token)
	if err != nil {
		log.Printf("outlook graph sync %s: category catalog: %v", accountID, err)
		categoriesByName = map[string]outlookCategory{}
	}

	var firstFolderErr error
	failedFolders := 0
	for i, target := range targets {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if err := o.syncOutlookGraphFolder(ctx, accountID, token, target, categoriesByName, i+1, len(targets)); err != nil {
			log.Printf("outlook graph sync folder %s/%s: %v", accountID, target.Graph.DisplayName, err)
			failedFolders++
			if firstFolderErr == nil {
				firstFolderErr = err
			}
			_ = o.setOutlookFolderError(ctx, target.Folder.ID, err)
		}
	}

	o.replayOutlookLabelMutationQueue(ctx, accountID, token)
	o.syncOutlookShared(ctx, accountID, token)
	if failedFolders > 0 {
		return fmt.Errorf("%d Outlook Graph folder sync(s) failed: %w", failedFolders, firstFolderErr)
	}
	return nil
}

func (o *SyncOrchestrator) backfillOutlookGraphMessageIDs(ctx context.Context, accountID, token string, limit int) {
	if o.db == nil && o.imapScope == nil {
		return
	}
	candidates, err := o.outlookRepository().ListProviderMessageIDBackfillCandidates(ctx, accountID, limit)
	if err != nil {
		log.Printf("outlook graph id backfill %s: list candidates: %v", accountID, err)
		return
	}
	if len(candidates) == 0 {
		return
	}
	request := func(method, endpoint string, body, out any) error {
		return o.outlookJSON(ctx, method, endpoint, token, outlookGraphHeaders(0), body, out)
	}
	var resolved, missing, failed int
	for _, candidate := range candidates {
		select {
		case <-ctx.Done():
			log.Printf("outlook graph id backfill %s: context canceled after %d resolved, %d missing, %d failed", accountID, resolved, missing, failed)
			return
		default:
		}
		copies, err := FindOutlookCopies(request, outlookGraphBaseURL, "", candidate.InternetMessageID)
		if err != nil {
			failed++
			log.Printf("outlook graph id backfill %s message=%d: %v", accountID, candidate.MessageID, err)
			continue
		}
		found, err := OutlookCopyInFolder(copies, candidate.FolderProviderID, nil)
		if err != nil {
			missing++
			continue
		}
		if err := o.outlookRepository().SetFolderCopyProviderID(ctx, candidate.MessageID, candidate.FolderID, found.ID); err != nil {
			failed++
			log.Printf("outlook graph id backfill %s message=%d cache: %v", accountID, candidate.MessageID, err)
			continue
		}
		resolved++
	}
	log.Printf("outlook graph id backfill %s: %d resolved, %d missing, %d failed", accountID, resolved, missing, failed)
}

// OutlookCopy is a message Outlook has with a Message-ID. Mail sent to
// oneself is two of them, the one in Sent Items and the received one.
type OutlookCopy struct {
	ID                string `json:"id"`
	InternetMessageID string `json:"internetMessageId"`
	ParentFolderID    string `json:"parentFolderId"`
}

// ErrOutlookCopyUnclear means that Outlook has the message, but not where a
// change expects it, so the change can't tell which copy it is for. The next
// sync of the folder names the copy there.
var ErrOutlookCopyUnclear = errors.New("Outlook message identity is ambiguous")

// FindOutlookCopies returns the messages a mailbox has with a Message-ID, in
// whichever folder they are. An empty mailbox is the account's own; the ids of
// a shared one name it (providers.GraphID), as the stored ids do. A copy of the
// same message in another mailbox is another message.
func FindOutlookCopies(request ProviderRequest, graphBaseURL, mailbox, internetMessageID string) ([]OutlookCopy, error) {
	internetMessageID = strings.TrimSpace(internetMessageID)
	if internetMessageID == "" {
		return nil, errors.New("message has no internet message id")
	}
	values := url.Values{}
	values.Set("$filter", "internetMessageId eq '"+strings.ReplaceAll(internetMessageID, "'", "''")+"'")
	values.Set("$select", "id,internetMessageId,parentFolderId")
	values.Set("$top", "10")
	var response struct {
		NextLink string        `json:"@odata.nextLink"`
		Value    []OutlookCopy `json:"value"`
	}
	if err := request(http.MethodGet, graphBaseURL+providers.GraphRoot(mailbox)+"/messages?"+values.Encode(), nil, &response); err != nil {
		return nil, err
	}
	if response.NextLink != "" {
		return nil, errors.New("Outlook message identity search is incomplete")
	}
	for i, found := range response.Value {
		if found.ID = strings.TrimSpace(found.ID); found.ID == "" || (found.InternetMessageID != "" && found.InternetMessageID != internetMessageID) {
			return nil, ErrOutlookCopyUnclear
		}
		found.ID = providers.GraphID(mailbox, found.ID)
		found.ParentFolderID = providers.GraphID(mailbox, found.ParentFolderID)
		response.Value[i] = found
	}
	return response.Value, nil
}

// OutlookCopyInFolder picks the copy in the folder with the Graph id
// folderID. A copy elsewhere is only picked when it is the only one and not
// one of others, the ids of the message's other copies: then the message was
// moved outside Gofer. Anything else is ErrOutlookCopyUnclear, since a change
// must not reach a copy it isn't for.
func OutlookCopyInFolder(copies []OutlookCopy, folderID string, others []string) (OutlookCopy, error) {
	var inFolder []OutlookCopy
	for _, found := range copies {
		if folderID != "" && found.ParentFolderID == folderID {
			inFolder = append(inFolder, found)
		}
	}
	switch {
	case len(inFolder) == 1:
		return inFolder[0], nil
	case len(inFolder) == 0 && len(copies) == 1 && !slices.Contains(others, copies[0].ID):
		return copies[0], nil
	}
	return OutlookCopy{}, ErrOutlookCopyUnclear
}

func (o *SyncOrchestrator) syncOutlookGraphFolders(ctx context.Context, accountID, token string) ([]outlookGraphFolderSyncTarget, error) {
	return o.syncOutlookMailboxFolders(ctx, accountID, token, "")
}

func (o *SyncOrchestrator) storeOutlookFolders(ctx context.Context, accountID, box string, folders []outlookGraphFolder) ([]outlookGraphFolderSyncTarget, error) {
	assignOutlookGraphFolderPaths(folders)
	sortOutlookGraphFolders(folders)

	inputs := make([]storage.UpsertFolderInput, 0, len(folders))
	for i, folder := range folders {
		if strings.TrimSpace(folder.ID) == "" || folder.IsHidden {
			continue
		}
		localID := outlookGraphLocalFolderID(accountID, folder)
		parentID := ""
		if parent := outlookGraphParentFolder(folders, folder.ParentFolderID); parent != nil {
			parentID = outlookGraphLocalFolderID(accountID, *parent)
		}
		role := outlookGraphFolderRole(folder)
		order := outlookGraphFolderSortOrder(role, i)
		// The stored name is the folder's own: remoteName is its path, which the
		// tree of parents already shows.
		remoteName := outlookGraphFolderRemoteName(folder)
		name := displayName(folder.DisplayName, role)
		sharedRole := ""
		if box != "" {
			sharedRole, role = role, "custom"
			remoteName = box + "/" + remoteName
		}
		inputs = append(inputs, storage.UpsertFolderInput{
			ID:               localID,
			AccountID:        accountID,
			ParentID:         parentID,
			RemoteID:         remoteName,
			ProviderRemoteID: folder.ID,
			Name:             name,
			SharedMailbox:    box,
			SharedRole:       sharedRole,
			Icon:             imap.RoleIcon(role),
			Role:             role,
			Selectable:       true,
			SortOrder:        order,
			// Shared counts advance with the successfully synced delta.
			CountsKnown: box == "",
			TotalCount:  graphFolderCount(folder.TotalItemCount),
			UnreadCount: graphFolderCount(folder.UnreadItemCount),
		})
	}
	if len(inputs) > 0 {
		if err := o.outlookRepository().UpsertFolders(ctx, inputs); err != nil {
			return nil, err
		}
	}
	seenProviderIDs := make([]string, 0, len(folders))
	for _, folder := range folders {
		if strings.TrimSpace(folder.ID) != "" {
			seenProviderIDs = append(seenProviderIDs, folder.ID)
		}
	}
	var reconcileResult storage.FolderDiscoveryResult
	err := o.withSyncStore(ctx, func(db *storage.DB) error {
		var err error
		reconcileResult, err = db.ReconcileOutlookFolders(ctx, accountID, box, providerRemoteIDsFromFolderInputs(inputs), seenProviderIDs, time.Now().UTC())
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("reconcile Outlook folders: %w", err)
	}
	if reconcileResult.Changed() {
		log.Printf("reconciled Outlook folders %s: missing=%d removed=%d recovered=%d", accountID, len(reconcileResult.MissingIDs), len(reconcileResult.RemovedIDs), len(reconcileResult.RecoveredIDs))
		o.publishFolderReconciliationChange(accountID, reconcileResult)
	}

	localFolders, err := o.outlookRepository().GetFoldersForAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	graphByID := make(map[string]outlookGraphFolder, len(folders))
	for _, folder := range folders {
		if strings.TrimSpace(folder.ID) != "" {
			graphByID[folder.ID] = folder
		}
	}
	targets := make([]outlookGraphFolderSyncTarget, 0, len(localFolders))
	for _, folder := range localFolders {
		if folder.GraphMailbox != box || strings.TrimSpace(folder.ProviderRemoteID) == "" {
			continue
		}
		graphFolder, ok := graphByID[folder.ProviderRemoteID]
		if !ok {
			continue
		}
		targets = append(targets, outlookGraphFolderSyncTarget{Folder: folder, Graph: graphFolder})
	}
	sort.SliceStable(targets, func(i, j int) bool {
		return outlookGraphFolderSortOrder(targets[i].Folder.Role, i) < outlookGraphFolderSortOrder(targets[j].Folder.Role, j)
	})
	return targets, nil
}

func listOutlookGraphFolders(ctx context.Context, token string) ([]outlookGraphFolder, error) {
	return listOutlookGraphFoldersWithRequest(ctx, token, providerJSON)
}

func listOutlookGraphFoldersWithRequest(ctx context.Context, token string, request graphJSONRequest) ([]outlookGraphFolder, error) {
	return listOutlookMailboxFolders(ctx, token, "", request)
}

func listOutlookMailboxFolders(ctx context.Context, token, box string, request graphJSONRequest) ([]outlookGraphFolder, error) {
	foldersByID := map[string]outlookGraphFolder{}
	root := outlookGraphMailFoldersEndpoint(box)
	queue := []string{root}
	seen := make(map[string]bool)
	for len(queue) > 0 {
		endpoint := queue[0]
		childCollection := endpoint != root
		queue = queue[1:]
		for endpoint != "" {
			if box != "" {
				if seen[endpoint] {
					return nil, errOutlookMailboxIncomplete
				}
				seen[endpoint] = true
			}
			var response outlookGraphFoldersResponse
			if err := request(ctx, http.MethodGet, endpoint, token, outlookGraphHeaders(0), nil, &response); err != nil {
				if box != "" && childCollection {
					return nil, outlookOptionalFolderFailure(err, foldersByID)
				}
				if box != "" && endpoint == root && outlookAccessDenied(err) {
					return nil, errOutlookMailboxRevoked
				}
				return nil, err
			}
			if box != "" && response.Value == nil {
				return nil, errOutlookMailboxIncomplete
			}
			for _, folder := range response.Value {
				folder.ID = strings.TrimSpace(folder.ID)
				folder.DisplayName = strings.TrimSpace(folder.DisplayName)
				if folder.ID == "" || folder.DisplayName == "" {
					if box != "" {
						return nil, errOutlookMailboxIncomplete
					}
					continue
				}
				if _, duplicate := foldersByID[folder.ID]; box != "" && duplicate {
					// A repeated ID may have conflicting visibility or parentage.
					return nil, errOutlookMailboxIncomplete
				}
				foldersByID[folder.ID] = folder
				if folder.ChildFolderCount > 0 {
					queue = append(queue, outlookGraphChildFoldersEndpoint(providers.GraphID(box, folder.ID)))
				}
			}
			if box != "" && response.NextLink != "" {
				if err := validateGraphContinuation(response.NextLink, endpoint); err != nil {
					return nil, err
				}
			}
			endpoint = strings.TrimSpace(response.NextLink)
		}
	}

	// Check the Inbox last. If an optional lookup fails, the partial poll
	// can verify the Inbox once, after the failure, in a known order.
	for _, known := range []struct{ name, role string }{
		{"sentitems", "sent"}, {"drafts", "drafts"}, {"deleteditems", "trash"},
		{"junkemail", "junk"}, {"archive", "archive"}, {"inbox", "inbox"},
	} {
		wellKnown, role := known.name, known.role
		var folder outlookGraphFolder
		err := request(ctx, http.MethodGet, outlookGraphWellKnownFolderEndpoint(providers.GraphID(box, wellKnown)), token, outlookGraphHeaders(0), nil, &folder)
		if err != nil {
			if box != "" && role == "inbox" && outlookAccessDenied(err) {
				return nil, errOutlookMailboxRevoked
			}
			if status, ok := providerAPIStatus(err); ok && status == http.StatusNotFound {
				continue
			}
			if box != "" && role != "inbox" {
				return nil, outlookOptionalFolderFailure(err, foldersByID)
			}
			return nil, err
		}
		folder.ID = strings.TrimSpace(folder.ID)
		if folder.ID == "" {
			if box != "" {
				return nil, errOutlookMailboxIncomplete
			}
			continue
		}
		// An Inbox absent from the listing indicates incomplete discovery.
		// Never reconcile that partial set against the stored folders.
		if _, listed := foldersByID[folder.ID]; box != "" && role == "inbox" && !listed {
			return nil, errOutlookMailboxIncomplete
		}
		folder.Role = role
		if existing, ok := foldersByID[folder.ID]; ok {
			if box != "" && existing.Role != "" && existing.Role != role {
				return nil, fmt.Errorf("ambiguous shared Outlook folder role")
			}
			folder.fillFromListing(existing)
		}
		foldersByID[folder.ID] = folder
	}

	folders := make([]outlookGraphFolder, 0, len(foldersByID))
	for _, folder := range foldersByID {
		folders = append(folders, folder)
	}
	return folders, nil
}

// A well-known lookup may omit properties returned by the listing.
func (folder *outlookGraphFolder) fillFromListing(listed outlookGraphFolder) {
	if strings.TrimSpace(folder.DisplayName) == "" {
		folder.DisplayName = listed.DisplayName
	}
	if strings.TrimSpace(folder.ParentFolderID) == "" {
		folder.ParentFolderID = listed.ParentFolderID
	}
	if folder.ChildFolderCount == 0 {
		folder.ChildFolderCount = listed.ChildFolderCount
	}
	if folder.TotalItemCount == 0 {
		folder.TotalItemCount = listed.TotalItemCount
	}
	if folder.UnreadItemCount == 0 {
		folder.UnreadItemCount = listed.UnreadItemCount
	}
	folder.IsHidden = listed.IsHidden
}

func outlookGraphMailFoldersEndpoint(box string) string {
	values := url.Values{}
	values.Set("$select", "id,displayName,parentFolderId,childFolderCount,totalItemCount,unreadItemCount,isHidden")
	values.Set("$top", "100")
	return outlookGraphBaseURL + providers.GraphRoot(box) + "/mailFolders?" + values.Encode()
}

func outlookGraphChildFoldersEndpoint(folderID string) string {
	values := url.Values{}
	values.Set("$select", "id,displayName,parentFolderId,childFolderCount,totalItemCount,unreadItemCount,isHidden")
	values.Set("$top", "100")
	return outlookGraphBaseURL + providers.GraphFolderPath(folderID) + "/childFolders?" + values.Encode()
}

func outlookGraphWellKnownFolderEndpoint(wellKnown string) string {
	values := url.Values{}
	values.Set("$select", "id,displayName,parentFolderId,childFolderCount,totalItemCount,unreadItemCount,isHidden")
	return outlookGraphBaseURL + providers.GraphFolderPath(wellKnown) + "?" + values.Encode()
}

func outlookGraphFolderEndpoint(folderID string) string {
	values := url.Values{}
	values.Set("$select", "id,displayName,parentFolderId,childFolderCount,totalItemCount,unreadItemCount,isHidden")
	return outlookGraphBaseURL + providers.GraphFolderPath(folderID) + "?" + values.Encode()
}

func outlookGraphMessagesDeltaEndpoint(folderID string, includeBody bool) string {
	values := url.Values{}
	values.Set("$select", outlookGraphMessageSelect(includeBody))
	return outlookGraphBaseURL + providers.GraphFolderPath(folderID) + "/messages/delta?" + values.Encode()
}

func outlookGraphMessageEndpoint(providerMessageID string, includeBody bool) string {
	values := url.Values{}
	values.Set("$select", outlookGraphMessageSelect(includeBody))
	return outlookGraphBaseURL + providers.GraphMessagePath(providerMessageID) + "?" + values.Encode()
}

func outlookGraphMessageSelect(includeBody bool) string {
	fields := []string{
		"id",
		"internetMessageId",
		"conversationId",
		"parentFolderId",
		"subject",
		"from",
		"sender",
		"toRecipients",
		"ccRecipients",
		"bccRecipients",
		"receivedDateTime",
		"sentDateTime",
		"bodyPreview",
		"categories",
		"isRead",
		"isDraft",
		"flag",
		"hasAttachments",
		"internetMessageHeaders",
	}
	if includeBody {
		fields = append(fields, "body")
	}
	return strings.Join(fields, ",")
}

func outlookGraphHeaders(pageSize int) map[string]string {
	headers := outlookImmutableIDHeaders()
	if pageSize > 0 {
		headers["Prefer"] = fmt.Sprintf(`%s, odata.maxpagesize=%d`, headers["Prefer"], pageSize)
	}
	return headers
}

func syncOutlookGraphFolderRoleFromDisplayName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "inbox":
		return "inbox"
	case "sent", "sent items":
		return "sent"
	case "drafts":
		return "drafts"
	case "deleted items", "trash":
		return "trash"
	case "junk email", "junk", "spam":
		return "junk"
	case "archive", "archives":
		return "archive"
	default:
		return "custom"
	}
}

func outlookGraphFolderRole(folder outlookGraphFolder) string {
	if strings.TrimSpace(folder.Role) != "" {
		return strings.TrimSpace(folder.Role)
	}
	return syncOutlookGraphFolderRoleFromDisplayName(folder.DisplayName)
}

func outlookGraphFolderRemoteName(folder outlookGraphFolder) string {
	switch outlookGraphFolderRole(folder) {
	case "inbox":
		return "Inbox"
	case "sent":
		return "Sent Items"
	case "drafts":
		return "Drafts"
	case "trash":
		return "Deleted Items"
	case "junk":
		return "Junk Email"
	case "archive":
		return "Archive"
	}
	if strings.TrimSpace(folder.DisplayPath) != "" {
		return strings.TrimSpace(folder.DisplayPath)
	}
	return strings.TrimSpace(folder.DisplayName)
}

func outlookGraphLocalFolderID(accountID string, folder outlookGraphFolder) string {
	return storage.FolderIDForIdentity(accountID, "outlook", folder.ID)
}

func outlookGraphFolderSortOrder(role string, fallback int) int {
	switch role {
	case "inbox":
		return 0
	case "starred":
		return 1
	case "sent":
		return 2
	case "drafts":
		return 3
	case "archive":
		return 4
	case "junk":
		return 5
	case "trash":
		return 6
	default:
		return 100 + fallback
	}
}

func graphFolderCount(count int) int {
	if count < 0 {
		return 0
	}
	return count
}

func fetchOutlookGraphFolder(ctx context.Context, token, folderID string) (outlookGraphFolder, error) {
	var folder outlookGraphFolder
	if err := providerJSON(ctx, http.MethodGet, outlookGraphFolderEndpoint(folderID), token, outlookGraphHeaders(0), nil, &folder); err != nil {
		return outlookGraphFolder{}, err
	}
	folder.ID = strings.TrimSpace(folder.ID)
	folder.DisplayName = strings.TrimSpace(folder.DisplayName)
	return folder, nil
}

func outlookGraphParentFolder(folders []outlookGraphFolder, parentID string) *outlookGraphFolder {
	parentID = strings.TrimSpace(parentID)
	if parentID == "" {
		return nil
	}
	for i := range folders {
		if folders[i].ID == parentID {
			return &folders[i]
		}
	}
	return nil
}

func assignOutlookGraphFolderPaths(folders []outlookGraphFolder) {
	byID := make(map[string]*outlookGraphFolder, len(folders))
	for i := range folders {
		byID[folders[i].ID] = &folders[i]
	}
	var pathFor func(*outlookGraphFolder, map[string]bool) string
	pathFor = func(folder *outlookGraphFolder, seen map[string]bool) string {
		if folder == nil {
			return ""
		}
		if strings.TrimSpace(folder.DisplayPath) != "" {
			return folder.DisplayPath
		}
		name := strings.TrimSpace(folder.DisplayName)
		if name == "" {
			name = strings.TrimSpace(folder.ID)
		}
		if folder.ParentFolderID == "" || seen[folder.ID] {
			folder.DisplayPath = name
			return folder.DisplayPath
		}
		seen[folder.ID] = true
		parentPath := pathFor(byID[folder.ParentFolderID], seen)
		if parentPath == "" {
			folder.DisplayPath = name
		} else {
			folder.DisplayPath = parentPath + "/" + name
		}
		return folder.DisplayPath
	}
	for i := range folders {
		pathFor(&folders[i], map[string]bool{})
	}
}

func sortOutlookGraphFolders(folders []outlookGraphFolder) {
	sort.SliceStable(folders, func(i, j int) bool {
		leftRole := outlookGraphFolderRole(folders[i])
		rightRole := outlookGraphFolderRole(folders[j])
		leftOrder := outlookGraphFolderSortOrder(leftRole, i)
		rightOrder := outlookGraphFolderSortOrder(rightRole, j)
		if leftOrder != rightOrder {
			return leftOrder < rightOrder
		}
		return strings.ToLower(outlookGraphFolderRemoteName(folders[i])) < strings.ToLower(outlookGraphFolderRemoteName(folders[j]))
	})
}

func (o *SyncOrchestrator) syncOutlookGraphFolder(ctx context.Context, accountID, token string, target outlookGraphFolderSyncTarget, categoriesByName map[string]outlookCategory, folderIndex, folderTotal int) (syncErr error) {
	folder := target.Folder
	graphFolder := target.Graph
	box, _ := providers.GraphObject(graphFolder.ID)
	validateDelta := func(endpoint string) error {
		if box != "" {
			return validateGraphContinuation(endpoint, outlookGraphMessagesDeltaEndpoint(graphFolder.ID, false))
		}
		if o.imapScope != nil {
			return validateUserGraphEndpoint(endpoint)
		}
		return nil
	}
	full := outlookGraphFolderNeedsFullReconcile(folder)
	endpoint := strings.TrimSpace(folder.SyncCursor)
	resumingFull := full && outlookGraphDeltaNextLink(endpoint)
	fullStartedFromBaseline := full && !resumingFull
	if full {
		if !resumingFull {
			endpoint = outlookGraphMessagesDeltaEndpoint(graphFolder.ID, false)
			if err := o.outlookRepository().StartProviderFolderBaseline(o.outlookPersistContext(ctx), folder.ID); err != nil {
				return err
			}
		}
	} else if endpoint == "" {
		endpoint = outlookGraphMessagesDeltaEndpoint(graphFolder.ID, o.imapScope == nil)
	}

	eventTotal := 0
	totalEstimated := true
	folderName := displayName(folder.RemoteID, folder.Role)
	startedCurrent := 0
	if resumingFull {
		startedCurrent = folder.SyncProgressCurrent
	}
	// Messages a later sync stores in the folder for the first time are new
	// mail, announced as IMAP does once they are stored. A full baseline
	// announces nothing.
	var fresh newMailSummary
	o.publishEvent(Event{Type: EventSyncStarted, AccountID: accountID, FolderID: folder.ID, FolderRole: folder.Role, Current: startedCurrent, Total: eventTotal, Payload: o.folderSyncProgressPayload(ctx, accountID, folderName, "graph", map[string]any{
		"account_folders_total": folderTotal,
		"account_folders_done":  folderIndex - 1,
		"total_estimated":       totalEstimated,
	})})
	defer func() {
		payload := map[string]any{
			"account_folders_total": folderTotal,
			"account_folders_done":  folderIndex,
			"status":                "complete",
		}
		if syncErr != nil {
			payload["status"] = "error"
			if box == "" {
				payload["error"] = syncErr.Error()
			}
			if ctx.Err() != nil {
				payload["status"] = "cancelled"
			}
		}
		o.publishEvent(Event{Type: EventSyncComplete, AccountID: accountID, FolderID: folder.ID, FolderRole: folder.Role, Payload: o.folderSyncProgressPayload(o.outlookPersistContext(ctx), accountID, folderName, "graph", payload)})
		if len(fresh.arrivals) > 0 {
			fresh.ApplyRules(o.runMailRules(o.outlookPersistContext(ctx), accountID))
		}
		o.publishNewMail(o.outlookPersistContext(ctx), accountID, folder.ID, folder.RemoteID, fresh)
	}()

	fetched := startedCurrent
	seenProviderIDs := map[string]bool{}
	var postPageErr error
	first := target.firstPage
	request := o.outlookJSON
	if target.checkInbox != nil {
		// A continuation or a message detail can arrive after the owner
		// disabled the mailbox. Recheck before applying its contents.
		request = func(ctx context.Context, method, endpoint, token string, headers map[string]string, body, out any) error {
			if err := o.outlookJSON(ctx, method, endpoint, token, headers, body, out); err != nil {
				return err
			}
			return target.checkInbox(ctx)
		}
	}
	seenPages := make(map[string]bool)
	for endpoint != "" {
		if err := validateDelta(endpoint); err != nil {
			return err
		}
		var response outlookGraphMessagesDeltaResponse
		var err error
		if first != nil {
			response, first = *first, nil
		} else {
			err = request(ctx, http.MethodGet, endpoint, token, outlookGraphHeaders(outlookGraphMessagePageSize), nil, &response)
		}
		if err != nil {
			if target.firstPage != nil {
				return err
			}
			// A delta URL identifies a folder or a page, not the mailbox.
			// Recheck the Inbox independently before revoking its sender.
			if box != "" && graphFolder.Role == "inbox" && o.userGraphRetryErr == nil && outlookAccessDenied(err) {
				var inbox outlookGraphFolder
				check := outlookGraphWellKnownFolderEndpoint(providers.GraphID(box, "inbox"))
				if checkErr := o.outlookJSON(ctx, http.MethodGet, check, token, outlookGraphHeaders(0), nil, &inbox); checkErr != nil {
					if outlookAccessDenied(checkErr) {
						return errOutlookMailboxRevoked
					}
					return checkErr
				}
			}
			if !full || (resumingFull && (box != "" || o.imapScope != nil)) {
				if status, ok := providerAPIStatus(err); ok && status == http.StatusGone {
					log.Printf("outlook graph delta cursor expired for %s/%s, restarting full delta", accountID, graphFolder.DisplayName)
					full = true
					resumingFull = false
					fullStartedFromBaseline = true
					seenProviderIDs = map[string]bool{}
					fetched = 0
					endpoint = outlookGraphMessagesDeltaEndpoint(graphFolder.ID, false)
					if startErr := o.outlookRepository().StartProviderFolderBaseline(o.outlookPersistContext(ctx), folder.ID); startErr != nil {
						return startErr
					}
					o.publishEvent(Event{Type: EventSyncProgress, AccountID: accountID, FolderID: folder.ID, FolderRole: folder.Role, Current: 0, Total: 0, Payload: o.folderSyncProgressPayload(ctx, accountID, folderName, "graph", map[string]any{"total_estimated": true})})
					continue
				}
			}
			return err
		}

		if box != "" {
			seenPages[endpoint] = true
			if err := validateSharedDeltaPage(response, outlookGraphMessagesDeltaEndpoint(graphFolder.ID, false), seenPages); err != nil {
				return err
			}
		}
		persistCtx := o.outlookPersistContext(ctx)
		upserts := make([]storage.ProviderSyncMessage, 0, len(response.Value))
		bodySources := make([]outlookGraphMessage, 0, len(response.Value))
		folderStateDirty := false
		for _, msg := range response.Value {
			msg.ID = strings.TrimSpace(msg.ID)
			if msg.ID == "" {
				continue
			}
			rawID := msg.ID
			msg.ID = providers.GraphID(box, rawID)
			if msg.Removed != nil {
				if err := o.outlookRepository().MarkProviderMessageRemovedFromFolder(persistCtx, accountID, folder.ID, msg.ID); err != nil {
					return fmt.Errorf("outlook graph delta remove %s/%s message=%s: %w", accountID, graphFolder.DisplayName, msg.ID, err)
				}
				folderStateDirty = true
				continue
			}
			if full {
				seenProviderIDs[msg.ID] = true
			}
			hydrated, found, err := fetchOutlookGraphMessageDetailWithRequest(ctx, token, msg, !full && o.imapScope == nil, request, o.imapScope != nil || box != "")
			if err != nil {
				return fmt.Errorf("outlook graph message detail %s/%s message=%s: %w", accountID, graphFolder.DisplayName, msg.ID, err)
			}
			if !found {
				if o.imapScope != nil || box != "" {
					return fmt.Errorf("Graph message %s is unavailable; delta checkpoint retained for retry", msg.ID)
				}
				continue
			}
			msg = hydrated
			msg.ConversationID = providers.GraphID(box, msg.ConversationID)
			upserts = append(upserts, outlookGraphMessageToProviderSync(accountID, folder.ID, msg, categoriesByName))
			bodySources = append(bodySources, msg)
		}
		if len(upserts) > 0 {
			var known map[string]bool
			if !full {
				providerIDs := make([]string, 0, len(upserts))
				for _, upsert := range upserts {
					providerIDs = append(providerIDs, upsert.ProviderMessageID)
				}
				if known, err = o.outlookRepository().KnownProviderFolderCopies(persistCtx, accountID, folder.ID, providerIDs); err != nil {
					return err
				}
				for i := range upserts {
					upserts[i].Arrived = !known[upserts[i].ProviderMessageID]
				}
			}
			idsByProvider, err := o.outlookRepository().UpsertProviderSyncMessages(persistCtx, upserts)
			if err != nil {
				return err
			}
			if !full {
				for _, upsert := range upserts {
					if !known[upsert.ProviderMessageID] {
						fresh.AddProvider(upsert, providerNewMail(upsert))
						// A delegated delta can list the same change twice.
						if box != "" {
							known[upsert.ProviderMessageID] = true
						}
					}
				}
			}
			folderStateDirty = true
			if full {
				messageIDs := make([]int64, 0, len(idsByProvider))
				for _, messageID := range idsByProvider {
					messageIDs = append(messageIDs, messageID)
				}
				if err := o.outlookRepository().RefreshFolderThreadsForMessages(persistCtx, folder.ID, messageIDs); err != nil {
					return fmt.Errorf("refresh outlook graph folder page %s/%s: %w", accountID, graphFolder.DisplayName, err)
				}
			} else if err := o.outlookRepository().RefreshFolderThreadState(persistCtx, folder.ID); err != nil {
				return fmt.Errorf("refresh incremental outlook graph folder %s/%s: %w", accountID, graphFolder.DisplayName, err)
			}
			if !full && o.imapScope == nil {
				if err := o.syncOutlookGraphAttachmentMetadata(ctx, token, idsByProvider, bodySources); err != nil {
					if box != "" {
						// Attachment reads use the direct Graph client. Honor
						// their cooldown before asking for another page.
						if retry := outlookDelegatedError(err); !OutlookMailboxRetryAt(retry).IsZero() {
							return retry
						}
					}
					if postPageErr == nil {
						postPageErr = err
					}
					if box == "" {
						log.Printf("outlook graph folder metadata side effect %s/%s: %v", accountID, graphFolder.DisplayName, err)
					}
				}
				if err := o.storeOutlookGraphBodies(ctx, accountID, idsByProvider, bodySources); err != nil {
					if postPageErr == nil {
						postPageErr = err
					}
					if box == "" {
						log.Printf("outlook graph folder body side effect %s/%s: %v", accountID, graphFolder.DisplayName, err)
					}
				}
			}
		}
		if full {
			fetched += len(response.Value)
		} else {
			fetched += len(upserts)
		}
		if len(response.Value) > 0 {
			o.publishEvent(Event{Type: EventSyncProgress, AccountID: accountID, FolderID: folder.ID, FolderRole: folder.Role, Current: fetched, Total: eventTotal, Payload: o.folderSyncProgressPayload(ctx, accountID, folderName, "graph", map[string]any{"total_estimated": totalEstimated})})
		}
		if folderStateDirty && len(upserts) == 0 {
			if err := o.outlookRepository().RefreshFolderThreadState(persistCtx, folder.ID); err != nil {
				return fmt.Errorf("refresh outlook graph folder removals %s/%s: %w", accountID, graphFolder.DisplayName, err)
			}
		}

		if strings.TrimSpace(response.NextLink) != "" {
			endpoint = strings.TrimSpace(response.NextLink)
			if err := validateDelta(endpoint); err != nil {
				return err
			}
			if full {
				if err := o.outlookRepository().UpdateProviderFolderPageCursor(persistCtx, folder.ID, endpoint, fetched, graphFolder.TotalItemCount, graphFolder.UnreadItemCount); err != nil {
					return err
				}
			}
			continue
		}
		if strings.TrimSpace(response.DeltaLink) != "" {
			deltaLink := strings.TrimSpace(response.DeltaLink)
			if err := validateDelta(deltaLink); err != nil {
				return err
			}
			if target.checkInbox != nil {
				if err := target.checkInbox(ctx); err != nil {
					return err
				}
			}
			if postPageErr != nil {
				if err := o.outlookRepository().RefreshFolderThreadState(persistCtx, folder.ID); err != nil {
					return fmt.Errorf("refresh folder after partial outlook graph sync %s/%s: %w", accountID, graphFolder.DisplayName, err)
				}
				return postPageErr
			}
			if !full {
				// A well-known lookup can omit either count. Only a completed
				// baseline plus every page of the delta can fill the gap.
				if target.firstPage != nil && (graphFolder.TotalItemCount < 0 || graphFolder.UnreadItemCount < 0) {
					var total, unread int
					if err := o.withSyncStore(persistCtx, func(db *storage.DB) error {
						return db.Read().QueryRowContext(persistCtx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE is_read=0)
							FROM message_folder_state WHERE folder_id=? AND is_deleted=0`, folder.ID).Scan(&total, &unread)
					}); err != nil {
						return err
					}
					if graphFolder.TotalItemCount < 0 {
						graphFolder.TotalItemCount = total
					}
					if graphFolder.UnreadItemCount < 0 {
						graphFolder.UnreadItemCount = unread
					}
				}
				if err := o.outlookRepository().UpdateProviderFolderSyncState(persistCtx, folder.ID, deltaLink, graphFolder.TotalItemCount, graphFolder.UnreadItemCount, false); err != nil {
					return err
				}
				return nil
			}
			if full && fullStartedFromBaseline {
				if _, err := o.outlookRepository().MarkProviderMessagesMissingFromFolder(persistCtx, accountID, folder.ID, seenProviderIDs); err != nil {
					return err
				}
			}
			if err := o.outlookRepository().RefreshFolderThreadState(persistCtx, folder.ID); err != nil {
				return fmt.Errorf("finalize outlook graph folder threads %s/%s: %w", accountID, graphFolder.DisplayName, err)
			}
			return o.outlookRepository().UpdateProviderFolderSyncState(persistCtx, folder.ID, deltaLink, graphFolder.TotalItemCount, graphFolder.UnreadItemCount, full)
		}
		if o.imapScope != nil || box != "" {
			return fmt.Errorf("Graph delta response has no continuation or completion link")
		}
		endpoint = ""
	}
	return nil
}

// outlookInboxChanged is the quick check run while the owner has Gofer open:
// it asks Graph for at most one Inbox change since the saved delta link and
// leaves the link as it is, so the next sync applies every change. Until the
// Inbox has a delta link the regular sync is still importing it, and the
// check reports nothing.
func (o *SyncOrchestrator) outlookInboxChanged(ctx context.Context, accountID, token string) (bool, error) {
	folders, err := o.outlookRepository().GetFoldersForAccount(ctx, accountID)
	if err != nil {
		return false, err
	}
	for _, folder := range folders {
		if folder.Role != "inbox" || outlookGraphFolderNeedsFullReconcile(folder) {
			continue
		}
		var response outlookGraphMessagesDeltaResponse
		err := o.outlookJSON(ctx, http.MethodGet, strings.TrimSpace(folder.SyncCursor), token, outlookGraphHeaders(1), nil, &response)
		if status, ok := providerAPIStatus(err); ok && status == http.StatusGone {
			// The link expired, and the sync starts the Inbox over.
			return true, nil
		}
		if err != nil {
			return false, err
		}
		return len(response.Value) > 0 || strings.TrimSpace(response.NextLink) != "", nil
	}
	return false, nil
}

func outlookGraphFolderNeedsFullReconcile(folder storage.FolderSyncInfo) bool {
	if strings.TrimSpace(folder.SyncCursor) == "" {
		return true
	}
	if outlookGraphDeltaNextLink(folder.SyncCursor) {
		return true
	}
	if !folder.LastFullSyncAt.Valid || folder.LastFullSyncAt.Time.IsZero() {
		return true
	}
	return false
}

func outlookGraphDeltaNextLink(cursor string) bool {
	cursor = strings.TrimSpace(cursor)
	if cursor == "" {
		return false
	}
	parsed, err := url.Parse(cursor)
	if err == nil {
		query := parsed.Query()
		if query.Get("$skiptoken") != "" || query.Get("skiptoken") != "" {
			return true
		}
	}
	lower := strings.ToLower(cursor)
	return strings.Contains(lower, "$skiptoken=") || strings.Contains(lower, "%24skiptoken=")
}

func outlookGraphMessageToProviderSync(accountID, folderID string, msg outlookGraphMessage, categoriesByName map[string]outlookCategory) storage.ProviderSyncMessage {
	from := msg.From.EmailAddress
	if strings.TrimSpace(from.Address) == "" {
		from = msg.Sender.EmailAddress
	}
	if strings.TrimSpace(from.Address) == "" {
		from = outlookGraphAddressHeaderValue(msg.InternetMessageHeaders, "From")
	}
	subject := strings.TrimSpace(msg.Subject)
	if subject == "" {
		subject = strings.TrimSpace(message.DecodeHeader(outlookGraphHeaderValue(msg.InternetMessageHeaders, "Subject")))
	}
	return storage.ProviderSyncMessage{
		AccountID:         accountID,
		FolderID:          folderID,
		ProviderMessageID: strings.TrimSpace(msg.ID),
		InternetMessageID: strings.TrimSpace(msg.InternetMessageID),
		ProviderThreadID:  strings.TrimSpace(msg.ConversationID),
		InReplyTo:         outlookGraphHeaderValue(msg.InternetMessageHeaders, "In-Reply-To"),
		References:        outlookGraphHeaderValue(msg.InternetMessageHeaders, "References"),
		ListID:            message.CleanListID(outlookGraphHeaderValue(msg.InternetMessageHeaders, "List-Id")),
		Subject:           subject,
		FromName:          strings.TrimSpace(from.Name),
		FromEmail:         strings.TrimSpace(from.Address),
		DateSent:          msg.SentDateTime,
		DateReceived:      msg.ReceivedDateTime,
		Snippet:           strings.TrimSpace(msg.BodyPreview),
		IsRead:            msg.IsRead,
		IsStarred:         strings.EqualFold(strings.TrimSpace(msg.Flag.FlagStatus), "flagged"),
		IsFlagged:         strings.EqualFold(strings.TrimSpace(msg.Flag.FlagStatus), "flagged"),
		IsDraft:           msg.IsDraft,
		HasAttachments:    msg.HasAttachments,
		Labels:            outlookCategoryLabelInputs(accountID, msg.Categories, categoriesByName),
		LabelsKnown:       true,
		LabelProvider:     storage.LabelProviderOutlook,
		ToRecipients:      outlookGraphRecipientsWithHeaderFallback(msg.ToRecipients, msg.InternetMessageHeaders, "To"),
		CCRecipients:      outlookGraphRecipientsWithHeaderFallback(msg.CCRecipients, msg.InternetMessageHeaders, "Cc"),
		BCCRecipients:     outlookGraphRecipientsWithHeaderFallback(msg.BCCRecipients, msg.InternetMessageHeaders, "Bcc"),

		// Exchange renames a message submitted over SMTP and keeps the
		// submitted Message-ID in this header.
		OriginalInternetMessageID: outlookGraphHeaderValue(msg.InternetMessageHeaders, "X-Microsoft-Original-Message-ID"),
	}
}

func fetchOutlookGraphMessageDetailIfNeeded(ctx context.Context, token string, msg outlookGraphMessage, includeBody bool) (outlookGraphMessage, bool, error) {
	return fetchOutlookGraphMessageDetailWithRequest(ctx, token, msg, includeBody, providerJSON, false)
}

func fetchOutlookGraphMessageDetailWithRequest(ctx context.Context, token string, msg outlookGraphMessage, includeBody bool, request graphJSONRequest, strictIdentity bool) (outlookGraphMessage, bool, error) {
	if !outlookGraphMessageNeedsDetailFetch(msg, includeBody) {
		return msg, true, nil
	}
	providerMessageID := strings.TrimSpace(msg.ID)
	if providerMessageID == "" {
		return msg, false, nil
	}
	var detail outlookGraphMessage
	err := request(ctx, http.MethodGet, outlookGraphMessageEndpoint(providerMessageID, includeBody), token, outlookGraphHeaders(0), nil, &detail)
	if err != nil {
		if status, ok := providerAPIStatus(err); ok && status == http.StatusNotFound {
			return msg, false, nil
		}
		return msg, false, err
	}
	box, _ := providers.GraphObject(providerMessageID)
	detail.ID = providers.GraphID(box, strings.TrimSpace(detail.ID))
	if strictIdentity && strings.TrimSpace(detail.ID) != providerMessageID {
		return msg, false, fmt.Errorf("Graph returned a different message identity")
	}
	if strings.TrimSpace(detail.ID) == "" {
		detail.ID = providerMessageID
	}
	return mergeOutlookGraphMessageDetail(msg, detail), true, nil
}

func outlookGraphMessageNeedsDetailFetch(msg outlookGraphMessage, includeBody bool) bool {
	if strings.TrimSpace(msg.InternetMessageID) == "" {
		return true
	}
	if strings.TrimSpace(msg.Subject) == "" && strings.TrimSpace(outlookGraphHeaderValue(msg.InternetMessageHeaders, "Subject")) == "" {
		return true
	}
	if strings.TrimSpace(msg.From.EmailAddress.Address) == "" &&
		strings.TrimSpace(msg.Sender.EmailAddress.Address) == "" &&
		strings.TrimSpace(outlookGraphHeaderValue(msg.InternetMessageHeaders, "From")) == "" {
		return true
	}
	if includeBody && msg.ReceivedDateTime.IsZero() {
		return true
	}
	if includeBody &&
		!msg.IsDraft &&
		len(msg.ToRecipients) == 0 &&
		len(msg.CCRecipients) == 0 &&
		len(msg.BCCRecipients) == 0 &&
		strings.TrimSpace(outlookGraphHeaderValue(msg.InternetMessageHeaders, "To")) == "" &&
		strings.TrimSpace(outlookGraphHeaderValue(msg.InternetMessageHeaders, "Cc")) == "" &&
		strings.TrimSpace(outlookGraphHeaderValue(msg.InternetMessageHeaders, "Bcc")) == "" {
		return true
	}
	return false
}

func mergeOutlookGraphMessageDetail(delta, detail outlookGraphMessage) outlookGraphMessage {
	if strings.TrimSpace(detail.ID) == "" {
		detail.ID = delta.ID
	}
	if strings.TrimSpace(detail.InternetMessageID) == "" {
		detail.InternetMessageID = delta.InternetMessageID
	}
	if strings.TrimSpace(detail.ConversationID) == "" {
		detail.ConversationID = delta.ConversationID
	}
	if strings.TrimSpace(detail.ParentFolderID) == "" {
		detail.ParentFolderID = delta.ParentFolderID
	}
	if strings.TrimSpace(detail.Subject) == "" {
		detail.Subject = delta.Subject
	}
	if strings.TrimSpace(detail.BodyPreview) == "" {
		detail.BodyPreview = delta.BodyPreview
	}
	if strings.TrimSpace(detail.Body.Content) == "" {
		detail.Body = delta.Body
	}
	if len(detail.Categories) == 0 {
		detail.Categories = delta.Categories
	}
	if strings.TrimSpace(detail.From.EmailAddress.Address) == "" {
		detail.From = delta.From
	}
	if strings.TrimSpace(detail.Sender.EmailAddress.Address) == "" {
		detail.Sender = delta.Sender
	}
	if len(detail.ToRecipients) == 0 {
		detail.ToRecipients = delta.ToRecipients
	}
	if len(detail.CCRecipients) == 0 {
		detail.CCRecipients = delta.CCRecipients
	}
	if len(detail.BCCRecipients) == 0 {
		detail.BCCRecipients = delta.BCCRecipients
	}
	if detail.ReceivedDateTime.IsZero() {
		detail.ReceivedDateTime = delta.ReceivedDateTime
	}
	if detail.SentDateTime.IsZero() {
		detail.SentDateTime = delta.SentDateTime
	}
	if len(detail.InternetMessageHeaders) == 0 {
		detail.InternetMessageHeaders = delta.InternetMessageHeaders
	}
	return detail
}

func (o *SyncOrchestrator) syncOutlookGraphAttachmentMetadata(ctx context.Context, token string, idsByProvider map[string]int64, messages []outlookGraphMessage) error {
	if o.db == nil {
		return nil
	}
	for _, msg := range messages {
		providerMessageID := strings.TrimSpace(msg.ID)
		localID := idsByProvider[providerMessageID]
		if providerMessageID == "" || localID == 0 {
			continue
		}
		if !msg.HasAttachments {
			if err := o.db.RemoveAttachedFiles(ctx, localID); err != nil {
				return fmt.Errorf("outlook graph attachment metadata clear message=%s local=%d: %w", providerMessageID, localID, err)
			}
			continue
		}
		rows, err := OutlookGraphAttachmentRows(ctx, token, providerMessageID)
		if err != nil {
			return fmt.Errorf("outlook graph attachment metadata message=%s local=%d: %w", providerMessageID, localID, err)
		}
		if err := o.db.ReplaceAttachmentsInternal(ctx, localID, rows); err != nil {
			return fmt.Errorf("outlook graph attachment metadata store message=%s local=%d: %w", providerMessageID, localID, err)
		}
	}
	return nil
}

// OutlookGraphAttachmentRows lists the attachments that Graph can address on
// this message. Missing or repeated IDs can't identify a download, even if
// the corresponding filenames differ.
func OutlookGraphAttachmentRows(ctx context.Context, token, providerMessageID string) ([]storage.AttachmentRow, error) {
	attachments, err := listOutlookGraphMessageAttachments(ctx, token, providerMessageID)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(attachments))
	for _, att := range attachments {
		counts[strings.TrimSpace(att.ID)]++
	}
	rows := make([]storage.AttachmentRow, 0, len(attachments))
	for _, att := range attachments {
		providerAttachmentID := strings.TrimSpace(att.ID)
		if providerAttachmentID == "" || counts[providerAttachmentID] != 1 {
			continue
		}
		filename := strings.TrimSpace(att.Name)
		if filename == "" {
			filename = providerAttachmentID
		}
		contentType := strings.TrimSpace(att.ContentType)
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		rows = append(rows, storage.AttachmentRow{
			Filename:         filename,
			ContentType:      contentType,
			SizeBytes:        att.Size,
			ContentID:        strings.Trim(strings.TrimSpace(att.ContentID), "<>"),
			Inline:           att.IsInline,
			StoragePath:      "",
			ProviderRemoteID: providerAttachmentID,
		})
	}
	return rows, nil
}

func listOutlookGraphMessageAttachments(ctx context.Context, token, providerMessageID string) ([]outlookGraphAttachment, error) {
	endpoint := outlookGraphMessageAttachmentsEndpoint(providerMessageID)
	var out []outlookGraphAttachment
	for endpoint != "" {
		var response outlookGraphAttachmentsResponse
		if err := providerJSON(ctx, http.MethodGet, endpoint, token, outlookGraphHeaders(0), nil, &response); err != nil {
			return nil, err
		}
		out = append(out, response.Value...)
		if response.NextLink != "" {
			if err := validateGraphContinuation(response.NextLink, endpoint); err != nil {
				return nil, err
			}
		}
		endpoint = strings.TrimSpace(response.NextLink)
	}
	if err := enrichOutlookGraphFileAttachmentContentIDs(ctx, token, providerMessageID, out); err != nil {
		return nil, err
	}
	return out, nil
}

func outlookGraphMessageAttachmentsEndpoint(providerMessageID string) string {
	values := url.Values{}
	values.Set("$select", "id,name,contentType,size,isInline")
	return outlookGraphBaseURL + providers.GraphMessagePath(providerMessageID) + "/attachments?" + values.Encode()
}

func enrichOutlookGraphFileAttachmentContentIDs(ctx context.Context, token, providerMessageID string, attachments []outlookGraphAttachment) error {
	for i := range attachments {
		if !attachments[i].IsInline || strings.TrimSpace(attachments[i].ContentID) != "" || !outlookGraphAttachmentMayHaveContentID(attachments[i]) {
			continue
		}
		var detail outlookGraphAttachment
		if err := providerJSON(ctx, http.MethodGet, outlookGraphAttachmentContentIDEndpoint(providerMessageID, attachments[i].ID), token, outlookGraphHeaders(0), nil, &detail); err != nil {
			if status, ok := providerAPIStatus(err); ok && (status == http.StatusBadRequest || status == http.StatusNotFound) {
				continue
			}
			return fmt.Errorf("outlook graph inline attachment content id message=%s attachment=%s: %w", providerMessageID, attachments[i].ID, err)
		}
		attachments[i].ContentID = strings.TrimSpace(detail.ContentID)
	}
	return nil
}

func outlookGraphAttachmentMayHaveContentID(att outlookGraphAttachment) bool {
	odataType := strings.Trim(strings.TrimSpace(att.ODataType), "#")
	return odataType == "" || strings.EqualFold(odataType, "microsoft.graph.fileAttachment")
}

func outlookGraphAttachmentContentIDEndpoint(providerMessageID, attachmentID string) string {
	values := url.Values{}
	values.Set("$select", "id,contentId")
	return outlookGraphBaseURL + providers.GraphMessagePath(providerMessageID) + "/attachments/" + url.PathEscape(attachmentID) + "?" + values.Encode()
}

func outlookGraphHeaderValue(headers []outlookGraphHeader, name string) string {
	for _, header := range headers {
		if strings.EqualFold(strings.TrimSpace(header.Name), name) {
			return strings.TrimSpace(header.Value)
		}
	}
	return ""
}

func outlookGraphAddressHeaderValue(headers []outlookGraphHeader, name string) outlookGraphEmailAddress {
	value := outlookGraphHeaderValue(headers, name)
	if value == "" {
		return outlookGraphEmailAddress{}
	}
	addresses, err := netmail.ParseAddressList(value)
	if err != nil || len(addresses) == 0 {
		return outlookGraphEmailAddress{}
	}
	return outlookGraphEmailAddress{
		Name:    strings.TrimSpace(message.DecodeHeader(addresses[0].Name)),
		Address: strings.TrimSpace(addresses[0].Address),
	}
}

func outlookGraphRecipients(recipients []outlookGraphRecipient) []storage.Recipient {
	out := make([]storage.Recipient, 0, len(recipients))
	for _, recipient := range recipients {
		email := strings.TrimSpace(recipient.EmailAddress.Address)
		if email == "" {
			continue
		}
		out = append(out, storage.Recipient{
			Name:  strings.TrimSpace(recipient.EmailAddress.Name),
			Email: email,
		})
	}
	return out
}

func outlookGraphRecipientsWithHeaderFallback(recipients []outlookGraphRecipient, headers []outlookGraphHeader, headerName string) []storage.Recipient {
	out := outlookGraphRecipients(recipients)
	if len(out) > 0 {
		return out
	}
	value := outlookGraphHeaderValue(headers, headerName)
	if value == "" {
		return out
	}
	addresses, err := netmail.ParseAddressList(value)
	if err != nil {
		return out
	}
	out = make([]storage.Recipient, 0, len(addresses))
	for _, address := range addresses {
		if strings.TrimSpace(address.Address) == "" {
			continue
		}
		out = append(out, storage.Recipient{
			Name:  strings.TrimSpace(message.DecodeHeader(address.Name)),
			Email: strings.TrimSpace(address.Address),
		})
	}
	return out
}

func (o *SyncOrchestrator) storeOutlookGraphBodies(ctx context.Context, accountID string, idsByProvider map[string]int64, messages []outlookGraphMessage) error {
	if o.blobStore == nil || o.db == nil {
		return nil
	}
	for _, msg := range messages {
		localID := idsByProvider[strings.TrimSpace(msg.ID)]
		if localID == 0 || strings.TrimSpace(msg.Body.Content) == "" || o.db.IsBodyFetchedInternal(ctx, localID) {
			continue
		}
		snippet := strings.TrimSpace(msg.BodyPreview)
		if snippet == "" {
			snippet = strings.TrimSpace(msg.Subject)
		}

		var textPath, htmlPath, originalHTMLPath string
		switch strings.ToLower(strings.TrimSpace(msg.Body.ContentType)) {
		case "html":
			htmlBody := []byte(msg.Body.Content)
			p, err := o.blobStore.StoreBodyOriginalHTML(ctx, accountID, localID, htmlBody)
			if err != nil {
				return fmt.Errorf("outlook graph body original html store message=%d: %w", localID, err)
			}
			originalHTMLPath = p
			sanitized := message.SanitizeHTML(htmlBody)
			sanitized = message.RewriteCIDReferences(sanitized, o.outlookGraphCIDURLMap(ctx, localID))
			p, err = o.blobStore.StoreBodyHTML(ctx, accountID, localID, sanitized)
			if err != nil {
				return fmt.Errorf("outlook graph body html store message=%d: %w", localID, err)
			}
			htmlPath = p
		default:
			text := strings.TrimSpace(msg.Body.Content)
			p, err := o.blobStore.StoreBodyText(ctx, accountID, localID, []byte(text))
			if err != nil {
				return fmt.Errorf("outlook graph body text store message=%d: %w", localID, err)
			}
			textPath = p
			if text != "" {
				wrapped := "<pre style=\"white-space:pre-wrap;word-wrap:break-word;font-family:inherit;margin:0;padding:8px\">" +
					template.HTMLEscapeString(text) + "</pre>"
				p, err := o.blobStore.StoreBodyHTML(ctx, accountID, localID, []byte(wrapped))
				if err != nil {
					return fmt.Errorf("outlook graph body html wrapper store message=%d: %w", localID, err)
				}
				htmlPath = p
			}
		}
		if textPath == "" && htmlPath == "" {
			continue
		}
		if originalHTMLPath != "" {
			if err := o.db.UpdateMessageOriginalHTMLPathInternal(ctx, localID, originalHTMLPath); err != nil {
				return fmt.Errorf("outlook graph body original html update message=%d: %w", localID, err)
			}
		}
		if err := o.db.UpdateMessageBodyInternal(ctx, localID, textPath, htmlPath, "", snippet, 0); err != nil {
			return fmt.Errorf("outlook graph body update message=%d: %w", localID, err)
		}
	}
	return nil
}

func (o *SyncOrchestrator) outlookGraphCIDURLMap(ctx context.Context, localID int64) map[string]string {
	cidToURL := map[string]string{}
	if o.db == nil || localID == 0 {
		return cidToURL
	}
	attachments, err := o.db.GetAttachmentsInternal(ctx, localID)
	if err != nil {
		return cidToURL
	}
	for _, attachment := range attachments {
		if attachment.Inline && strings.TrimSpace(attachment.ContentID) != "" {
			cidToURL[attachment.ContentID] = outlookInlineContentURL(localID, attachment.ContentID)
		}
	}
	return cidToURL
}

func outlookInlineContentURL(messageID int64, contentID string) string {
	return fmt.Sprintf("/api/inline-content/%d/%s", messageID, url.PathEscape(contentID))
}
