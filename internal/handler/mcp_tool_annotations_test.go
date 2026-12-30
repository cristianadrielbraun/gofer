package handler

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

var (
	hintTrue  = boolPtr(true)
	hintFalse = boolPtr(false)
)

// mcpPinnedAnnotations are the hints each tool declares. A client may decide
// what to ask the user before a call from them alone, so a change to one is
// a change in what the user is asked, and is made here on purpose. The
// closed world is Gofer and the user's own mail, calendar and contact
// servers; recipients, guests, a third-party feed and autodiscovery are the
// open world.
var mcpPinnedAnnotations = map[string]mcp.ToolAnnotations{
	"list_accounts":             {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"list_folders":              {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"get_keep_mail_locally":     {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"get_unread_summary":        {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"list_messages":             {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"search_messages":           {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"read_message":              {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"read_attachment":           {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"list_tags":                 {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"list_identities":           {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"list_signatures":           {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"get_settings":              {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"list_calendars":            {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"list_events":               {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"read_event":                {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"search_contacts":           {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"read_contact":              {ReadOnlyHint: true, OpenWorldHint: hintFalse},
	"discover_account_settings": {ReadOnlyHint: true, OpenWorldHint: hintTrue},
	"test_account_connection":   {ReadOnlyHint: true, OpenWorldHint: hintTrue},

	"send_message":         {DestructiveHint: hintFalse, OpenWorldHint: hintTrue},
	"reply_to_message":     {DestructiveHint: hintFalse, OpenWorldHint: hintTrue},
	"forward_message":      {DestructiveHint: hintFalse, OpenWorldHint: hintTrue},
	"create_event":         {DestructiveHint: hintFalse, OpenWorldHint: hintTrue},
	"update_event":         {DestructiveHint: hintFalse, OpenWorldHint: hintTrue},
	"respond_to_event":     {DestructiveHint: hintFalse, OpenWorldHint: hintTrue},
	"delete_event":         {DestructiveHint: hintTrue, OpenWorldHint: hintTrue},
	"delete_contact":       {DestructiveHint: hintTrue, OpenWorldHint: hintFalse},
	"discard_draft":        {DestructiveHint: hintTrue, OpenWorldHint: hintFalse},
	"empty_folder":         {DestructiveHint: hintTrue, OpenWorldHint: hintFalse},
	"delete_folder":        {DestructiveHint: hintTrue, OpenWorldHint: hintFalse},
	"delete_tag":           {DestructiveHint: hintTrue, OpenWorldHint: hintFalse},
	"delete_identity":      {DestructiveHint: hintTrue, OpenWorldHint: hintFalse},
	"delete_signature":     {DestructiveHint: hintTrue, OpenWorldHint: hintFalse},
	"remove_account":       {DestructiveHint: hintTrue, OpenWorldHint: hintFalse},
	"mark_folder_read":     {DestructiveHint: hintTrue, OpenWorldHint: hintFalse},
	"update_account":       {DestructiveHint: hintTrue, IdempotentHint: true, OpenWorldHint: hintTrue},
	"set_account_services": {DestructiveHint: hintTrue, IdempotentHint: true, OpenWorldHint: hintTrue},

	"delete_messages_for_good": {DestructiveHint: hintTrue, OpenWorldHint: hintFalse},

	"mark_messages":                 {DestructiveHint: hintFalse, IdempotentHint: true, OpenWorldHint: hintFalse},
	"delete_messages":               {DestructiveHint: hintFalse, IdempotentHint: true, OpenWorldHint: hintFalse},
	"move_messages":                 {DestructiveHint: hintFalse, IdempotentHint: true, OpenWorldHint: hintFalse},
	"archive_messages":              {DestructiveHint: hintFalse, IdempotentHint: true, OpenWorldHint: hintFalse},
	"mark_spam":                     {DestructiveHint: hintFalse, IdempotentHint: true, OpenWorldHint: hintFalse},
	"tag_messages":                  {DestructiveHint: hintFalse, IdempotentHint: true, OpenWorldHint: hintFalse},
	"save_draft":                    {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"get_send_status":               {OpenWorldHint: hintFalse},
	"save_contact":                  {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"create_folder":                 {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"rename_folder":                 {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"move_folder":                   {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"set_appearance":                {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"reorder_folders":               {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"set_folder_roles":              {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"rename_tag":                    {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"save_identity":                 {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"set_default_identity":          {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"set_shared_identity_enabled":   {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"save_signature":                {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"set_account_signatures":        {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"update_settings":               {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"set_shared_mailbox_enabled":    {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"set_keep_mail_locally":         {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"set_folder_kept_locally":       {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"retry_keep_mail_locally":       {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"download_keep_mail_over_limit": {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"rename_shared_mailbox":         {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"set_account_color":             {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"reorder_accounts":              {DestructiveHint: hintFalse, OpenWorldHint: hintFalse},
	"add_account":                   {DestructiveHint: hintFalse, IdempotentHint: true, OpenWorldHint: hintTrue},
	"subscribe_calendar":            {DestructiveHint: hintFalse, IdempotentHint: true, OpenWorldHint: hintTrue},
	"sync_accounts":                 {DestructiveHint: hintFalse, IdempotentHint: true, OpenWorldHint: hintFalse},
	"sync_contacts_and_calendars":   {DestructiveHint: hintFalse, IdempotentHint: true, OpenWorldHint: hintTrue},
}

// Every tool the server lists, to a personal token holding every scope,
// declares the hints pinned for it.
func TestMCPToolAnnotationsArePinned(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	_, all, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: MCPScopes})
	if err != nil {
		t.Fatal(err)
	}
	served := map[string]bool{}
	for _, tool := range mcpListedTools(t, mcpConnect(t, srv, all)) {
		served[tool.Name] = true
		want, pinned := mcpPinnedAnnotations[tool.Name]
		if !pinned {
			t.Errorf("%s is served but not pinned: %s", tool.Name, mcpHints(tool.Annotations))
			continue
		}
		if tool.Annotations == nil || !reflect.DeepEqual(*tool.Annotations, want) {
			t.Errorf("%s declares %s, pinned %s", tool.Name, mcpHints(tool.Annotations), mcpHints(&want))
		}
	}
	for name := range mcpPinnedAnnotations {
		if !served[name] {
			t.Errorf("%s is pinned but not served", name)
		}
	}
}

// mcpHints spells out a tool's hints, with "unset" for one left to MCP's
// default.
func mcpHints(a *mcp.ToolAnnotations) string {
	if a == nil {
		return "no annotations"
	}
	hint := func(v *bool) string {
		if v == nil {
			return "unset"
		}
		return fmt.Sprint(*v)
	}
	return fmt.Sprintf("{readOnly %v, destructive %s, idempotent %v, openWorld %s, title %q}",
		a.ReadOnlyHint, hint(a.DestructiveHint), a.IdempotentHint, hint(a.OpenWorldHint), a.Title)
}
