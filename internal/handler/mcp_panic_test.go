package handler

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A tool that panics fails its own call with an error; the server, which
// serves every user from one process, keeps answering.
func TestMCPToolPanicIsAToolError(t *testing.T) {
	h, _, _ := mcpTestServer(t)
	server := h.newMCPServer()
	mcp.AddTool(server, &mcp.Tool{Name: "panics"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
		panic("a bug in a tool")
	})
	mcp.AddTool(server, &mcp.Tool{Name: "answers"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "still here"}}}, struct{}{}, nil
	})
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "panics"})
	if err != nil || !result.IsError || strings.Contains(mcpResultText(result), "a bug in a tool") {
		t.Fatalf("panicking tool = %+v, %v", result, err)
	}
	result, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "answers"})
	if err != nil || result.IsError || mcpResultText(result) != "still here" {
		t.Fatalf("after the panic = %+v, %v", result, err)
	}
}
