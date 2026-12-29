package imap

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/textproto"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type SyncResult struct {
	TotalFetched       int
	HighestUID         uint32
	UIDValidity        uint32
	UIDValidityChanged bool
	NumMessages        uint32
	// StaleUIDNext is true when the folder held a message at or above the
	// UIDNEXT that the server had just reported, so its STATUS can't be
	// trusted to show new mail. Mail arriving in the instant between the
	// SELECT and the FETCH looks the same, which is rare and only costs
	// the account a few more checks.
	StaleUIDNext bool
	// Gone are the UIDs FolderSyncOptions.Saved returned that the server no
	// longer has.
	Gone []uint32
}

// FolderSyncOptions controls a full mailbox sync. OnTotal is called after
// the server's UID SEARCH has produced the real mailbox size and before the
// first fetch starts. It is intentionally separate from the message-batch
// callback so callers do not have to infer totals from an empty batch.
//
// Saved, when set, is called with the folder's UIDVALIDITY before anything is
// listed. It returns the UIDs that are saved already, which are not fetched
// again. An error ends the sync.
type FolderSyncOptions struct {
	ChunkSize int
	OnTotal   func(total int)
	Saved     func(uidValidity uint32) ([]uint32, error)
}

type messageDateCandidates struct {
	headerDate   time.Time
	internalDate time.Time
}

func (c messageDateCandidates) resolve(fallback time.Time) (time.Time, bool) {
	if !c.headerDate.IsZero() {
		return c.headerDate.UTC(), false
	}
	if !c.internalDate.IsZero() {
		return c.internalDate.UTC(), false
	}
	if fallback.IsZero() {
		fallback = time.Now().UTC()
	}
	return fallback.UTC(), true
}

func finalizeSyncMessage(syncMsg *storage.SyncMessage, folderID string, dates messageDateCandidates, fallback time.Time) {
	syncMsg.DateSent, syncMsg.DateSentFallback = dates.resolve(fallback)
	if syncMsg.MessageID == "" {
		syncMsg.MessageID = fmt.Sprintf("<%s-%d@sync.gofer>", folderID, syncMsg.RemoteUID)
	}
	if syncMsg.Subject == "" {
		syncMsg.Subject = i18n.NoSubject
	}
	syncMsg.Snippet = truncate(syncMsg.Subject, 200)
}

// syncFetchOptions asks for what a message row needs. The subject, people,
// date and Message-ID come from the message's own header lines, not from
// ENVELOPE: some servers, such as QQ Mail's, put a header holding a quote
// into ENVELOPE without escaping it, and go-imap then drops the connection,
// so the folder could never finish syncing. Header lines come as a literal,
// which nothing inside them can break.
func syncFetchOptions() *imap.FetchOptions {
	return &imap.FetchOptions{
		UID:          true,
		Flags:        true,
		InternalDate: true,
		RFC822Size:   true,
		BodySection: []*imap.FetchItemBodySection{{
			Specifier: imap.PartSpecifierHeader,
			HeaderFields: []string{
				"Date", "Subject", "From", "To", "Cc", "Bcc",
				"Message-ID", message.OriginalMessageIDHeader, "In-Reply-To", "References", "List-Id",
			},
			Peek: true,
		}},
	}
}

// applySyncHeaders fills a synced message from the header lines fetched
// with syncFetchOptions.
func applySyncHeaders(syncMsg *storage.SyncMessage, dates *messageDateCandidates, raw []byte) {
	headers := message.ParseSyncHeaders(raw)
	syncMsg.Subject = headers.Subject
	syncMsg.MessageID = headers.MessageID
	syncMsg.OriginalMessageID = headers.OriginalMessageID
	syncMsg.InReplyTo = headers.InReplyTo
	syncMsg.References = headers.References
	syncMsg.ListID = headers.ListID
	syncMsg.FromName = headers.FromName
	syncMsg.FromEmail = headers.FromEmail
	syncMsg.ToRecipients = syncRecipients(headers.To)
	syncMsg.CCRecipients = syncRecipients(headers.CC)
	syncMsg.BCCRecipients = syncRecipients(headers.BCC)
	dates.headerDate = headers.Date
}

