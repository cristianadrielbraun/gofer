package handler

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

type mcpMessagesIn struct {
	MessageIDs []string `json:"message_ids" jsonschema:"message IDs from list_messages or search_messages"`
	Thread     bool     `json:"thread,omitempty" jsonschema:"act on each message's whole conversation"`
}

type mcpMarkIn struct {
	mcpMessagesIn
	Read    *bool `json:"read,omitempty" jsonschema:"true to mark read, false to mark unread"`
	Starred *bool `json:"starred,omitempty" jsonschema:"true to star, false to unstar"`
}

type mcpMoveIn struct {
	mcpMessagesIn
	FolderID string `json:"folder_id" jsonschema:"the folder to move to (list_folders), or inbox, archive, spam or trash for that folder of each message's account"`
}

type mcpDeleteForGoodIn struct {
	Messages []mcpNamedMessage `json:"messages" jsonschema:"the messages to delete for good"`
	Confirm  bool              `json:"confirm,omitempty" jsonschema:"must be true, once the user agreed: it cannot be undone"`
}

// mcpNamedMessage names a message by its subject as well as its ID, which
// tells a person asked to approve the call nothing.
type mcpNamedMessage struct {
	MessageID string `json:"message_id" jsonschema:"a message ID from list_messages or search_messages"`
	Subject   string `json:"subject" jsonschema:"that message's subject, as list_messages, search_messages or read_message shows it"`
}

// mcpMessageFolder is a folder that has a message.
type mcpMessageFolder struct {
	MessageID     string `json:"message_id"`
	FolderID      string `json:"folder_id"`
	Folder        string `json:"folder"`
	SharedMailbox string `json:"shared_mailbox,omitempty"`
}

type mcpSpamIn struct {
	mcpMessagesIn
	NotSpam bool `json:"not_spam,omitempty" jsonschema:"true to move out of Spam back to the inbox"`
}

type mcpTagIn struct {
	mcpMessagesIn
	Tag    string `json:"tag" jsonschema:"the tag (label) name"`
	Remove bool   `json:"remove,omitempty"`
}

type mcpArchiveIn struct {
	mcpMessagesIn
	Unarchive bool `json:"unarchive,omitempty" jsonschema:"true to move archived messages back to the inbox"`
}

type mcpChangeOut struct {
	Result map[string]any `json:"result" jsonschema:"what Gofer reports, such as how many were changed"`
}

type mcpAttachmentIn struct {
	Filename      string `json:"filename"`
	ContentType   string `json:"content_type,omitempty"`
	ContentBase64 string `json:"content_base64" jsonschema:"the file, base64-encoded"`
}

type mcpComposeIn struct {
	AccountID   string            `json:"account_id,omitempty" jsonschema:"the account to send from; by default the one with the From address, or the first in your account order. Needed to send as an address of no account or identity"`
	From        string            `json:"from,omitempty" jsonschema:"the From address: the account's own, one of its identities (list_accounts), or another the server allows. send_message needs it when there is more than one address to send from; a draft doesn't"`
	FromName    string            `json:"from_name,omitempty" jsonschema:"the From name, for an address that is not an identity"`
	To          []string          `json:"to,omitempty" jsonschema:"addresses, each 'Name <a@b.c>' or 'a@b.c'"`
	CC          []string          `json:"cc,omitempty"`
	BCC         []string          `json:"bcc,omitempty"`
	Subject     string            `json:"subject,omitempty"`
	Body        string            `json:"body,omitempty" jsonschema:"the message as plain text"`
	HTMLBody    string            `json:"html_body,omitempty" jsonschema:"the message as HTML, instead of or besides body"`
	Attachments []mcpAttachmentIn `json:"attachments,omitempty"`
	// Set by the tools that answer or pass on a message.
	DraftID string `json:"draft_id,omitempty" jsonschema:"a draft's ID from save_draft: the message given here is sent or saved in its place, with only the attachments given here"`
}

type mcpSendIn struct {
	mcpComposeIn
	SendAt string `json:"send_at,omitempty" jsonschema:"send later, at this RFC 3339 time, instead of now; Gofer schedules on five-minute steps, so the minutes are a multiple of 5 and the seconds 0"`
}

type mcpReplyIn struct {
	MessageID   string            `json:"message_id" jsonschema:"the message to answer"`
	ReplyAll    bool              `json:"reply_all,omitempty" jsonschema:"answer every recipient, not only the sender"`
	Recipients  []string          `json:"recipients" jsonschema:"the addresses this reply goes to, as read_message shows them, besides those added in cc; the reply is refused if they differ from the ones Gofer works out"`
	Body        string            `json:"body,omitempty" jsonschema:"the reply as plain text; the original is quoted below it"`
	HTMLBody    string            `json:"html_body,omitempty"`
	From        string            `json:"from,omitempty" jsonschema:"the address to send from; needed when there is more than one address to send from, in any account, unless draft_only is set. Without it nothing is sent, and the refusal gives the address Gofer would use: the one the message was sent to, or the shared mailbox it is in"`
	CC          []string          `json:"cc,omitempty" jsonschema:"more recipients in Cc"`
	Attachments []mcpAttachmentIn `json:"attachments,omitempty"`
	NoQuote     bool              `json:"no_quote,omitempty" jsonschema:"leave the original out of the reply"`
	DraftOnly   bool              `json:"draft_only,omitempty" jsonschema:"save the reply as a draft instead of sending it"`
}

