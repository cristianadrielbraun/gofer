package message

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/base"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/commonmark"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/strikethrough"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/table"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	goldmarkhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/util"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// RenderReaderMarkdown converts the reader's HTML to Markdown and renders it
// without raw HTML. The caller sanitizes the result and applies the reader's
// remote-image policy before returning it to the browser.
func RenderReaderMarkdown(bodyHTML string) (string, error) {
	doc, err := html.Parse(strings.NewReader(bodyHTML))
	if err != nil {
		return "", fmt.Errorf("parse reader HTML: %w", err)
	}

	// Keep image URLs out of Markdown syntax so the reader gets the same
	// attachment references and remote markers, including URL punctuation.
	images := make(readerMarkdownImages)
	for node := range doc.Descendants() {
		if node.Type != html.ElementNode || node.Namespace != "" || node.DataAtom != atom.Img {
			continue
		}
		id := "gofer-image-" + strconv.Itoa(len(images))
		image := &html.Node{Type: html.ElementNode, Data: "img", DataAtom: atom.Img}
		for _, attr := range node.Attr {
			switch attr.Key {
			case "alt", "src", remoteImageSrcAttr, removedImageSrcAttr:
				if attr.Namespace == "" {
					image.Attr = append(image.Attr, attr)
				}
			}
		}
		images[id] = image
		node.Attr = []html.Attribute{{Key: "src", Val: id}}
	}
	toMarkdown := converter.NewConverter(converter.WithPlugins(
		base.NewBasePlugin(),
		commonmark.NewCommonmarkPlugin(),
		strikethrough.NewStrikethroughPlugin(),
		table.NewTablePlugin(),
	))
	markdown, err := toMarkdown.ConvertNode(doc)
	if err != nil {
		return "", fmt.Errorf("convert reader HTML to Markdown: %w", err)
	}

	toHTML := goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithRendererOptions(
			goldmarkhtml.WithHardWraps(),
			renderer.WithNodeRenderers(util.Prioritized(images, 0)),
		),
	)
	var out bytes.Buffer
	if err := toHTML.Convert(markdown, &out); err != nil {
		return "", fmt.Errorf("render reader Markdown: %w", err)
	}
	return out.String(), nil
}

type readerMarkdownImages map[string]*html.Node

func (images readerMarkdownImages) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindImage, func(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		// Only original HTML images may become fetchable resources.
		if image := images[string(node.(*ast.Image).Destination)]; image != nil {
			return ast.WalkSkipChildren, html.Render(w, image)
		}
		_, err := w.Write(util.EscapeHTML(node.Text(source)))
		return ast.WalkSkipChildren, err
	})
}
