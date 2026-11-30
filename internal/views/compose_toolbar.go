package views

// composeFormats says in which formats a part of the compose toolbar shows.
// Markdown keeps the tools whose formatting it can write; plain text keeps
// only those that don't format.
type composeFormats int

const (
	// composeAllFormats parts show in plain text too: undo, the signature.
	composeAllFormats composeFormats = iota
	// composeMarkdownToo parts show in HTML and Markdown: bold, lists,
	// links, images, tables.
	composeMarkdownToo
	// composeHTMLOnly parts show in HTML alone: Markdown has no colors, text
	// sizes or alignment.
	composeHTMLOnly
)