type mcpForwardIn struct {
	MessageID          string            `json:"message_id" jsonschema:"the message to pass on"`
	To                 []string          `json:"to"`
	CC                 []string          `json:"cc,omitempty"`
	Body               string            `json:"body,omitempty" jsonschema:"a note above the forwarded message"`
	From               string            `json:"from,omitempty" jsonschema:"the address to send from; needed when there is more than one address to send from, in any account, unless draft_only is set. Without it nothing is sent, and the refusal gives the address Gofer would use: the one the message was sent to, or the shared mailbox it is in"`
	WithoutAttachments bool              `json:"without_attachments,omitempty" jsonschema:"leave out the original's attachments"`
	Attachments        []mcpAttachmentIn `json:"attachments,omitempty"`
	DraftOnly          bool              `json:"draft_only,omitempty"`
}

type mcpSendOut struct {
	Status  string `json:"status" jsonschema:"sending, scheduled or saved"`
	SendID  string `json:"send_id,omitempty" jsonschema:"for get_send_status"`
	DraftID string `json:"draft_id,omitempty"`
	From    string `json:"from"`
	To      string `json:"to,omitempty"`
	Subject string `json:"subject"`
}

type mcpDiscardDraftIn struct {
	AccountID string `json:"account_id"`
	DraftID   string `json:"draft_id"`
}

type mcpSendStatusIn struct {
	SendID string `json:"send_id"`
	Cancel bool   `json:"cancel,omitempty" jsonschema:"stop a message still waiting to be sent, such as a scheduled one"`
}

// mcpMostMessages is how many messages one call may change.
const mcpMostMessages = 200

var errMCPTooManyMessages = fmt.Errorf("at most %d messages at a time", mcpMostMessages)

func mcpTargets(in mcpMessagesIn) ([]messageBulkTarget, error) {
	if len(in.MessageIDs) == 0 {
		return nil, errors.New("message_ids is required")
	}
	if len(in.MessageIDs) > mcpMostMessages {
		return nil, errMCPTooManyMessages
	}
	targets := make([]messageBulkTarget, 0, len(in.MessageIDs))
	for _, id := range in.MessageIDs {
		if id = strings.TrimSpace(id); id != "" {
			targets = append(targets, messageBulkTarget{ID: id, Thread: in.Thread})
		}
	}
	return targets, nil
}

// mcpMessageCopies lists the folders that show a message, of the mailboxes
// the caller may reach. A message in none is an error that doesn't say whether
// it is somewhere else.
func mcpMessageCopies(ctx context.Context, db *storage.DB, userID, messageID string) (int64, []storage.MessageCopy, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(messageID), 10, 64)
	if err != nil || id <= 0 {
		return 0, nil, fmt.Errorf("%q is not a message ID", messageID)
	}
	copies, err := mcpReachableCopies(ctx, db, userID, id)
	if err == nil && len(copies) == 0 {
		err = fmt.Errorf("no message with the ID %d", id)
		if mcpPolicy(ctx).Limited() {
			err = errMCPNotInMailboxes("message")
		}
	}
	return id, copies, err
}

func mcpReachableCopies(ctx context.Context, db *storage.DB, userID string, id int64) ([]storage.MessageCopy, error) {
	copies, err := db.MessageCopiesForUser(ctx, id, userID)
	return slices.DeleteFunc(copies, func(c storage.MessageCopy) bool {
		return !mcpPolicy(ctx).AllowsFolder(c.AccountID, c.SharedMailbox)
	}), err
}

func mcpInTrash(c storage.MessageCopy) bool { return c.FolderRole == "trash" }

// mcpHasTrash reports whether the mailbox a copy is in has a Trash.
func mcpHasTrash(ctx context.Context, db *storage.DB, c storage.MessageCopy) (bool, error) {
	folderID, _, err := db.FolderIDByRoleNear(ctx, c.AccountID, c.FolderID, "trash")
	var missing *storage.SharedFolderMissingError
	if errors.As(err, &missing) {
		return false, nil
	}
	return folderID != "", err
}

