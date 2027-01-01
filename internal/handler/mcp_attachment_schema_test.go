package handler

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// The argument that carries a file's bytes says so with JSON Schema's
// contentEncoding, so a client can fill it from a file instead of having a
// model write the base64. No other argument says it.
func TestMCPAttachmentBytesAreMarkedInToolsList(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: MCPScopes})
	if err != nil {
		t.Fatal(err)
	}
	tools, err := mcpConnect(t, srv, secret).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var walk func(path string, node any)
	walk = func(path string, node any) {
		switch v := node.(type) {
		case map[string]any:
			if encoding, ok := v["contentEncoding"].(string); ok {
				got[path] = encoding
			}
			for key, child := range v {
				walk(path+"/"+key, child)
			}
		case []any:
			for _, child := range v {
				walk(path+"/[]", child)
			}
		}
	}
	for _, tool := range tools.Tools {
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		walk(tool.Name, schema)
	}
	const property = "/properties/attachments/items/properties/content_base64"
	want := map[string]string{}
	for _, tool := range []string{"send_message", "save_draft", "reply_to_message", "forward_message"} {
		want[tool+property] = "base64"
	}
	if !maps.Equal(got, want) {
		t.Fatalf("contentEncoding is on %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
}
