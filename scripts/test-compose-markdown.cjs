// Markdown mode: compose writes HTML as Markdown when a message, signature
// or quote turns Markdown, keeping bold, links, lists and tables and
// escaping text so it reads as typed. A draft saved as text reopens in
// Markdown for someone who writes in it, and replies to plain text stay
// plain.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => {
  const from = source.indexOf(start)
  assert.ok(from >= 0, `${start} is missing`)
  const to = source.indexOf(end, from)
  assert.ok(to > from, `${end} is missing`)
  return source.slice(from, to)
}

// A small element tree with what the converter reads.
class Text {
  constructor(value) { this.nodeType = 3; this.nodeValue = value; this.parentNode = null }
  get textContent() { return this.nodeValue }
  get nextSibling() { return sibling(this) }
}
class Element {
  constructor(tag, attrs, children) {
    this.nodeType = 1
    this.tagName = tag.toUpperCase()
    this.attrs = attrs || {}
    this.childNodes = []
    this.parentNode = null
    for (const child of children) {
      const node = typeof child === 'string' ? new Text(child) : child
      node.parentNode = this
      this.childNodes.push(node)
    }
  }
  get firstChild() { return this.childNodes[0] || null }
  get nextSibling() { return sibling(this) }
  get children() { return this.childNodes.filter(n => n.nodeType === 1) }
  get textContent() { return this.childNodes.map(n => n.textContent).join('') }
  getAttribute(name) { return name in this.attrs ? String(this.attrs[name]) : null }
  hasAttribute(name) { return name in this.attrs }
  setAttribute(name, value) { this.attrs[name] = value }
  closest(tag) {
    for (let el = this; el && el.nodeType === 1; el = el.parentNode) if (el.tagName === tag.toUpperCase()) return el
    return null
  }
  querySelectorAll(tag) {
    const found = []
    const walk = el => el.children.forEach(child => { if (child.tagName === tag.toUpperCase()) found.push(child); walk(child) })
    walk(this)
    return found
  }
}
function sibling(node) {
  const list = node.parentNode ? node.parentNode.childNodes : []
  return list[list.indexOf(node) + 1] || null
}
const h = (tag, attrs, ...children) => {
  if (typeof attrs === 'string' || attrs instanceof Element) return new Element(tag, {}, [attrs, ...children])
  return new Element(tag, attrs, children)
}

const settings = {}
const context = vm.createContext({
  Node: { TEXT_NODE: 3, ELEMENT_NODE: 1 },
  window: { GoferSettings: { get: name => settings[name] } },
  GoferSettings: { get: name => settings[name] },
})
vm.runInContext([
  slice('var _COMPOSE_TEXT_BLOCK =', '// _composeNodeText turns compose markup'),
  slice('// Markdown mode puts an image in the message', 'function _composeHTMLMarkdown('),
  slice('function _composeKnownFormat(', 'function _applyComposeFormat('),
  slice('function _composeDraftHasMarkdownImages(', 'function _showComposeOptionalFields('),
  slice('function readComposeInlineImages(', 'function syncComposeInlineImageInputs('),
].join('\n'), context)
const markdown = node => context._composeNodeMarkdown(node).replace(/\n{3,}/g, '\n\n').replace(/^\n+/, '').replace(/\s+$/, '')

// Formatting keeps its marks.
assert.equal(markdown(h('div', h('div', 'Lunch on ', h('b', 'Friday'), '?'), h('div', h('i', 'Maybe '), h('s', 'noon'), ' ', h('u', 'sharp')))),
  'Lunch on **Friday**?\n*Maybe* ~~noon~~ <u>sharp</u>')
// A link keeps its address; one that shows its address is bare.
assert.equal(markdown(h('div', h('a', { href: 'https://example.com/menu' }, 'the menu'), ' or ', h('a', { href: 'mailto:alex@example.com' }, 'alex@example.com'))),
  '[the menu](https://example.com/menu) or alex@example.com')
assert.equal(markdown(h('div', h('a', { href: 'javascript:alert(1)' }, 'x'))), 'x')