// mcpTrashTargets finds what delete_messages moves: of each message the copy
// in the account's own mailbox, or else in a shared one. It refuses them all
// when that mailbox's Trash has one already, or when it has no Trash.
func (h *Handler) mcpTrashTargets(ctx context.Context, userID string, in mcpMessagesIn) ([]messageBulkTarget, error) {
	var targets []messageBulkTarget
	var inTrash, noTrash []string
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		for _, messageID := range in.MessageIDs {
			id, copies, err := mcpMessageCopies(ctx, db, userID, messageID)
			if err != nil {
				return err
			}
			from, target := copies[0], messageBulkTarget{ID: strconv.FormatInt(id, 10), Thread: in.Thread, FolderID: copies[0].FolderID}
			hasTrash, err := mcpHasTrash(ctx, db, from)
			if err != nil {
				return err
			}
			switch {
			case slices.ContainsFunc(copies, func(c storage.MessageCopy) bool { return mcpInTrash(c) && c.SharedMailbox == from.SharedMailbox }):
				inTrash = append(inTrash, target.ID)
			case !hasTrash:
				noTrash = append(noTrash, target.ID)
			default:
				targets = append(targets, target)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var why []string
	if len(inTrash) > 0 {
		why = append(why, "already in Trash: "+strings.Join(inTrash, ", "))
	}
	if len(noTrash) > 0 {
		why = append(why, "in a mailbox that has no Trash: "+strings.Join(noTrash, ", "))
	}
	if len(why) > 0 {
		return nil, fmt.Errorf("nothing was moved: leave out the messages below, or if the user wants them gone for good, use delete_messages_for_good. Messages %s", strings.Join(why, "; "))
	}
	return targets, nil
}

// mcpForGoodTargets finds what delete_messages_for_good deletes: of each
// message the copy in Trash, or one in a mailbox that has no Trash. It refuses
// them all when one has another subject, could go to Trash, or would take the
// message from another folder too.
func (h *Handler) mcpForGoodTargets(ctx context.Context, userID string, messages []mcpNamedMessage) ([]messageBulkTarget, error) {
	var targets []messageBulkTarget
	var misnamed, notInTrash, severalFolders, syncing []string
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		for _, message := range messages {
			id, copies, err := mcpMessageCopies(ctx, db, userID, message.MessageID)
			if err != nil {
				return err
			}
			from, target := copies[0], messageBulkTarget{ID: strconv.FormatInt(id, 10)}
			if mcpShownSubject(message.Subject) != mcpShownSubject(from.Subject) {
				misnamed = append(misnamed, target.ID)
				continue
			}
			if i := slices.IndexFunc(copies, mcpInTrash); i >= 0 {
				from = copies[i]
			} else if hasTrash, err := mcpHasTrash(ctx, db, from); err != nil {
				return err
			} else if hasTrash {
				notInTrash = append(notInTrash, target.ID)
				continue
			}
			if from.OneEmail {
				folders := []string{from.FolderName}
				for _, c := range copies {
					if c.CopyID == from.CopyID && c.FolderID != from.FolderID {
						folders = append(folders, c.FolderName)
					}
				}
				severalFolders = append(severalFolders, target.ID+" ("+strings.Join(folders, ", ")+")")
				continue
			}
			if from.Unsynced {
				syncing = append(syncing, target.ID)
				continue
			}
			target.FolderID = from.FolderID
			targets = append(targets, target)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(misnamed) > 0 {
		// The right subject isn't given: a token may organize mail without
		// being allowed to read it.
		return nil, fmt.Errorf("nothing was deleted: the subject given isn't the message's own. Look it up again for messages %s", strings.Join(misnamed, ", "))
	}
	if len(notInTrash) > 0 {
		return nil, fmt.Errorf("nothing was deleted: use delete_messages, which moves mail to Trash, for the messages not in Trash: %s", strings.Join(notInTrash, ", "))
	}
	if len(severalFolders) > 0 {
		return nil, fmt.Errorf("nothing was deleted: on this mail server each of these messages is one email in several folders, and deleting it for good would take it from all of them. If the user wants that, they can first open each of its other folders in Gofer and move it from there to the first folder named here, then call again. Messages %s", strings.Join(severalFolders, "; "))
	}
	if len(syncing) > 0 {
		return nil, fmt.Errorf("nothing was deleted: try again in a moment, as these messages are still being synced: %s", strings.Join(syncing, ", "))
	}
	return targets, nil
}

// mcpShownSubject is a subject on one line, as clients show it. Some
// providers' mail without one is saved with i18n.NoSubject, some with nothing.
func mcpShownSubject(subject string) string {
	if subject = strings.Join(strings.Fields(subject), " "); subject != "" {
		return subject
	}
	return i18n.NoSubject
}

// mcpStillIn lists the folders that have the messages of targets.
func (h *Handler) mcpStillIn(ctx context.Context, userID string, targets []messageBulkTarget) ([]mcpMessageFolder, error) {
	var folders []mcpMessageFolder
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		for _, target := range messageBulkTargets(messageBulkRequest{Targets: targets}) {
			id, err := strconv.ParseInt(target.ID, 10, 64)
			if err != nil {
				return err
			}
			copies, err := mcpReachableCopies(ctx, db, userID, id)
			if err != nil {
				return err
			}
			for _, c := range copies {
				folders = append(folders, mcpMessageFolder{MessageID: target.ID, FolderID: c.FolderID, Folder: c.FolderName, SharedMailbox: c.SharedMailbox})
			}
		}
		return nil
	})
	return folders, err
}

// mcpDelete runs the delete action on messages found in the folders targets
// name: all of them, or none when one has left its folder since.
func (h *Handler) mcpDelete(ctx context.Context, targets []messageBulkTarget, forGood bool) (mcpChangeOut, error) {
	return h.mcpChange(ctx, "/api/messages/delete", messageBulkRequest{Targets: targets, ForGood: forGood, AllOrNone: true})
}

// mcpChange runs one of the message actions of the web app's selection bar.
func (h *Handler) mcpChange(ctx context.Context, path string, payload messageBulkRequest) (mcpChangeOut, error) {
	resp, err := h.mcpInvoke(ctx, mcpRequest{Path: path, JSON: payload})
	if err != nil {
		return mcpChangeOut{}, err
	}
	if err := resp.Err(); err != nil {
		return mcpChangeOut{}, err
	}
	out := mcpChangeOut{Result: map[string]any{}}
	_ = resp.Decode(&out.Result)
	return out, nil
}

func (h *Handler) addMCPMailWriteTools(server *mcp.Server) {
	organize := &mcp.ToolAnnotations{OpenWorldHint: boolPtr(false), DestructiveHint: boolPtr(false), IdempotentHint: true}
	destructive := &mcp.ToolAnnotations{OpenWorldHint: boolPtr(false), DestructiveHint: boolPtr(true)}
	sends := &mcp.ToolAnnotations{OpenWorldHint: boolPtr(true), DestructiveHint: boolPtr(false)}

	mcp.AddTool(server, &mcp.Tool{Name: "mark_messages", Title: "Mark read, unread, starred", Annotations: organize,
		Description: "Mark messages read or unread, and star or unstar them. Changes reach the mail server."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpMarkIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailOrganize)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			targets, err := mcpTargets(in.mcpMessagesIn)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := h.mcpReachMessages(ctx, userID, targets); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if in.Read == nil && in.Starred == nil {
				return nil, mcpChangeOut{}, errors.New("give read, starred or both")
			}
			out := mcpChangeOut{Result: map[string]any{}}
			if in.Read != nil {
				state := "read"
				if !*in.Read {
					state = "unread"
				}
				r, err := h.mcpChange(ctx, "/api/messages/read", messageBulkRequest{Targets: targets, State: state})
				if err != nil {
					return nil, out, err
				}
				out.Result["read"] = r.Result
			}
			if in.Starred != nil {
				state := "starred"
				if !*in.Starred {
					state = "unstarred"
				}
				r, err := h.mcpChange(ctx, "/api/messages/star", messageBulkRequest{Targets: targets, State: state})
				if err != nil {
					return nil, out, err
				}
				out.Result["starred"] = r.Result
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "move_messages", Title: "Move messages", Annotations: organize,
		Description: "Move messages to another folder, of the same account or another one. Moving to Trash calls off a send still waiting on the message; archiving and moving anywhere else keep it. The result says how many sends were canceled (sends_canceled), were already being sent (sends_sending), or were canceled but may have gone out earlier (sends_uncertain)."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpMoveIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailOrganize)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			targets, err := mcpTargets(in.mcpMessagesIn)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := h.mcpReachMessages(ctx, userID, targets); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if strings.TrimSpace(in.FolderID) == "" {
				return nil, mcpChangeOut{}, errors.New("folder_id is required")
			}
			if err := h.mcpCheckFolder(ctx, userID, strings.TrimSpace(in.FolderID)); err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpChange(ctx, "/api/messages/move", messageBulkRequest{Targets: targets, FolderID: strings.TrimSpace(in.FolderID)})
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "archive_messages", Title: "Archive messages", Annotations: organize,
		Description: "Move messages to their account's Archive (or a shared mailbox's own), or back to the inbox with unarchive. A send still waiting on the message is kept."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpArchiveIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailOrganize)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			targets, err := mcpTargets(in.mcpMessagesIn)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := h.mcpReachMessages(ctx, userID, targets); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if in.Unarchive {
				out, err := h.mcpChange(ctx, "/api/messages/unarchive", messageBulkRequest{Targets: targets})
				return nil, out, err
			}
			out, err := h.mcpChange(ctx, "/api/messages/archive", messageBulkRequest{Targets: targets})
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "delete_messages", Title: "Move messages to Trash", Annotations: organize,
		Description: "Move messages to Trash, all of them or none: it refuses when one is already in Trash or its mailbox has no Trash. Only delete_messages_for_good deletes those. Of a message in several folders only one copy moves, the Inbox's first. With thread, the conversation's messages in the same folder go too. It also calls off a send still waiting on the message, and the result says how many sends were canceled (sends_canceled), were already being sent and could not be called back (sends_sending), or were canceled but may have gone out earlier (sends_uncertain)."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpMessagesIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailOrganize)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			targets, err := mcpTargets(in)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := h.mcpReachMessages(ctx, userID, targets); err != nil {
				return nil, mcpChangeOut{}, err
			}
			targets, err = h.mcpTrashTargets(ctx, userID, in)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpDelete(ctx, targets, false)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "delete_messages_for_good", Title: "Delete messages for good", Annotations: destructive,
		Description: "Delete messages that are in Trash, or in a mailbox that has no Trash, for good; use delete_messages for any other. It cannot be undone and needs confirm: true once the user agreed. Give each message's subject with its ID: a wrong one refuses the whole call. Only the copy in Trash goes, except on Gmail, where the message goes from every folder: still_in in the result names the folders that still have the message, so tell the user. It calls off sends still waiting on the messages, counted in the result as delete_messages does."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpDeleteForGoodIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailOrganize)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if len(in.Messages) == 0 {
				return nil, mcpChangeOut{}, errors.New("messages is required")
			}
			if len(in.Messages) > mcpMostMessages {
				return nil, mcpChangeOut{}, errMCPTooManyMessages
			}
			if !in.Confirm {
				return nil, mcpChangeOut{}, errors.New("deleting for good cannot be undone: ask the user, then call again with confirm: true")
			}
			targets, err := h.mcpForGoodTargets(ctx, userID, in.Messages)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpDelete(ctx, targets, true)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			// The messages are gone by now, so this can't fail the call.
			if folders, err := h.mcpStillIn(ctx, userID, targets); err != nil {
				out.Result["still_in_error"] = "the messages were deleted, but Gofer could not check which other folders still have them"
			} else if len(folders) > 0 {
				out.Result["still_in"] = folders
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "mark_spam", Title: "Mark as spam", Annotations: organize,
		Description: "Move messages to Spam and tell the server they are spam, or with not_spam move them back to the inbox."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSpamIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailOrganize)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			targets, err := mcpTargets(in.mcpMessagesIn)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := h.mcpReachMessages(ctx, userID, targets); err != nil {
				return nil, mcpChangeOut{}, err
			}
			// A JMAP server learns from a keyword Gofer sets on every copy.
			if err := h.mcpCheckEveryCopy(ctx, userID, targets, "marking spam tells the mail server about every copy of a message. Move it to the Spam folder instead", func(info storage.MessageMutationInfo) bool {
				return info.AccountProvider == providers.ProviderJMAP
			}); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if in.NotSpam {
				out, err := h.mcpChange(ctx, "/api/messages/not-spam", messageBulkRequest{Targets: targets})
				return nil, out, err
			}
			out, err := h.mcpChange(ctx, "/api/messages/spam", messageBulkRequest{Targets: targets})
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "tag_messages", Title: "Tag messages", Annotations: organize,
		Description: "Add a tag (label) to messages, making it if needed, or remove one."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpTagIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailOrganize)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			targets, err := mcpTargets(in.mcpMessagesIn)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := h.mcpReachMessages(ctx, userID, targets); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if strings.TrimSpace(in.Tag) == "" {
				return nil, mcpChangeOut{}, errors.New("tag is required")
			}
			if err := h.mcpCheckEveryCopy(ctx, userID, targets, "a tag goes on every copy of a message", func(storage.MessageMutationInfo) bool { return true }); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if in.Remove {
				out, err := h.mcpChange(ctx, "/api/messages/unlabel", messageBulkRequest{Targets: targets, Label: in.Tag})
				return nil, out, err
			}
			out, err := h.mcpChange(ctx, "/api/messages/label", messageBulkRequest{Targets: targets, Label: in.Tag})
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "send_message", Title: "Send a message", Annotations: sends, Meta: mcpRecipientFields("to", "cc", "bcc"),
		Description: "Write and send a new message, now or at send_at, from an account or one of its identities (shared mailboxes' included). Needs from when there is more than one address to send from. Its copy goes to the Sent folder of the mailbox it is sent from."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSendIn) (*mcp.CallToolResult, mcpSendOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailSend)
			if err != nil {
				return nil, mcpSendOut{}, err
			}
			// The draft's own text is not sent, and whoever approves this call
			// couldn't see it either. A picture may have no text of its own.
			if in.DraftID != "" && strings.TrimSpace(in.Body+message.TextFromHTML([]byte(in.HTMLBody))) == "" && !strings.Contains(strings.ToLower(in.HTMLBody), "<img") {
				return nil, mcpSendOut{}, errors.New("this would send a message without a text: the draft's subject, text and attachments are not used, so give them in this call")
			}
			out, err := h.mcpCompose(ctx, userID, in.mcpComposeIn, nil, in.From, in.SendAt, false)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "save_draft", Title: "Save a draft", Annotations: &mcp.ToolAnnotations{OpenWorldHint: boolPtr(false), DestructiveHint: boolPtr(false)},
		Description: "Save a message as a draft, in the Drafts folder of the mailbox it is from, to send later: send_message then takes its draft_id and the whole message again, attachments included, as it sends what the call says and not what the draft holds. With draft_id, replace that draft."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpComposeIn) (*mcp.CallToolResult, mcpSendOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailSend)
			if err != nil {
				return nil, mcpSendOut{}, err
			}
			out, err := h.mcpCompose(ctx, userID, in, nil, in.From, "", true)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "discard_draft", Title: "Discard a draft", Annotations: destructive,
		Description: "Delete a draft, here and on the server."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpDiscardDraftIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, _, err := h.mcpBegin(ctx, req, MCPScopeMailSend)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := h.mcpCheckDraft(ctx, in.AccountID, in.DraftID); err != nil {
				return nil, mcpChangeOut{}, err
			}
			resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/compose/draft/discard", Form: url.Values{"account_id": {in.AccountID}, "draft_id": {in.DraftID}}})
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := resp.Err(); err != nil {
				return nil, mcpChangeOut{}, err
			}
			return nil, mcpChangeOut{Result: map[string]any{"discarded": in.DraftID}}, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "reply_to_message", Title: "Reply", Annotations: sends, Meta: mcpRecipientFields("recipients", "cc"),
		Description: "Answer a message, or everyone on it with reply_all, in its conversation. Needs from when there is more than one address to send from; without it nothing is sent, and the refusal gives the address the message came to, or the shared mailbox it is in."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpReplyIn) (*mcp.CallToolResult, mcpSendOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailSend)
			if err != nil {
				return nil, mcpSendOut{}, err
			}
			original, account, from, err := h.mcpOriginal(ctx, userID, in.MessageID, strings.TrimSpace(in.From))
			if err != nil {
				return nil, mcpSendOut{}, err
			}
			identities, err := h.mcpAccountIdentities(ctx, userID, account.ID)
			if err != nil {
				return nil, mcpSendOut{}, err
			}
			allows, err := h.mcpSenders(ctx, account)
			if err != nil {
				return nil, mcpSendOut{}, err
			}
			// To a limited token, an address of a mailbox it may not reach is
			// anyone's: it isn't told apart by a different answer.
			own := map[string]bool{}
			for _, address := range append(ownAddresses(account, identities), from.CatchAll...) {
				if allows(address) {
					own[address] = true
				}
			}
			to, cc := mcpReplyRecipients(original, own, in.ReplyAll)
			// Checked before anything is uploaded or queued, drafts included:
			// sending a draft later uses the addresses it holds.
			if err := mcpCheckReplyRecipients(in.Recipients, to, cc, in.CC, own); err != nil {
				return nil, mcpSendOut{}, err
			}
			compose := mcpComposeIn{
				AccountID: account.ID, From: in.From, To: to, CC: append(cc, in.CC...),
				Subject: mcpPrefixedSubject("Re:", original.Subject), Body: in.Body, HTMLBody: in.HTMLBody, Attachments: in.Attachments,
			}
			if !in.NoQuote {
				// The quote makes a text part, which is all that a reader of
				// plain text and Gofer's own list see, so it needs the answer.
				answer := in.Body
				if strings.TrimSpace(answer) == "" {
					answer = message.TextFromHTML([]byte(in.HTMLBody))
				}
				compose.Body = answer + "\n\n" + mcpQuote(ctx, original)
			}
			thread := url.Values{"in_reply_to": {original.InternetMessageID}, "references": {strings.TrimSpace(original.References + " " + original.InternetMessageID)}}
			mcpReplyFrom(&compose, thread, account, from, in.From)
			out, err := h.mcpCompose(ctx, userID, compose, thread, in.From, "", in.DraftOnly)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "forward_message", Title: "Forward", Annotations: sends, Meta: mcpRecipientFields("to", "cc"),
		Description: "Pass a message on to others, with its attachments unless left out, and a note above it. Needs from when there is more than one address to send from, as reply_to_message does."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpForwardIn) (*mcp.CallToolResult, mcpSendOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailSend)
			if err != nil {
				return nil, mcpSendOut{}, err
			}
			original, account, from, err := h.mcpOriginal(ctx, userID, in.MessageID, strings.TrimSpace(in.From))
			if err != nil {
				return nil, mcpSendOut{}, err
			}
			compose := mcpComposeIn{
				AccountID: account.ID, From: in.From, To: in.To, CC: in.CC,
				Subject: mcpPrefixedSubject("Fwd:", original.Subject), Attachments: in.Attachments,
				Body: strings.TrimSpace(in.Body+"\n\n"+mcpForwardHeader(ctx, original)) + "\n\n" + mcpOriginalText(original),
			}
			extra := url.Values{}
			mcpReplyFrom(&compose, extra, account, from, in.From)
			if !in.WithoutAttachments {
				extra.Set("source_email_id", original.ID)
				for _, a := range original.Attachments {
					if !a.Inline {
						extra.Add("existing_attachment_id", strconv.FormatInt(a.ID, 10))
					}
				}
			}
			out, err := h.mcpCompose(ctx, userID, compose, extra, in.From, "", in.DraftOnly)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "get_send_status", Title: "Sending status", Annotations: &mcp.ToolAnnotations{OpenWorldHint: boolPtr(false)},
		Description: "Whether a message sent with send_message, reply_to_message or forward_message went out, or why not; with cancel, stop one still waiting."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSendStatusIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailSend)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			id := strings.TrimSpace(in.SendID)
			if mcpPolicy(ctx).Limited() {
				var send storage.OutgoingSend
				err := h.withMCPStore(ctx, func(db *storage.DB) error {
					var err error
					send, err = db.GetOutgoingSend(ctx, id)
					return err
				})
				if errors.Is(err, sql.ErrNoRows) {
					return nil, mcpChangeOut{}, errors.New("no message being sent with that ID")
				}
				if err != nil {
					return nil, mcpChangeOut{}, err
				}
				accounts, err := h.mcpAccounts(ctx, userID, send.AccountID)
				if err != nil {
					return nil, mcpChangeOut{}, errors.New("no message being sent with that ID")
				}
				allows, err := h.mcpSenders(ctx, &accounts[0])
				if err != nil {
					return nil, mcpChangeOut{}, err
				}
				if !allows(send.EnvelopeFrom) {
					return nil, mcpChangeOut{}, errors.New("no message being sent with that ID")
				}
			}
			if in.Cancel {
				resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/outgoing-sends/{id}/cancel", PathValues: map[string]string{"id": id}})
				if err != nil {
					return nil, mcpChangeOut{}, err
				}
				if err := resp.Err(); err != nil {
					return nil, mcpChangeOut{}, err
				}
			}
			resp, err := h.mcpInvoke(ctx, mcpRequest{Method: http.MethodGet, Path: "/api/outgoing-sends/{id}", PathValues: map[string]string{"id": id}})
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := resp.Err(); err != nil {
				return nil, mcpChangeOut{}, err
			}
			out := mcpChangeOut{Result: map[string]any{}}
			_ = resp.Decode(&out.Result)
			return nil, out, nil
		})
}

