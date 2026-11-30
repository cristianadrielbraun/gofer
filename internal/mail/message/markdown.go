package message

import (
	"bytes"
	"fmt"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// The styles a Markdown table and quote get in the sent HTML. Mail apps
// show a bare table without borders, so the cells get the style the compose
// editor gives its own tables (COMPOSE_TABLE_CELL_STYLE in app.js),
// including its width, which keeps an empty cell from shrinking to nothing.
const (
	markdownTableStyle      = "border-collapse: collapse;"
	markdownTableCellStyle  = "border: 1px solid #d1d5db; padding: 4px 8px; min-width: 3em; vertical-align: top"
	markdownBlockquoteStyle = "margin: 0 0 0 0.8ex; border-left: 2px solid #d1d5db; padding-left: 1ex;"
	// A task's box stands in for its bullet, as in the compose editor's
	// checklists.
	markdownTaskItemStyle = "list-style-type: none"
)

var markdownRenderer = goldmark.New(
	// GitHub's additions: tables, strikethrough, bare links and task lists.
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithParserOptions(
		parser.WithASTTransformers(util.Prioritized(markdownEmailStyles{}, 100)),
	),
	goldmark.WithRendererOptions(
		// A line break stays a line break, as people expect in a message:
		// a signature's lines would otherwise run into one.
		html.WithHardWraps(),
		// HTML written in the Markdown is kept; RenderMarkdown sanitizes the
		// result as it does the rich editor's HTML.
		html.WithUnsafe(),
		renderer.WithNodeRenderers(util.Prioritized(markdownTaskBoxRenderer{}, 0)),
	),
)

// RenderMarkdown turns Markdown the user wrote into the HTML part of their
// message, cleaned as SanitizeOutgoingHTML cleans HTML from the rich
// editor. Text with no Markdown in it comes back as paragraphs, and an empty
// text as "".
func RenderMarkdown(src string) (string, error) {
	var out bytes.Buffer
	if err := markdownRenderer.Convert([]byte(src), &out); err != nil {
		return "", fmt.Errorf("render markdown: %w", err)
	}
	if bytes.TrimSpace(out.Bytes()) == nil {
		return "", nil
	}
	return string(bytes.TrimSpace(SanitizeOutgoingHTML(out.Bytes()))), nil
}

// markdownEmailStyles gives tables, quotes and tasks inline styles, as mail
// apps ignore a message's style sheet more often than its inline styles.
type markdownEmailStyles struct{}

func (markdownEmailStyles) Transform(doc *ast.Document, _ text.Reader, _ parser.Context) {
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node.(type) {
		case *east.Table:
			node.SetAttributeString("style", []byte(markdownTableStyle))
		case *east.TableCell:
			node.SetAttributeString("style", []byte(markdownTableCellStyle))
		case *ast.Blockquote:
			node.SetAttributeString("style", []byte(markdownBlockquoteStyle))
		case *ast.ListItem:
			if markdownIsTask(node) {
				node.SetAttributeString("style", []byte(markdownTaskItemStyle))
			}
		}
		return ast.WalkContinue, nil
	})
}

// markdownIsTask says whether a list item is a task: its text starts with
// a box, [ ] or [x].
func markdownIsTask(item ast.Node) bool {
	first := item.FirstChild()
	if first == nil {
		return false
	}
	_, ok := first.FirstChild().(*east.TaskCheckBox)
	return ok
}

// markdownTaskBoxRenderer writes a task list's boxes as the characters ☐
// and ☑: mail apps drop form fields, which would leave the list without
// them.
type markdownTaskBoxRenderer struct{}

func (markdownTaskBoxRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(east.KindTaskCheckBox, func(w util.BufWriter, _ []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if node.(*east.TaskCheckBox).IsChecked {
			_, _ = w.WriteString("\u2611 ")
		} else {
			_, _ = w.WriteString("\u2610 ")
		}
		return ast.WalkContinue, nil
	})
}