func syncRecipients(recipients []message.Recipient) []storage.Recipient {
	var out []storage.Recipient
	for _, recipient := range recipients {
		out = append(out, storage.Recipient{Name: recipient.Name, Email: recipient.Email})
	}
	return out
}

// SyncFolder downloads the mail of a folder that options.Saved doesn't list,
// and gives it to fn in batches, the newest batch first, so recent mail can be
// read while the rest of a large folder is still on its way.
func (c *Client) SyncFolder(ctx context.Context, folderID, remoteName string, options FolderSyncOptions, fn func([]storage.SyncMessage) error) (*SyncResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	chunkSize := options.ChunkSize
	if chunkSize <= 0 {
		return nil, fmt.Errorf("chunk size must be positive")
	}
	if c.closed {
		return nil, fmt.Errorf("client is closed")
	}

	selectData, err := c.client.Select(remoteName, nil).Wait()
	if err != nil {
		return nil, fmt.Errorf("select %s: %w", remoteName, err)
	}
	defer c.unselect()

	result := &SyncResult{
		UIDValidity: uint32(selectData.UIDValidity),
	}
	// Read before the server's list, so a message saved in the folder
	// meanwhile can't look like one the server removed.
	var saved []uint32
	if options.Saved != nil {
		if saved, err = options.Saved(result.UIDValidity); err != nil {
			return result, fmt.Errorf("saved messages of %s: %w", remoteName, err)
		}
	}

	if selectData.NumMessages == 0 {
		if options.OnTotal != nil {
			options.OnTotal(0)
		}
		result.Gone = saved
		return result, nil
	}

	uids, err := c.listAllUIDs(remoteName)
	if err != nil {
		return result, err
	}
	result.NumMessages = uint32(len(uids))
	if options.OnTotal != nil {
		options.OnTotal(len(uids))
	}
	uids, result.Gone, result.HighestUID = compareSaved(uids, saved)
	if len(uids) == 0 {
		return result, nil
	}

	fetchOpts := syncFetchOptions()

	writer := newBatchWriter(fn)
	defer writer.close()
	var allMsgs []storage.SyncMessage
	// The server lists UIDs from the lowest, and later mail has higher ones.
	for end := len(uids); end > 0; end -= chunkSize {
		start := max(end-chunkSize, 0)
		var uidSet imap.UIDSet
		uidSet.AddNum(uids[start:end]...)

		cmd := c.client.Fetch(uidSet, fetchOpts)

		for {
			msg := cmd.Next()
			if msg == nil {
				break
			}

			syncMsg := storage.SyncMessage{
				AccountID: c.accountID,
				FolderID:  folderID,
			}
			var dates messageDateCandidates

			for {
				item := msg.Next()
				if item == nil {
					break
				}
				switch item := item.(type) {
				case imapclient.FetchItemDataUID:
					syncMsg.RemoteUID = uint32(item.UID)
				case imapclient.FetchItemDataBodySection:
					body, err := io.ReadAll(item.Literal)
					if err == nil {
						applySyncHeaders(&syncMsg, &dates, body)
					}
				case imapclient.FetchItemDataFlags:
					syncMsg.KeywordSnapshot = keywordSnapshot(item.Flags)
					syncMsg.Labels = labelsFromFlags(item.Flags)
					syncMsg.LabelsKnown = true
					syncMsg.LabelProvider = storage.LabelProviderKeyword
					for _, flag := range item.Flags {
						switch flag {
						case imap.FlagSeen:
							syncMsg.IsRead = true
						case imap.FlagFlagged:
							syncMsg.IsStarred = true
						case imap.FlagDraft:
							syncMsg.IsDraft = true
						}
					}
				case imapclient.FetchItemDataRFC822Size:
					syncMsg.SizeBytes = item.Size
				case imapclient.FetchItemDataInternalDate:
					if !item.Time.IsZero() {
						dates.internalDate = item.Time
					}
				}
			}

			finalizeSyncMessage(&syncMsg, folderID, dates, time.Now().UTC())

			allMsgs = append(allMsgs, syncMsg)
			if syncMsg.RemoteUID > result.HighestUID {
				result.HighestUID = syncMsg.RemoteUID
			}
			result.TotalFetched++
		}

		if err := cmd.Close(); err != nil {
			return result, fmt.Errorf("fetch %s UID batch %d: %w", remoteName, (len(uids)-end)/chunkSize+1, err)
		}

		if len(allMsgs) >= chunkSize {
			if err := writer.send(allMsgs); err != nil {
				return result, fmt.Errorf("callback: %w", err)
			}
			allMsgs = nil
		}
	}

	if len(allMsgs) > 0 {
		if err := writer.send(allMsgs); err != nil {
			return result, fmt.Errorf("callback: %w", err)
		}
	}
	if err := writer.close(); err != nil {
		return result, fmt.Errorf("callback: %w", err)
	}
	return result, nil
}