// Text reads as typed: Markdown's marks in it are escaped.
assert.equal(markdown(h('div', h('div', '2 * 3 = 6 and [a] <b>'))), '2 \\* 3 = 6 and \\[a\\] \\<b>')
assert.equal(markdown(h('div', h('div', 'snake_case stays, _this_ does not'))), 'snake_case stays, \\_this\\_ does not')
assert.equal(markdown(h('div', h('div', '# not a heading'), h('div', '1. not a list'), h('div', '- nor this'), h('div', '--'))),
  '\\# not a heading\n1\\. not a list\n\\- nor this\n\\--')

// Lists, quotes and headings get an empty line around them, so the next
// line doesn't join them.
assert.equal(markdown(h('div', h('h2', 'Plan'), h('ul', h('li', 'Bread'), h('li', 'Cheese', h('ol', h('li', 'Brie'), h('li', 'Gouda')))), h('div', 'Thanks'))),
  '## Plan\n\n- Bread\n- Cheese\n  1. Brie\n  2. Gouda\n\nThanks')
assert.equal(markdown(h('div', h('blockquote', h('div', 'See you'), h('div', 'there')), h('div', 'Alex'))),
  '> See you\n> there\n\nAlex')
// A checklist item's box becomes a task's.
assert.equal(markdown(h('div', h('ul', h('li', '☐ Pack boots'), h('li', '☑ Book a table'), h('li', 'Bring a jacket')))),
  '- [ ] Pack boots\n- [x] Book a table\n- Bring a jacket')
// An indent, a borderless quote, keeps its text.
assert.equal(markdown(h('div', h('blockquote', { style: 'margin: 0 0 0 40px; border: none; padding: 0px;' }, 'Indented'))), 'Indented')

// Code keeps its text unescaped, in a fence longer than its backticks.
assert.equal(markdown(h('div', 'Run ', h('code', 'a*b'), ' now')), 'Run `a*b` now')
assert.equal(markdown(h('div', h('pre', 'x = ```\n*y*'))), '````\nx = ```\n*y*\n````')
assert.equal(markdown(h('div', h('div', 'Above'), h('hr', {}), h('div', 'Below'))), 'Above\n\n---\n\nBelow')

// A table's first row is its header; a | in a cell is escaped.
assert.equal(markdown(h('div', h('table', h('tbody', h('tr', h('td', 'Day'), h('td', 'Place')), h('tr', h('td', 'Friday'), h('td', 'Park | lake')))))),
  '| Day | Place |\n| --- | --- |\n| Friday | Park \\| lake |')

// A web image stays; an image sent with the message doesn't.
assert.equal(markdown(h('div', h('img', { src: 'https://example.com/map.png', alt: 'Map' }), h('img', { src: '/compose/attachments/1/preview' }))),
  '![Map](https://example.com/map.png)')

// The signature's place is marked, on a paragraph of its own.
const withSignature = context._composeNodeMarkdown(h('div', h('div', 'Hello'), h('div', { 'data-gofer-signature': 'auto' }, 'Alex')), '@@')
assert.equal(withSignature, 'Hello\n\n@@\n\n')

// Formats: an unknown one is HTML; text drafts reopen in Markdown only for
// someone who writes in it.
assert.equal(context._composeKnownFormat('markdown'), 'markdown')
assert.equal(context._composeKnownFormat('rtf'), '')
settings.compose_format = 'markdown'
assert.equal(context.composeDefaultFormat(), 'markdown')
assert.equal(context._composeValsFromDraft({ body: 'Pack **boots**' }).compose_format, 'markdown')
assert.equal(context._composeValsFromDraft({ body: 'Pack', html_body: '<p>Pack</p>' }).compose_format, 'html')
settings.compose_format = 'plain'
assert.equal(context._composeValsFromDraft({ body: 'Pack **boots**' }).compose_format, 'plain')
// A draft the server knows was written in Markdown, by its HTML, opens in
// Markdown whatever the default format.
assert.equal(context._composeValsFromDraft({ body: 'Pack **boots**', html_body: '<p>Pack <strong>boots</strong></p>', compose_format: 'markdown' }).compose_format, 'markdown')
settings.compose_format = 'nonsense'
assert.equal(context.composeDefaultFormat(), 'html')
assert.equal(context.composeDefaultTextFormat(), 'plain')

