package handler

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func mcpListedTools(t *testing.T, session *mcp.ClientSession) []*mcp.Tool {
	t.Helper()
	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return list.Tools
}

// mcpPlaceholderArgs fills a tool's required arguments with values of the
// right type, so a call gets past the schema to the tool itself.
func mcpPlaceholderArgs(t *testing.T, tool *mcp.Tool) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(tool.InputSchema)
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type any `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{}
	for _, name := range schema.Required {
		kind := schema.Properties[name].Type
		if kinds, ok := kind.([]any); ok && len(kinds) > 0 {
			kind = kinds[len(kinds)-1]
		}
		switch kind {
		case "integer", "number":
			args[name] = 1
		case "boolean":
			args[name] = false
		case "array":
			args[name] = []any{}
		case "object":
			args[name] = map[string]any{}
		default:
			args[name] = "x"
		}
	}
	return args
}

// mcpRegisteredTools is every tool the server has, as tools/list would show
// them without its filter by scope.
func mcpRegisteredTools(t *testing.T, h *Handler) []*mcp.Tool {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "gofer"}, nil)
	h.addMCPTools(server)
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := server.Connect(t.Context(), serverSide, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return mcpListedTools(t, session)
}

// Each tool has an entry in mcpToolScopes, and it must be the scope the tool
// itself asks for: a token holding every other scope is refused, naming that
// scope. A tool without an entry would never be listed.
func TestMCPToolScopesMatchTheTools(t *testing.T) {
	h, db, srv := mcpTestServer(t)
	tools := mcpRegisteredTools(t, h)
	var registered []string
	for _, tool := range tools {
		registered = append(registered, tool.Name)
	}
	var mapped []string
	for name := range mcpToolScopes {
		mapped = append(mapped, name)
	}
	slices.Sort(registered)
	slices.Sort(mapped)
	if !slices.Equal(registered, mapped) {
		t.Fatalf("tools registered %v\nmcpToolScopes %v", registered, mapped)
	}
	_, all, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: MCPScopes})
	if err != nil {
		t.Fatal(err)
	}
	if listed := mcpListedTools(t, mcpConnect(t, srv, all)); len(listed) != len(tools) {
		t.Fatalf("a token with every scope lists %d tools, want all %d", len(listed), len(tools))
	}

	sessions := map[string]*mcp.ClientSession{}
	for _, scope := range MCPScopes {
		others := slices.DeleteFunc(slices.Clone(MCPScopes), func(s string) bool { return s == scope })
		_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: others})
		if err != nil {
			t.Fatal(err)
		}
		sessions[scope] = mcpConnect(t, srv, secret)
	}
	for _, tool := range tools {
		scope := mcpToolScopes[tool.Name]
		result, err := sessions[scope].CallTool(t.Context(), &mcp.CallToolParams{Name: tool.Name, Arguments: mcpPlaceholderArgs(t, tool)})
		if err != nil {
			t.Fatalf("%s: %v", tool.Name, err)
		}
		if text := mcpResultText(result); !result.IsError || !strings.Contains(text, `"`+scope+`"`) {
			t.Errorf("%s without %s: %s", tool.Name, scope, text)
		}
	}
}

func TestMCPToolsListShowsOnlyTheTokensTools(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	reader := []string{MCPScopeMailRead}
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: reader})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range mcpListedTools(t, mcpConnect(t, srv, secret)) {
		if !slices.Contains(reader, mcpToolScopes[tool.Name]) {
			t.Errorf("a reading token lists %s (%s)", tool.Name, mcpToolScopes[tool.Name])
		}
	}

	_, limited, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: MCPScopes, Mailboxes: []string{mcpOwnMailboxKey("victim-account")}})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range mcpListedTools(t, mcpConnect(t, srv, limited)) {
		names[tool.Name] = true
		if mcpScopeReachesEveryMailbox(mcpToolScopes[tool.Name]) {
			t.Errorf("a limited token lists %s, which reaches every mailbox", tool.Name)
		}
	}
	for _, want := range []string{"list_messages", "send_message", "move_messages"} {
		if !names[want] {
			t.Errorf("a limited token with every scope does not list %s", want)
		}
	}
}

// get_send_status can cancel a waiting send, so it must not be marked
// read-only: some clients call read-only tools without asking first.
func TestMCPSendStatusIsNotReadOnly(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: MCPScopes})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range mcpListedTools(t, mcpConnect(t, srv, secret)) {
		if tool.Name == "get_send_status" {
			if tool.Annotations != nil && tool.Annotations.ReadOnlyHint {
				t.Fatal("get_send_status is marked read-only, but it can cancel a send")
			}
			return
		}
	}
	t.Fatal("get_send_status is not listed")
}