// compareSaved splits what the server lists from what is saved: the UIDs still
// missing, the saved ones that are gone from the server, and the highest saved
// one that isn't.
func compareSaved(listed []imap.UID, saved []uint32) (missing []imap.UID, gone []uint32, highest uint32) {
	if len(saved) == 0 {
		return listed, nil, 0
	}
	onServer := make(map[uint32]bool, len(listed))
	for _, uid := range listed {
		onServer[uint32(uid)] = true
	}
	have := make(map[uint32]bool, len(saved))
	for _, uid := range saved {
		have[uid] = true
		if onServer[uid] {
			highest = max(highest, uid)
		} else {
			gone = append(gone, uid)
		}
	}
	for _, uid := range listed {
		if !have[uint32(uid)] {
			missing = append(missing, uid)
		}
	}
	return missing, gone, highest
}

func (c *Client) SyncFolderIncremental(ctx context.Context, folderID, remoteName string, highestUID, expectedUIDValidity uint32, fn func([]storage.SyncMessage) error) (*SyncResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return nil, fmt.Errorf("client is closed")
	}

	selectData, err := c.client.Select(remoteName, nil).Wait()
	if err != nil {
		return nil, fmt.Errorf("select %s: %w", remoteName, err)
	}
	defer c.unselect()

	result := &SyncResult{
		UIDValidity: uint32(selectData.UIDValidity),
		NumMessages: selectData.NumMessages,
	}
	if uidStateNeedsReset(expectedUIDValidity, result.UIDValidity, highestUID) {
		result.UIDValidityChanged = true
		return result, nil
	}
	result.HighestUID = highestUID

	// New mail is everything above the highest UID Gofer has, up to the
	// last message. UIDNEXT can't bound it: imap.139.com and imap.163.com
	// leave it out of the SELECT reply, and some servers keep reporting an
	// old one for a few minutes after mail arrives. "n:*" includes the last
	// message even when n is past it, but go-imap drops that reply as
	// outside the UID set. "*" means nothing in an empty folder, and some
	// servers refuse it there.
	uidNext := uint32(selectData.UIDNext)
	if selectData.NumMessages == 0 {
		return result, nil
	}
	uidSet := imap.UIDSet{{Start: imap.UID(highestUID + 1), Stop: 0}}

	fetchOpts := syncFetchOptions()

	cmd := c.client.Fetch(uidSet, fetchOpts)
	// However long the mailbox was away, new mail is saved in batches as
	// it arrives instead of being held and saved all at once.
	writer := newBatchWriter(fn)
	defer writer.close()
	defer cmd.Close()

	var msgs []storage.SyncMessage

	for {
		msg := cmd.Next()
		if msg == nil {
			break
		}

		syncMsg := storage.SyncMessage{
			AccountID: c.accountID,
			FolderID:  folderID,
		}
		var dates messageDateCandidates

		for {
			item := msg.Next()
			if item == nil {
				break
			}
			switch item := item.(type) {
			case imapclient.FetchItemDataUID:
				syncMsg.RemoteUID = uint32(item.UID)
			case imapclient.FetchItemDataBodySection:
				body, err := io.ReadAll(item.Literal)
				if err == nil {
					applySyncHeaders(&syncMsg, &dates, body)
				}
			case imapclient.FetchItemDataFlags:
				syncMsg.KeywordSnapshot = keywordSnapshot(item.Flags)
				syncMsg.Labels = labelsFromFlags(item.Flags)
				syncMsg.LabelsKnown = true
				syncMsg.LabelProvider = storage.LabelProviderKeyword
				for _, flag := range item.Flags {
					switch flag {
					case imap.FlagSeen:
						syncMsg.IsRead = true
					case imap.FlagFlagged:
						syncMsg.IsStarred = true
					case imap.FlagDraft:
						syncMsg.IsDraft = true
					}
				}
			case imapclient.FetchItemDataRFC822Size:
				syncMsg.SizeBytes = item.Size
			case imapclient.FetchItemDataInternalDate:
				if !item.Time.IsZero() {
					dates.internalDate = item.Time
				}
			}
		}

		if syncMsg.RemoteUID <= highestUID {
			continue // Some servers answer "n:*" with the last message.
		}
		finalizeSyncMessage(&syncMsg, folderID, dates, time.Now().UTC())

		msgs = append(msgs, syncMsg)
		if syncMsg.RemoteUID > result.HighestUID {
			result.HighestUID = syncMsg.RemoteUID
		}
		if uidNext > 0 && syncMsg.RemoteUID >= uidNext {
			result.StaleUIDNext = true
		}
		result.TotalFetched++
		if len(msgs) >= incrementalBatchSize {
			if err := writer.send(msgs); err != nil {
				return result, fmt.Errorf("callback: %w", err)
			}
			msgs = nil
		}
	}

	if err := cmd.Close(); err != nil {
		return result, fmt.Errorf("fetch incremental %s: %w", remoteName, err)
	}

	if len(msgs) > 0 {
		if err := writer.send(msgs); err != nil {
			return result, fmt.Errorf("callback: %w", err)
		}
	}
	if err := writer.close(); err != nil {
		return result, fmt.Errorf("callback: %w", err)
	}
	return result, nil
}