func mcpFormatAddress(c models.Contact) string {
	if strings.TrimSpace(c.Name) == "" || strings.EqualFold(c.Name, c.Email) {
		return message.QuoteAddress(c.Email)
	}
	return (&mail.Address{Name: c.Name, Address: c.Email}).String()
}

func mcpPrefixedSubject(prefix, subject string) string {
	trimmed := strings.TrimSpace(subject)
	if strings.HasPrefix(strings.ToLower(trimmed), strings.ToLower(prefix)) {
		return trimmed
	}
	return prefix + " " + trimmed
}

// mcpOriginalText is the text of a message answered or passed on: its plain
// text, or for mail written only in HTML, the text of the HTML.
func mcpOriginalText(e *models.Email) string {
	if strings.TrimSpace(e.TextBody) != "" {
		return e.TextBody
	}
	return message.TextFromHTML([]byte(e.HTMLBody))
}

func mcpQuote(ctx context.Context, e *models.Email) string {
	var b strings.Builder
	fmt.Fprintf(&b, "On %s, %s wrote:\n", e.DateFull, mcpFormatAddress(e.From))
	for _, line := range strings.Split(strings.TrimRight(mcpOriginalText(e), "\n"), "\n") {
		b.WriteString("> " + line + "\n")
	}
	return b.String()
}