// A saved signature keeps a web image's address in data-remote-src; it
// stays a web image.
assert.equal(markdown(h('div', h('img', { src: '', 'data-remote-src': 'https://example.com/logo.png', alt: 'Logo' }))),
  '![Logo](https://example.com/logo.png)')

// A signature's own image is sent with the message under a Content-ID,
// the same one each time, and waits to be uploaded.
const dataSrc = 'data:image/png;base64,iVBORw0KGgo='
const signatureImage = markdown(h('div', h('img', { src: dataSrc, alt: 'Logo' })))
const signatureCID = signatureImage.match(/^!\[Logo\]\(cid:(signature-[a-z0-9]+@gofer)\)$/)[1]
assert.equal(markdown(h('div', h('img', { src: dataSrc }))), '![](cid:' + signatureCID + ')')
assert.equal(context._composeMarkdownPendingImages[signatureCID].src, dataSrc)

// An image inserted in HTML keeps its upload; a quoted one is left out.
const inserted = { 'data-compose-inline-image': '', 'data-attachment-id': 'up1', 'data-content-id': 'inline-up1@gofer', 'data-filename': 'map.png', 'data-content-type': 'image/png', 'data-size': '2048', 'data-preview-url': '/compose/attachments/up1/preview', src: '/compose/attachments/up1/preview' }
assert.equal(markdown(h('div', 'See ', h('img', { ...inserted, alt: 'map.png' }), h('img', { ...inserted, 'data-content-id': 'old@example.com', 'data-compose-inline-quoted': '' }))),
  'See ![map.png](cid:inline-up1@gofer)')
assert.equal(context._composeMarkdownImages['inline-up1@gofer'].id, 'up1')
assert.equal(context._composeMarkdownImages['old@example.com'], undefined)

// The image lines name their Content-IDs, each once, even with ] in the name.
assert.deepEqual(Array.from(context._composeMarkdownCIDs('![a \\] b](cid:one@gofer) and ![](cid:two@gofer)\n![again](cid:one@gofer) ![web](https://example.com/x.png)')),
  ['one@gofer', 'two@gofer'])
// Plain text drops the lines; its images are attachments.
assert.equal(context._composeStripMarkdownImages('Map:\n![map.png](cid:one@gofer)\nThanks'), 'Map:\nThanks')

// Markdown sends the uploads its lines name, and only those.
context.composeFormat = () => 'markdown'
context._composePlainBody = () => 'Here: ![map.png](cid:inline-up1@gofer) ![gone](cid:unknown@gofer)'
const form = { querySelector: () => ({}) }
assert.deepEqual(Array.from(context.readComposeInlineImages(form), att => att.content_id), ['inline-up1@gofer'])

// A text draft that names its inline images reopens in Markdown, which
// sends them, whatever format the person starts in.
settings.compose_format = 'plain'
const imageDraft = { body: 'Map: ![map.png](cid:inline-7@gofer)', inline_images: [{ id: 7, content_id: 'inline-7@gofer' }] }
assert.equal(context._composeValsFromDraft(imageDraft).compose_format, 'markdown')
assert.equal(context._composeValsFromDraft({ body: 'No images', inline_images: [{ id: 7, content_id: 'inline-7@gofer' }] }).compose_format, 'plain')

// Switching formats keeps the empty lines above the signature: the line a
// new message is written on, and the one between it and the signature.
vm.runInContext([
  slice('function _escapeComposeHTML(', 'function _sanitizeComposeImageStyle('),
  slice('// _composeNodeText turns compose markup', 'function _composeHTMLText('),
  slice('function autoComposeSignatureSpacerHTML(', 'function placeComposeCursorBeforeSignature('),
  slice('function insertComposeSignatureWithPlacement(', 'function _composeDataURLFile('),
  slice('function _switchComposeFormat(', 'function _finishComposeFormatSwitch('),
  slice('// _composeEditableCells gives', '// setComposeFormat switches'),
].join('\n'), context)
const signatureHTML = '<div data-gofer-signature="auto">Alex</div>'
const switched = []
Object.assign(context, {
  existingComposeSignature: editor => editor.children.find(child => child.hasAttribute('data-gofer-signature')) || null,
  _composeSignatureInFormat: () => signatureHTML,
  _composeSignatureUnedited: () => true,
  _composeCachedSignature: () => ({}),
  _composeInlineImagesToAttachments() {},
  _composeWithMacroWords: editor => ({ editor, words: [] }),
  _composeMacrosFromWords() {},
  _applyComposeFormat: (form, format) => switched.push(format),
  _finishComposeFormatSwitch() {},
  updateComposeSendState() {},
  _sanitizeComposeHTML: html => html,
  _composeHTMLForEditor: html => html,
  _showComposeMarkdownError: err => { throw err },
  // The server's Markdown, as far as these messages need it.
  _renderComposeMarkdown: text => Promise.resolve(text.trim().split(/\n\n+/).map(part => '<p>' + part + '</p>').join('')),
})
const formWith = editor => ({ dataset: {}, querySelector: () => editor })

