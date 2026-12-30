package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpReadAttachmentMaxBytes is the largest file read_attachment gives: as
// large as one that send_message or the compose window can attach.
const mcpReadAttachmentMaxBytes = composeAttachmentMaxBytes

// mcpAttachmentID is an attachment's ID, given as the number read_message
// shows or as text, the way message IDs are.
type mcpAttachmentID int64

func (id *mcpAttachmentID) UnmarshalJSON(raw []byte) error {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		text = string(raw)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	if err != nil {
		return errors.New("attachment_id is an attachment's id from read_message")
	}
	*id = mcpAttachmentID(n)
	return nil
}

type mcpReadAttachmentIn struct {
	MessageID    string          `json:"message_id"`
	AttachmentID mcpAttachmentID `json:"attachment_id" jsonschema:"the attachment's id in read_message"`
}

// mcpReadAttachmentOut describes the file, which is in the answer's content.
type mcpReadAttachmentOut struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
}

// mcpReadAttachmentSchema is the tool's input schema as the SDK would infer
// it, but with both of the types an mcpAttachmentID can have.
func mcpReadAttachmentSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[mcpReadAttachmentIn](nil)
	if err != nil {
		panic(err)
	}
	id := schema.Properties["attachment_id"]
	id.Type, id.Types = "", []string{"string", "integer"}
	return schema
}

func (h *Handler) addMCPAttachmentTools(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{Name: "read_attachment", Title: "Read an attachment", InputSchema: mcpReadAttachmentSchema(),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)},
		Description: "The file of one attachment, by the IDs read_message gives, up to " + formatMessageSize(mcpReadAttachmentMaxBytes) + ". One not downloaded yet is fetched from the mail server first."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpReadAttachmentIn) (*mcp.CallToolResult, mcpReadAttachmentOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailRead)
			if err != nil {
				return nil, mcpReadAttachmentOut{}, err
			}
			msgID, err := strconv.ParseInt(strings.TrimSpace(in.MessageID), 10, 64)
			if err != nil || msgID <= 0 {
				return nil, mcpReadAttachmentOut{}, errors.New("message_id is a message ID from list_messages or search_messages")
			}
			info, err := h.mcpMessageAttachment(ctx, userID, msgID, int64(in.AttachmentID))
			if err != nil {
				return nil, mcpReadAttachmentOut{}, err
			}
			content, err := h.mcpAttachmentFile(ctx, info)
			if err != nil {
				return nil, mcpReadAttachmentOut{}, err
			}
			out := mcpReadAttachmentOut{Filename: mcpAttachmentName(info.Filename), ContentType: mailFileMediaType(info.ContentType), SizeBytes: int64(len(content))}
			return &mcp.CallToolResult{Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("%s (%s, %d bytes)", out.Filename, out.ContentType, out.SizeBytes)},
				&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{
					URI:      fmt.Sprintf("gofer://messages/%d/attachments/%d/%s", msgID, info.ID, url.PathEscape(out.Filename)),
					MIMEType: out.ContentType, Blob: content,
				}},
			}}, out, nil
		})
}

// mcpAttachmentName is the name the sender gave a file, as valid text. A
// client may name the file after the end of its address, where nothing, "."
// and ".." are not names.
func mcpAttachmentName(filename string) string {
	name := strings.ToValidUTF8(filename, "\uFFFD")
	if strings.TrimFunc(name, func(r rune) bool { return r == '.' || unicode.IsSpace(r) }) == "" {
		return "attachment"
	}
	return name
}

// mcpMessageAttachment looks up an attachment of a message the token may
// reach. One of another message or another user is answered like one that
// doesn't exist.
func (h *Handler) mcpMessageAttachment(ctx context.Context, userID string, msgID, attachmentID int64) (*storage.AttachmentFetchInfo, error) {
	if _, err := h.mcpMessageFolder(ctx, userID, msgID); err != nil {
		return nil, err
	}
	var info *storage.AttachmentFetchInfo
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		info, err = db.GetAttachmentFetchInfoForUser(ctx, attachmentID, userID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if info == nil || info.MessageID != msgID {
		return nil, errors.New("no attachment with that ID in that message (see read_message)")
	}
	return info, nil
}

// mcpAttachmentFile is an attachment's file as the web app downloads it: from
// this server, or else from the mail server. One known to be too large isn't
// downloaded.
func (h *Handler) mcpAttachmentFile(ctx context.Context, info *storage.AttachmentFetchInfo) ([]byte, error) {
	if info.SizeBytes > mcpReadAttachmentMaxBytes {
		return nil, errMCPAttachmentTooLarge(info.SizeBytes)
	}
	resp, err := h.mcpInvoke(ctx, mcpRequest{Method: http.MethodGet, Path: "/api/attachments/{id}/download",
		PathValues: map[string]string{"id": strconv.FormatInt(info.ID, 10)}})
	if err != nil {
		return nil, err
	}
	// The route's 404 says nothing more than that.
	if resp.Status == http.StatusNotFound {
		return nil, errors.New("the attachment isn't on this server and couldn't be downloaded from the mail server")
	}
	if err := resp.Err(); err != nil {
		return nil, fmt.Errorf("the attachment couldn't be downloaded from the mail server: %w", err)
	}
	size := int64(len(resp.Body))
	// The route can't take back its answer when reading the file fails
	// halfway: all that shows is that less came than it declared.
	if declared, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); err == nil && size < declared {
		return nil, errors.New("the attachment couldn't be downloaded whole")
	}
	if size > mcpReadAttachmentMaxBytes {
		return nil, errMCPAttachmentTooLarge(size)
	}
	if resp.Body == nil {
		// An empty file is still a file, and a nil blob would be left out.
		return []byte{}, nil
	}
	return resp.Body, nil
}

func errMCPAttachmentTooLarge(size int64) error {
	return fmt.Errorf("this attachment is %s; at most %s can be read here", formatMessageSize(size), formatMessageSize(mcpReadAttachmentMaxBytes))
}
