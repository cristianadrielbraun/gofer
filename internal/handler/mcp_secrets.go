package handler

import (
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpSecretNames are the input properties that carry a mailbox password.
var mcpSecretNames = map[string]bool{"password": true, "smtp_password": true}

// mcpSecretSchema infers T's input schema as the SDK would and marks every
// password property, at any depth, writeOnly, so a client that shows a tool
// call's arguments can mask them.
func mcpSecretSchema[T any]() (*jsonschema.Schema, error) {
	schema, err := jsonschema.For[T](&jsonschema.ForOptions{})
	if err != nil {
		return nil, err
	}
	markWriteOnly(schema)
	return schema, nil
}

func markWriteOnly(s *jsonschema.Schema) {
	if s == nil {
		return
	}
	for name, prop := range s.Properties {
		if mcpSecretNames[name] {
			prop.WriteOnly = true
		}
		markWriteOnly(prop)
	}
	markWriteOnly(s.Items)
	markWriteOnly(s.AdditionalProperties)
	for _, def := range s.Defs {
		markWriteOnly(def)
	}
}

// mcpSecretTool is the tool with its input schema inferred from T and its
// passwords marked writeOnly.
func mcpSecretTool[T any](tool *mcp.Tool) *mcp.Tool {
	schema, err := mcpSecretSchema[T]()
	if err != nil {
		panic(err)
	}
	tool.InputSchema = schema
	return tool
}