// incrementalBatchSize matches the batches of a first download.
const incrementalBatchSize = 500

// batchWriter saves fetched batches on a goroutine of its own, so the next
// batch downloads while the previous one is saved. It holds at most one batch
// waiting besides the one being saved, and stops saving at the first error.
type batchWriter struct {
	batches chan []storage.SyncMessage
	done    chan struct{}
	closed  bool
	err     error
}

func newBatchWriter(fn func([]storage.SyncMessage) error) *batchWriter {
	w := &batchWriter{batches: make(chan []storage.SyncMessage), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for batch := range w.batches {
			if err := fn(batch); err != nil {
				w.err = err
				return
			}
		}
	}()
	return w
}

// send hands a batch over, waiting while the previous one is still being
// saved. It returns the error that stopped saving, if any.
func (w *batchWriter) send(batch []storage.SyncMessage) error {
	select {
	case w.batches <- batch:
		return nil
	case <-w.done:
		return w.err
	}
}

// close waits until every batch handed over is saved and returns the first
// error. It may be called more than once.
func (w *batchWriter) close() error {
	if !w.closed {
		w.closed = true
		close(w.batches)
	}
	<-w.done
	return w.err
}

func uidValidityChanged(expected, current uint32) bool {
	return expected > 0 && current > 0 && expected != current
}

func uidStateNeedsReset(expected, current, highestUID uint32) bool {
	return uidValidityChanged(expected, current) || expected == 0 && current > 0 && highestUID > 0
}

// UIDSnapshot is a folder's UIDs at one moment. Messages added afterwards,
// including by Gofer itself, get UIDs of at least UIDNext, so the snapshot
// says nothing about them.
type UIDSnapshot struct {
	UIDs               []uint32
	UIDNext            uint32
	UIDValidity        uint32
	UIDValidityChanged bool
}

