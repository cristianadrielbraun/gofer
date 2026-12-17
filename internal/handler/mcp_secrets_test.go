package handler

import (
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// secretProps walks a decoded schema and reports, per property named
// password or smtp_password, whether it is marked writeOnly.
func secretProps(node any, path string, found map[string]bool) {
	switch v := node.(type) {
	case map[string]any:
		if props, ok := v["properties"].(map[string]any); ok {
			for name, child := range props {
				if m, ok := child.(map[string]any); ok && (name == "password" || name == "smtp_password") {
					wo, _ := m["writeOnly"].(bool)
					found[path+"/"+name] = wo
				}
				secretProps(child, path+"/"+name, found)
			}
		}
		for k, child := range v {
			if k != "properties" {
				secretProps(child, path+"/"+k, found)
			}
		}
	case []any:
		for _, child := range v {
			secretProps(child, path, found)
		}
	}
}

func TestMCPSecretsAreWriteOnly(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	_, all, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: MCPScopes})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, all)
	total := 0
	for _, tool := range mcpListedTools(t, session) {
		raw, _ := json.Marshal(tool.InputSchema)
		var schema any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		found := map[string]bool{}
		secretProps(schema, "", found)
		for path, writeOnly := range found {
			total++
			if !writeOnly {
				t.Errorf("%s: %s is not writeOnly", tool.Name, path)
			}
		}
		if tool.Name == "add_account" || tool.Name == "update_account" {
			if len(found) != 2 {
				t.Errorf("%s: found %d secret properties, want 2: %v", tool.Name, len(found), found)
			}
		}
	}
	if total < 4 {
		t.Errorf("found %d secret properties over all tools, want at least 4", total)
	}
}

type secretsNested struct {
	Inner struct {
		Deep struct {
			Password string `json:"password" jsonschema:"deep secret"`
			Other    string `json:"other"`
		} `json:"deep"`
	} `json:"inner"`
}

type secretsNone struct {
	Name string `json:"name" jsonschema:"a name"`
	N    int    `json:"n,omitempty"`
}

func TestMCPWriteOnlySecretsSchema(t *testing.T) {
	nested, err := mcpSecretSchema[secretsNested]()
	if err != nil {
		t.Fatal(err)
	}
	deep := nested.Properties["inner"].Properties["deep"]
	if !deep.Properties["password"].WriteOnly || deep.Properties["password"].Description != "deep secret" {
		t.Errorf("nested password: %+v", deep.Properties["password"])
	}
	if deep.Properties["other"].WriteOnly {
		t.Error("other must not be writeOnly")
	}

	plain, err := mcpSecretSchema[secretsNone]()
	if err != nil {
		t.Fatal(err)
	}
	want, err := jsonschema.For[secretsNone](&jsonschema.ForOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(plain)
	b, _ := json.Marshal(want)
	if string(a) != string(b) {
		t.Errorf("schema without a secret changed:\n%s\n%s", a, b)
	}
}