func mcpForwardHeader(ctx context.Context, e *models.Email) string {
	var to []string
	for _, c := range e.To {
		to = append(to, mcpFormatAddress(c))
	}
	return fmt.Sprintf("---------- Forwarded message ----------\nFrom: %s\nDate: %s\nSubject: %s\nTo: %s", mcpFormatAddress(e.From), e.DateFull, e.Subject, strings.Join(to, ", "))
}

// mcpOriginal loads a message being answered or passed on, the account a
// reply goes out from (accountForReply), and as who by default (replyFrom).
func (h *Handler) mcpOriginal(ctx context.Context, userID, messageID, chosen string) (*models.Email, *models.Account, replySender, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(messageID), 10, 64)
	if err != nil || id <= 0 {
		return nil, nil, replySender{}, errors.New("message_id is a message ID from list_messages or search_messages")
	}
	// A token limited to some mailboxes may not even make Gofer download
	// a message of another.
	folderID, err := h.mcpMessageFolder(ctx, userID, id)
	if err != nil {
		return nil, nil, replySender{}, err
	}
	if err := h.mcpFetchBody(ctx, userID, id); err != nil {
		return nil, nil, replySender{}, err
	}
	accounts, err := h.mcpAccounts(ctx, userID, "")
	if err != nil {
		return nil, nil, replySender{}, err
	}
	var email *models.Email
	var account *models.Account
	var identities []models.Identity
	var domains []string
	folderMailbox := ""
	err = h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		if email, err = mcpEmail(ctx, db, id, folderID, userID); err != nil || email == nil {
			return err
		}
		if strings.TrimSpace(email.TextBody) == "" || email.TextBody == email.Preview {
			raw, err := db.GetEmailBodyForUser(ctx, email.ID, userID)
			if err != nil {
				return fmt.Errorf("load the message's body: %w", err)
			}
			if len(raw) > 0 {
				email.HTMLBody = string(raw)
				email.TextBody = ""
			}
		}
		var domainsErr error
		account = accountForReply(accounts, email, func(accountID string) []string {
			domains, err := db.ReplyCatchAllDomains(ctx, userID, accountID)
			domainsErr = errors.Join(domainsErr, err)
			return domains
		})
		if account == nil || domainsErr != nil {
			return domainsErr
		}
		if identities, err = db.ListAccountIdentities(ctx, userID, account.ID); err != nil {
			return err
		}
		if domains, err = db.ReplyCatchAllDomains(ctx, userID, account.ID); err != nil {
			return err
		}
		folderMailbox, err = db.FolderSharedMailbox(ctx, email.FolderID)
		return err
	})
	if err != nil {
		return nil, nil, replySender{}, err
	}
	if email == nil {
		return nil, nil, replySender{}, errors.New("no message with that ID")
	}
	if account == nil {
		return nil, nil, replySender{}, errors.New("the message's account is not available")
	}
	allows, err := h.mcpSenders(ctx, account)
	if err != nil {
		return nil, nil, replySender{}, err
	}
	// The addresses of mailboxes out of reach are not the token's to answer
	// from, also when the message was sent to one of them as well.
	identities = slices.DeleteFunc(identities, func(identity models.Identity) bool { return !allows(identity.Email) })
	from := replyFrom(account, identities, email, folderMailbox, domains)
	if from.Address != "" && !allows(from.Address) {
		from.Address = ""
	}
	if account.Provider == providers.ProviderOutlook && folderMailbox != "" && from.Identity.ID == "" && chosen == "" {
		// An empty identity otherwise means sending as the personal account.
		return nil, nil, replySender{}, errors.New(i18n.T(ctx, "compose.outlook.identity"))
	}
	return email, account, from, nil
}