// FetchUIDSnapshot lists a folder's UIDs together with the UIDNEXT reported
// when it was selected.
func (c *Client) FetchUIDSnapshot(ctx context.Context, remoteName string, expectedUIDValidity uint32) (UIDSnapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return UIDSnapshot{}, fmt.Errorf("client is closed")
	}

	selectData, err := c.client.Select(remoteName, nil).Wait()
	if err != nil {
		return UIDSnapshot{}, fmt.Errorf("select %s: %w", remoteName, err)
	}
	defer c.unselect()
	snapshot := UIDSnapshot{UIDValidity: uint32(selectData.UIDValidity), UIDNext: uint32(selectData.UIDNext)}
	if uidValidityChanged(expectedUIDValidity, snapshot.UIDValidity) {
		snapshot.UIDValidityChanged = true
		return snapshot, nil
	}

	imapUIDs, err := c.listAllUIDs(remoteName)
	if err != nil {
		return snapshot, err
	}
	snapshot.UIDs = make([]uint32, len(imapUIDs))
	for i, uid := range imapUIDs {
		snapshot.UIDs[i] = uint32(uid)
	}
	return snapshot, nil
}

// ExpungedUIDs returns the local UIDs the snapshot shows were removed from the
// server: those it should list but does not. A UID is judged when it existed
// before the snapshot: below its UIDNEXT, or no higher than seenUID, the
// highest UID sync had seen before taking it. Other local UIDs, such as a draft
// revision Gofer just stored, were assigned afterwards and are left alone.
func (s UIDSnapshot) ExpungedUIDs(local map[uint32]int64, seenUID uint32) []uint32 {
	// The highest listed UID and seenUID cover servers that understate
	// UIDNEXT.
	limit := max(s.UIDNext, seenUID+1)
	listed := make(map[uint32]bool, len(s.UIDs))
	for _, uid := range s.UIDs {
		listed[uid] = true
		limit = max(limit, uid+1)
	}
	var expunged []uint32
	for uid := range local {
		if uid < limit && !listed[uid] {
			expunged = append(expunged, uid)
		}
	}
	return expunged
}

// listAllUIDs returns every UID in the selected mailbox. Some servers answer
// UID SEARCH ALL with an empty or partial result while the mailbox holds
// messages, so a result that disagrees with the latest EXISTS count falls back
// to fetching every UID.
func (c *Client) listAllUIDs(remoteName string) ([]imap.UID, error) {
	searchData, err := c.client.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
	if err != nil {
		return nil, fmt.Errorf("uid search %s: %w", remoteName, err)
	}
	uids := searchData.AllUIDs()
	if mailbox := c.client.Mailbox(); mailbox == nil || uint32(len(uids)) == mailbox.NumMessages {
		return uids, nil
	}

	cmd := c.client.Fetch(imap.UIDSet{{Start: 1, Stop: 0}}, &imap.FetchOptions{UID: true})
	uids = uids[:0]
	for {
		msg := cmd.Next()
		if msg == nil {
			break
		}
		for {
			item := msg.Next()
			if item == nil {
				break
			}
			if data, ok := item.(imapclient.FetchItemDataUID); ok {
				uids = append(uids, data.UID)
			}
		}
	}
	if err := cmd.Close(); err != nil {
		return nil, fmt.Errorf("uid fetch %s: %w", remoteName, err)
	}
	slices.Sort(uids)
	return uids, nil
}

func (c *Client) FindUIDByMessageID(ctx context.Context, remoteName, messageID string) (uint32, error) {
	uid, _, err := c.FindUIDByMessageIDWithValidity(ctx, remoteName, messageID)
	return uid, err
}

func (c *Client) FindUIDByMessageIDWithValidity(ctx context.Context, remoteName, messageID string) (uint32, uint32, error) {
	return c.FindUIDByHeaderWithValidity(ctx, remoteName, "Message-ID", messageID)
}

