package handler

import (
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpAttachmentTool is the tool with its input schema inferred from T, and the
// property that carries an attachment's bytes (mcpAttachmentIn's) marked with
// JSON Schema's contentEncoding, so a client can fill it from a file instead of
// having a model write the base64. It changes nothing in what the tool takes.
func mcpAttachmentTool[T any](tool *mcp.Tool) *mcp.Tool {
	schema, err := jsonschema.For[T](&jsonschema.ForOptions{})
	if err != nil {
		panic(err)
	}
	mcpEachProperty(schema, func(name string, prop *jsonschema.Schema) {
		if name == "content_base64" {
			prop.ContentEncoding = "base64"
		}
	})
	tool.InputSchema = schema
	return tool
}
