package handler

import (
	"context"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpToolScopes names the scope each tool needs. tools/list shows a token
// only the tools it may call, so a client that may only read never sees
// send_message, and a model it drives is not tempted by tools it would be
// refused. TestMCPToolScopesMatchTheTools keeps it in step with the tools.
var mcpToolScopes = map[string]string{
	"add_account":                   MCPScopeAccounts,
	"discover_account_settings":     MCPScopeAccounts,
	"remove_account":                MCPScopeAccounts,
	"rename_shared_mailbox":         MCPScopeAccounts,
	"reorder_accounts":              MCPScopeAccounts,
	"set_account_color":             MCPScopeAccounts,
	"set_account_services":          MCPScopeAccounts,
	"set_shared_mailbox_enabled":    MCPScopeAccounts,
	"set_keep_mail_locally":         MCPScopeAccounts,
	"set_folder_kept_locally":       MCPScopeAccounts,
	"retry_keep_mail_locally":       MCPScopeAccounts,
	"download_keep_mail_over_limit": MCPScopeAccounts,
	"sync_accounts":                 MCPScopeAccounts,
	"sync_contacts_and_calendars":   MCPScopeAccounts,
	"test_account_connection":       MCPScopeAccounts,
	"update_account":                MCPScopeAccounts,
	"create_event":                  MCPScopeCalendarManage,
	"delete_event":                  MCPScopeCalendarManage,
	"respond_to_event":              MCPScopeCalendarManage,
	"update_event":                  MCPScopeCalendarManage,
	"list_events":                   MCPScopeCalendarRead,
	"read_event":                    MCPScopeCalendarRead,
	"delete_contact":                MCPScopeContactsManage,
	"save_contact":                  MCPScopeContactsManage,
	"read_contact":                  MCPScopeContactsRead,
	"search_contacts":               MCPScopeContactsRead,
	"archive_messages":              MCPScopeMailOrganize,
	"delete_messages":               MCPScopeMailOrganize,
	"delete_messages_for_good":      MCPScopeMailOrganize,
	"empty_folder":                  MCPScopeMailOrganize,
	"mark_folder_read":              MCPScopeMailOrganize,
	"mark_messages":                 MCPScopeMailOrganize,
	"mark_spam":                     MCPScopeMailOrganize,
	"move_messages":                 MCPScopeMailOrganize,
	"tag_messages":                  MCPScopeMailOrganize,
	"get_unread_summary":            MCPScopeMailRead,
	"list_accounts":                 MCPScopeMailRead,
	"list_calendars":                MCPScopeMailRead,
	"list_folders":                  MCPScopeMailRead,
	"get_keep_mail_locally":         MCPScopeMailRead,
	"list_identities":               MCPScopeMailRead,
	"list_messages":                 MCPScopeMailRead,
	"list_signatures":               MCPScopeMailRead,
	"list_tags":                     MCPScopeMailRead,
	"read_attachment":               MCPScopeMailRead,
	"read_message":                  MCPScopeMailRead,
	"search_messages":               MCPScopeMailRead,
	"discard_draft":                 MCPScopeMailSend,
	"forward_message":               MCPScopeMailSend,
	"get_send_status":               MCPScopeMailSend,
	"reply_to_message":              MCPScopeMailSend,
	"save_draft":                    MCPScopeMailSend,
	"send_message":                  MCPScopeMailSend,
	"create_folder":                 MCPScopeSettings,
	"delete_folder":                 MCPScopeSettings,
	"delete_identity":               MCPScopeSettings,
	"delete_signature":              MCPScopeSettings,
	"delete_tag":                    MCPScopeSettings,
	"get_settings":                  MCPScopeSettings,
	"move_folder":                   MCPScopeSettings,
	"rename_folder":                 MCPScopeSettings,
	"rename_tag":                    MCPScopeSettings,
	"reorder_folders":               MCPScopeSettings,
	"save_identity":                 MCPScopeSettings,
	"save_signature":                MCPScopeSettings,
	"set_account_signatures":        MCPScopeSettings,
	"set_appearance":                MCPScopeSettings,
	"set_default_identity":          MCPScopeSettings,
	"set_folder_roles":              MCPScopeSettings,
	"set_shared_identity_enabled":   MCPScopeSettings,
	"subscribe_calendar":            MCPScopeSettings,
	"update_settings":               MCPScopeSettings,
}

// mcpToolListable says whether a token holding scopes, limited to some
// mailboxes or not, may call the tool named name.
func mcpToolListable(name string, scopes []string, limited bool) bool {
	scope, ok := mcpToolScopes[name]
	if !ok || !slices.Contains(scopes, scope) {
		return false
	}
	return !limited || !mcpScopeReachesEveryMailbox(scope)
}

// mcpListOnlyAllowedTools filters tools/list down to the calling token's tools.
// Calls stay checked by mcpBegin: this only decides what a client is shown.
func mcpListOnlyAllowedTools(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		list, ok := result.(*mcp.ListToolsResult)
		if err != nil || !ok || method != "tools/list" {
			return result, err
		}
		var scopes []string
		limited := false
		if extra := req.GetExtra(); extra != nil && extra.TokenInfo != nil {
			scopes = extra.TokenInfo.Scopes
			mailboxes, _ := extra.TokenInfo.Extra["mailboxes"].([]string)
			limited = mcpPolicyFrom(mailboxes).Limited()
		}
		shown := list.Tools[:0:0]
		for _, tool := range list.Tools {
			if mcpToolListable(tool.Name, scopes, limited) {
				shown = append(shown, tool)
			}
		}
		filtered := *list
		filtered.Tools = shown
		return &filtered, nil
	}
}