// FindUniqueUIDByMessageIDWithValidity refuses an ambiguous header match before
// a caller mutates mail whose cached UID/epoch is unavailable.
func (c *Client) FindUniqueUIDByMessageIDWithValidity(ctx context.Context, remoteName, messageID string) (uint32, uint32, error) {
	return c.findUIDByHeaderWithValidity(ctx, remoteName, "Message-ID", messageID, true)
}

func (c *Client) FindUIDByHeaderWithValidity(ctx context.Context, remoteName, headerName, headerValue string) (uint32, uint32, error) {
	return c.findUIDByHeaderWithValidity(ctx, remoteName, headerName, headerValue, false)
}

func (c *Client) findUIDByHeaderWithValidity(ctx context.Context, remoteName, headerName, headerValue string, unique bool) (uint32, uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	headerName = strings.TrimSpace(headerName)
	headerValue = strings.TrimSpace(headerValue)
	if headerName == "" || headerValue == "" {
		return 0, 0, nil
	}
	if c.closed {
		return 0, 0, fmt.Errorf("client is closed")
	}

	selectData, err := c.client.Select(remoteName, nil).Wait()
	if err != nil {
		return 0, 0, fmt.Errorf("select %s: %w", remoteName, err)
	}
	defer c.unselect()
	uidValidity := uint32(selectData.UIDValidity)

	searchCmd := c.client.UIDSearch(&imap.SearchCriteria{
		Header: []imap.SearchCriteriaHeaderField{{
			Key:   headerName,
			Value: headerValue,
		}},
	}, nil)
	var uids []imap.UID
	searchData, err := searchCmd.Wait()
	if err == nil {
		uids = searchData.AllUIDs()
	} else if !isIMAPCommandRejection(err) {
		return 0, uidValidity, fmt.Errorf("uid search %s %s %s: %w", remoteName, headerName, headerValue, err)
	}
	// Yahoo can refuse SEARCH HEADER. QQ Mail accepts it but returns
	// no matches for Message-ID, even for a copy it just saved.
	if err != nil || (len(uids) == 0 && strings.EqualFold(headerName, "Message-ID")) {
		uids, err = c.findUIDsByHeaderFetchLocked(selectData.NumMessages, headerName, headerValue)
		if err != nil {
			return 0, uidValidity, fmt.Errorf("find %s %s %s: %w", remoteName, headerName, headerValue, err)
		}
	}

	if unique && len(uids) > 1 {
		return 0, uidValidity, fmt.Errorf("ambiguous IMAP %s match in %s", headerName, remoteName)
	}
	if len(uids) == 0 {
		return 0, uidValidity, nil
	}
	return uint32(uids[0]), uidValidity, nil
}

// headerFetchWindow bounds the header read after a refused or empty search.
// Callers look for a message they appended themselves, which sits
// among the newest in the folder.
const headerFetchWindow = 200

// findUIDsByHeaderFetchLocked matches like SEARCH HEADER, a case-insensitive
// substring of the field, over the newest messages of the selected folder.
func (c *Client) findUIDsByHeaderFetchLocked(numMessages uint32, headerName, headerValue string) ([]imap.UID, error) {
	if numMessages == 0 {
		return nil, nil
	}
	first := uint32(1)
	if numMessages > headerFetchWindow {
		first = numMessages - headerFetchWindow + 1
	}
	fields := []string{headerName}
	var submittedID string
	if strings.EqualFold(headerName, "Message-ID") {
		submittedID = message.NormalizeMessageID(headerValue)
		fields = append(fields, message.OriginalMessageIDHeader)
	}
	var seqSet imap.SeqSet
	seqSet.AddRange(first, numMessages)
	cmd := c.client.Fetch(seqSet, &imap.FetchOptions{
		UID: true,
		BodySection: []*imap.FetchItemBodySection{{
			Specifier:    imap.PartSpecifierHeader,
			HeaderFields: fields,
			Peek:         true,
		}},
	})
	want := strings.ToLower(headerValue)
	var uids []imap.UID
	for {
		msg := cmd.Next()
		if msg == nil {
			break
		}
		var uid imap.UID
		matched := false
		for {
			item := msg.Next()
			if item == nil {
				break
			}
			switch item := item.(type) {
			case imapclient.FetchItemDataUID:
				uid = item.UID
			case imapclient.FetchItemDataBodySection:
				body, err := io.ReadAll(item.Literal)
				if err != nil {
					continue
				}
				header, _ := textproto.NewReader(bufio.NewReader(bytes.NewReader(append(body, '\r', '\n')))).ReadMIMEHeader()
				if submittedID != "" && strings.EqualFold(message.NormalizeMessageID(header.Get(message.OriginalMessageIDHeader)), submittedID) {
					matched = true
				}
				for _, value := range header.Values(headerName) {
					if strings.Contains(strings.ToLower(value), want) {
						matched = true
					}
				}
			}
		}
		if matched && uid != 0 {
			uids = append(uids, uid)
		}
	}
	if err := cmd.Close(); err != nil {
		return nil, err
	}
	slices.Sort(uids)
	return uids, nil
}