// mcpReplyFrom sends a reply or forward as from says, unless the caller
// chose another From: as an identity, or from an address at a catch-all
// domain. A caller that names from's own address gets what it would get
// without naming it, with the same name and way of sending.
func mcpReplyFrom(compose *mcpComposeIn, extra url.Values, account *models.Account, from replySender, chosen string) {
	usual := from.Address
	if from.Identity.ID != "" {
		usual = from.Identity.Email
	}
	if chosen = strings.TrimSpace(chosen); chosen != "" && !strings.EqualFold(chosen, usual) {
		return
	}
	switch {
	case from.Identity.ID != "":
		compose.From = ""
		extra.Set("identity_id", from.Identity.ID)
		if account.Provider == providers.ProviderOutlook && from.Identity.SharedMailbox != "" {
			extra.Set("shared_from", from.Identity.SharedMailbox)
		}
	case from.Address != "":
		compose.From, compose.FromName = from.Address, account.FromName()
	}
}

// mcpCompose sends, schedules or saves a message as the web app's compose
// form does. extra adds form values (threading, a chosen identity,
// forwarded attachments). chosen is the From the caller gave, which sending
// can need (mcpCheckFrom); in.From may be one Gofer worked out.
func (h *Handler) mcpCompose(ctx context.Context, userID string, in mcpComposeIn, extra url.Values, chosen, sendAt string, draft bool) (mcpSendOut, error) {
	form := url.Values{}
	accounts, err := h.mcpAccounts(ctx, userID, "")
	if err != nil {
		return mcpSendOut{}, err
	}
	if in.AccountID == "" {
		accounts = views.SendingAccounts(accounts)
	}
	from := strings.ToLower(strings.TrimSpace(in.From))
	var account *models.Account
	for i := range accounts {
		a := &accounts[i]
		if in.AccountID != "" && a.ID != in.AccountID {
			continue
		}
		if in.AccountID != "" || from == "" || strings.EqualFold(a.Email, from) {
			account = a
			break
		}
		for _, identity := range a.Identities {
			if strings.EqualFold(identity.Email, from) {
				account = a
				break
			}
		}
		if account != nil {
			break
		}
	}
	if account == nil {
		if in.AccountID != "" {
			return mcpSendOut{}, errors.New("no account with that ID (see list_accounts)")
		}
		if len(accounts) == 0 {
			return mcpSendOut{}, errors.New("there is no account to send from")
		}
		// An address of no account or identity isn't sent through whichever
		// account comes first: the caller says which account's server
		// sends it.
		if from != "" {
			return mcpSendOut{}, mcpUnknownSender(in)
		}
		account = &accounts[0]
	}
	// A limited token sends by default from the first account whose own
	// mailbox it may reach.
	if policy := mcpPolicy(ctx); policy.Limited() && in.AccountID == "" && from == "" && len(extra["identity_id"]) == 0 && !policy.Allows(mcpOwnMailboxKey(account.ID)) {
		account = nil
		for i := range accounts {
			if policy.Allows(mcpOwnMailboxKey(accounts[i].ID)) {
				account = &accounts[i]
				break
			}
		}
		if account == nil {
			return mcpSendOut{}, mcpUnknownSender(in)
		}
	}
	if len(views.SendingAccounts([]models.Account{*account})) == 0 {
		return mcpSendOut{}, fmt.Errorf("the account %s has no address to send from (see list_accounts)", account.Name)
	}
	allows, err := h.mcpSenders(ctx, account)
	if err != nil {
		return mcpSendOut{}, err
	}
	// Before anything else is said about the address.
	if from != "" && !allows(from) {
		return mcpSendOut{}, mcpUnknownSender(in)
	}
	form.Set("account_id", account.ID)
	sender := account.Email
	switch {
	case from == "" || strings.EqualFold(account.Email, from):
	default:
		matched := false
		for _, identity := range account.Identities {
			if strings.EqualFold(identity.Email, from) {
				if !identity.Usable() {
					return mcpSendOut{}, fmt.Errorf("the identity %s is turned off or its mailbox is no longer shared", identity.Email)
				}
				form.Set("identity_id", identity.ID)
				matched = true
				break
			}
		}
		if !matched {
			form.Set("from_email", in.From)
			form.Set("from_name", in.FromName)
		}
		sender = strings.TrimSpace(in.From)
	}
	for key, values := range extra {
		if key == "identity_id" && form.Get("identity_id") == "" && form.Get("from_email") == "" {
			form.Set(key, values[0])
			for _, identity := range account.Identities {
				if identity.ID == values[0] {
					sender = identity.Email
				}
			}
			continue
		}
		if key != "identity_id" {
			form[key] = append(form[key], values...)
		}
	}
	if !allows(sender) {
		return mcpSendOut{}, mcpUnknownSender(in)
	}
	if !draft {
		if err := h.mcpCheckFrom(ctx, accounts, chosen, sender); err != nil {
			return mcpSendOut{}, err
		}
	}
	// Sending or saving over a draft changes it too, so a limited token may
	// do it only to a draft of a mailbox it may reach.
	if in.DraftID != "" {
		if err := h.mcpCheckDraft(ctx, account.ID, in.DraftID); err != nil {
			return mcpSendOut{}, err
		}
	}
	form.Set("to", strings.Join(in.To, ", "))
	form.Set("cc", strings.Join(in.CC, ", "))
	form.Set("bcc", strings.Join(in.BCC, ", "))
	form.Set("subject", in.Subject)
	form.Set("body", in.Body)
	if strings.TrimSpace(in.HTMLBody) != "" {
		form.Set("html_body", in.HTMLBody)
		if strings.TrimSpace(in.Body) == "" {
			form.Set("body", "") // or the message would carry an empty text part
		}
	} else {
		form.Set("compose_format", "plain")
	}
	if in.DraftID != "" {
		form.Set("draft_id", in.DraftID)
		if account.Provider == providers.ProviderOutlook && from != "" {
			form.Set("from_changed", "true")
			if strings.EqualFold(from, account.Email) && form.Get("identity_id") == "" && form.Get("from_email") == "" {
				form.Set("from_changed", "account")
			}
		}
	}
	for _, a := range in.Attachments {
		id, err := h.mcpUploadAttachment(ctx, a)
		if err != nil {
			return mcpSendOut{}, err
		}
		form.Add("attachment_id", id.ID)
		form.Add("attachment_filename", id.Filename)
		form.Add("attachment_content_type", id.ContentType)
		form.Add("attachment_size", strconv.Itoa(id.Size))
	}
	out := mcpSendOut{From: sender, To: form.Get("to"), Subject: in.Subject}

	if !draft && len(in.To)+len(in.CC)+len(in.BCC) == 0 {
		return out, errors.New("give at least one recipient")
	}
	path := "/compose"
	switch {
	case draft:
		path = "/compose/draft"
		ctx = withMCPDraftSave(ctx)
	case strings.TrimSpace(sendAt) != "":
		at, err := time.Parse(time.RFC3339, strings.TrimSpace(sendAt))
		if err != nil {
			return out, errors.New("send_at is an RFC 3339 time, such as 2026-12-01T09:00:00+08:00")
		}
		form.Set("schedule_at", at.UTC().Format(time.RFC3339))
		path = "/compose/schedule"
	}
	resp, err := h.mcpInvoke(ctx, mcpRequest{Path: path, Form: form})
	if err != nil {
		return out, err
	}
	if err := resp.Err(); err != nil {
		return out, err
	}
	var result map[string]any
	_ = resp.Decode(&result)
	out.Status, _ = result["status"].(string)
	out.SendID, _ = result["send_id"].(string)
	if out.SendID == "" {
		out.SendID, _ = result["id"].(string)
	}
	out.DraftID, _ = result["draft_id"].(string)
	switch {
	case draft:
		out.Status = "saved"
	case sendAt != "":
		out.Status = "scheduled"
	case out.Status == "":
		out.Status = "sending"
	}
	return out, nil
}

type mcpUploaded struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int    `json:"size"`
}

func (h *Handler) mcpUploadAttachment(ctx context.Context, a mcpAttachmentIn) (mcpUploaded, error) {
	name := strings.TrimSpace(a.Filename)
	if name == "" {
		return mcpUploaded{}, errors.New("an attachment needs a filename")
	}
	content, err := base64.StdEncoding.DecodeString(strings.TrimSpace(a.ContentBase64))
	if err != nil {
		return mcpUploaded{}, fmt.Errorf("attachment %s: content_base64 is not base64", name)
	}
	resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/compose/attachments", Multipart: &mcpMultipart{Field: "attachment", FileName: name, Content: content}})
	if err != nil {
		return mcpUploaded{}, err
	}
	if err := resp.Err(); err != nil {
		return mcpUploaded{}, fmt.Errorf("attachment %s: %w", name, err)
	}
	var up mcpUploaded
	if err := resp.Decode(&up); err != nil || up.ID == "" {
		return mcpUploaded{}, fmt.Errorf("attachment %s was not stored", name)
	}
	if a.ContentType != "" {
		up.ContentType = a.ContentType
	}
	return up, nil
}
