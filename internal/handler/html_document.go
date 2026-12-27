package handler

import (
	"strings"

	"golang.org/x/net/html"
)

// lowerASCII lowercases A to Z and leaves every other byte as it is, so a
// place found in the result is the same place in s. With strings.ToLower it
// isn't: some letters change size, and so do bytes that aren't UTF-8.
func lowerASCII(s string) string {
	lower := []byte(s)
	for i, c := range lower {
		if 'A' <= c && c <= 'Z' {
			lower[i] = c + ('a' - 'A')
		}
	}
	return string(lower)
}

// hasLeadingHTMLDoctype reports whether a full document starts with a doctype,
// allowing only comments and whitespace before it. Tokenizing avoids treating
// a doctype-like string inside a comment or style block as a real declaration.
func hasLeadingHTMLDoctype(document string) bool {
	tokenizer := html.NewTokenizer(strings.NewReader(document))
	for {
		tokenType := tokenizer.Next()
		switch tokenType {
		case html.ErrorToken:
			return false
		case html.CommentToken:
			continue
		case html.TextToken:
			text := strings.TrimPrefix(string(tokenizer.Text()), "\ufeff")
			if strings.TrimSpace(text) == "" {
				continue
			}
			return false
		case html.DoctypeToken:
			name := strings.Fields(tokenizer.Token().Data)
			return len(name) > 0 && strings.EqualFold(name[0], "html")
		default:
			return false
		}
	}
}