type FlagUpdate struct {
	UID             uint32
	IsRead          bool
	IsStarred       bool
	Labels          []storage.LabelInput
	KeywordSnapshot []string
}

type FlagSyncResult struct {
	Updates            []FlagUpdate
	UIDValidity        uint32
	UIDValidityChanged bool
	HighestModSeq      uint64
	CheckpointValid    bool
	UsedCondStore      bool
}

func (c *Client) FetchFlags(ctx context.Context, remoteName string, uids []uint32, expectedUIDValidity uint32) ([]FlagUpdate, uint32, bool, error) {
	result, err := c.FetchFlagChanges(ctx, remoteName, uids, expectedUIDValidity, 0)
	return result.Updates, result.UIDValidity, result.UIDValidityChanged, err
}

func (c *Client) FetchFlagChanges(ctx context.Context, remoteName string, uids []uint32, expectedUIDValidity uint32, highestModSeq uint64) (FlagSyncResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return FlagSyncResult{}, err
	}
	if c.closed {
		return FlagSyncResult{}, fmt.Errorf("client is closed")
	}

	if len(uids) == 0 {
		return FlagSyncResult{UIDValidity: expectedUIDValidity}, nil
	}

	useCondStore := false
	if caps := c.client.Caps(); caps != nil {
		useCondStore = caps.Has(imap.CapCondStore)
	}
	var selectOptions *imap.SelectOptions
	if useCondStore {
		selectOptions = &imap.SelectOptions{CondStore: true}
	}
	selectData, err := c.client.Select(remoteName, selectOptions).Wait()
	if err != nil && useCondStore && isIMAPCommandRejection(err) {
		useCondStore = false
		selectData, err = c.client.Select(remoteName, nil).Wait()
	}
	if err != nil {
		return FlagSyncResult{}, fmt.Errorf("select %s: %w", remoteName, err)
	}
	defer c.unselect()
	currentUIDValidity := uint32(selectData.UIDValidity)
	if uidValidityChanged(expectedUIDValidity, currentUIDValidity) {
		return FlagSyncResult{UIDValidity: currentUIDValidity, UIDValidityChanged: true}, nil
	}

	checkpointValid := useCondStore && currentUIDValidity > 0 && selectData.HighestModSeq > 0 && selectData.HighestModSeq <= math.MaxInt64
	changedSince := uint64(0)
	if checkpointValid && highestModSeq > 0 && highestModSeq <= selectData.HighestModSeq {
		changedSince = highestModSeq
	}
	updates, err := c.fetchFlagUpdatesLocked(remoteName, uids, changedSince, checkpointValid)
	if err != nil && checkpointValid && isIMAPCommandRejection(err) {
		updates, err = c.fetchFlagUpdatesLocked(remoteName, uids, 0, false)
		checkpointValid = false
		useCondStore = false
	}
	if err != nil {
		return FlagSyncResult{UIDValidity: currentUIDValidity}, err
	}
	result := FlagSyncResult{
		Updates:         updates,
		UIDValidity:     currentUIDValidity,
		CheckpointValid: checkpointValid,
		UsedCondStore:   useCondStore && changedSince > 0,
	}
	if checkpointValid {
		result.HighestModSeq = selectData.HighestModSeq
	}
	return result, nil
}