context.composeFormat = () => 'html'
const fresh = h('div', h('p', { 'data-gofer-signature-cursor': 'true' }, h('br', {})), h('p', h('br', {})), h('div', { 'data-gofer-signature': 'auto' }, 'Alex'))
context._switchComposeFormat(formWith(fresh), 'markdown')
assert.equal(fresh.innerHTML, '<br><br>' + signatureHTML)
const written = h('div', h('p', 'Hello'), h('p', h('br', {})), h('div', { 'data-gofer-signature': 'auto' }, 'Alex'))
context._switchComposeFormat(formWith(written), 'markdown')
assert.equal(written.innerHTML, 'Hello<br><br>' + signatureHTML)

// Back to HTML, a message with nothing written gets its line to write on
// again, and written text keeps the empty line under it.
context.composeFormat = () => 'markdown'
const markdownFresh = h('div', h('br', {}), h('br', {}), h('div', { 'data-gofer-signature': 'auto' }, 'Alex'))
const markdownWritten = h('div', 'Hello', h('br', {}), h('br', {}), h('div', { 'data-gofer-signature': 'auto' }, 'Alex'))
context._switchComposeMarkdownToHTML(formWith(markdownFresh))
context._switchComposeMarkdownToHTML(formWith(markdownWritten))
// An empty table's cells get a line, as the editor's own tables have, so
// they can be clicked into and written in.
const table = '<table><tbody><tr><th style="border: 1px solid #d1d5db"></th><td>Day</td><td> </td></tr></tbody></table>'
context._renderComposeMarkdown = text => Promise.resolve(table + '<p>' + /GoferSignature\d+/.exec(text)[0] + '</p>')
const markdownTable = h('div', '|   | Day |   |', h('div', { 'data-gofer-signature': 'auto' }, 'Alex'))
context._switchComposeMarkdownToHTML(formWith(markdownTable))
setImmediate(() => {
  assert.equal(markdownFresh.innerHTML, context.autoComposeSignatureSpacerHTML() + signatureHTML)
  assert.equal(markdownWritten.innerHTML, '<p>Hello</p>' + context.autoComposeSignatureGapHTML() + signatureHTML)
  assert.equal(markdownTable.innerHTML, '<table><tbody><tr><th style="border: 1px solid #d1d5db"><br></th><td>Day</td><td><br></td></tr></tbody></table>' + signatureHTML)

  // A signature picked from the menu goes into a text editor as markup,
  // not typed as text, and into HTML with the editor's own insert.
  const inserted = []
  Object.assign(context, {
    composeSignatureHTML: () => signatureHTML,
    _restoreComposeSelection() {},
    _composeInsertHTMLAtSelection: (editor, html) => inserted.push('markup ' + html),
    syncComposeEditor() {},
    refreshComposeMacros() {},
    uploadComposeSignatureImages() {},
    document: { execCommand: (command, ui, html) => inserted.push(command + ' ' + html) },
  })
  const pickForm = { querySelector: () => ({ focus() {}, children: [] }) }
  for (const format of ['markdown', 'plain', 'html']) {
    context.composeFormat = () => format
    assert.equal(context.insertComposeSignatureWithPlacement(pickForm, {}, 'manual'), true)
  }
  assert.deepEqual(inserted, ['markup ' + signatureHTML, 'markup ' + signatureHTML, 'insertHTML ' + signatureHTML])
  assert.deepEqual(switched, ['markdown', 'markdown', 'html', 'html', 'html'])
  console.log('compose markdown ok')
})