func isIMAPCommandRejection(err error) bool {
	var statusErr *imap.Error
	return errors.As(err, &statusErr) && (statusErr.Type == imap.StatusResponseTypeBad || statusErr.Type == imap.StatusResponseTypeNo)
}

func (c *Client) fetchFlagUpdatesLocked(remoteName string, uids []uint32, changedSince uint64, includeModSeq bool) ([]FlagUpdate, error) {
	if changedSince > 0 {
		// Only messages changed since the checkpoint come back, so one
		// command over the whole folder replaces listing every local UID.
		var all imap.UIDSet
		all.AddRange(1, 0)
		return c.fetchFlagSetLocked(remoteName, all, changedSince, includeModSeq)
	}
	var allUpdates []FlagUpdate
	const chunkSize = 500
	for i := 0; i < len(uids); i += chunkSize {
		end := min(i+chunkSize, len(uids))
		var uidSet imap.UIDSet
		for _, uid := range uids[i:end] {
			uidSet.AddNum(imap.UID(uid))
		}
		updates, err := c.fetchFlagSetLocked(remoteName, uidSet, 0, includeModSeq)
		if err != nil {
			return nil, err
		}
		allUpdates = append(allUpdates, updates...)
	}
	return allUpdates, nil
}

func (c *Client) fetchFlagSetLocked(remoteName string, uidSet imap.UIDSet, changedSince uint64, includeModSeq bool) ([]FlagUpdate, error) {
	var updates []FlagUpdate
	fetchOpts := &imap.FetchOptions{UID: true, Flags: true, ModSeq: includeModSeq, ChangedSince: changedSince}
	cmd := c.client.Fetch(uidSet, fetchOpts)
	for {
		msg := cmd.Next()
		if msg == nil {
			break
		}

		var update FlagUpdate
		for {
			item := msg.Next()
			if item == nil {
				break
			}
			switch item := item.(type) {
			case imapclient.FetchItemDataUID:
				update.UID = uint32(item.UID)
			case imapclient.FetchItemDataFlags:
				update.KeywordSnapshot = keywordSnapshot(item.Flags)
				update.Labels = labelsFromFlags(item.Flags)
				for _, flag := range item.Flags {
					switch flag {
					case imap.FlagSeen:
						update.IsRead = true
					case imap.FlagFlagged:
						update.IsStarred = true
					}
				}
			}
		}

		if update.UID > 0 && update.KeywordSnapshot != nil {
			updates = append(updates, update)
		}
	}
	if err := cmd.Close(); err != nil {
		return nil, fmt.Errorf("fetch flags %s: %w", remoteName, err)
	}
	return updates, nil
}

func keywordSnapshot(flags []imap.Flag) []string {
	snapshot := make([]string, 0, len(flags))
	for _, flag := range flags {
		snapshot = append(snapshot, string(flag))
	}
	return snapshot
}

func labelsFromFlags(flags []imap.Flag) []storage.LabelInput {
	labels := make([]storage.LabelInput, 0, len(flags))
	seen := map[string]bool{}
	for _, flag := range flags {
		label, ok := labelInputFromFlag(flag)
		if !ok {
			continue
		}
		key := strings.ToLower(label.ProviderID)
		if seen[key] {
			continue
		}
		seen[key] = true
		labels = append(labels, label)
	}
	return labels
}

func labelInputFromFlag(flag imap.Flag) (storage.LabelInput, bool) {
	name := strings.TrimSpace(string(flag))
	if name == "" || keywords.IsStatus(name) {
		return storage.LabelInput{}, false
	}
	return storage.LabelInput{
		Name:         name,
		ProviderID:   name,
		ProviderType: storage.LabelProviderKeyword,
	}, true
}

func truncate(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}
