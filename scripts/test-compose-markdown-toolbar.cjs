// Markdown mode's toolbar writes Markdown: bold, italics, strikethrough
// and underline go around the selection and come off when pressed again;
// headings, lists and quotes go at the start of the lines; code, lines,
// tables and links are written as Markdown. Text is written as «selected»
// or with ‸ at the caret.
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

const context = vm.createContext({ Node: { TEXT_NODE: 3, ELEMENT_NODE: 1 }, document: { addEventListener() {} } })
vm.runInContext([
  slice('var _COMPOSE_TEXT_BLOCK =', '// _composeNodeText turns compose markup'),
  slice('// _composeNodeText turns compose markup', 'function _composeHTMLText('),
  slice('function _composeMacroKnown(', 'function _composeMacros('),
  slice('var _COMPOSE_MACRO_CODES', '// _composeSignatureLinkCodes'),
  slice('function _composeMarkdownText(', 'var _COMPOSE_MARKDOWN_BLOCK'),
  slice('function _normalizeLinkAddress(', 'function pasteCalendarDescription('),
  slice("// Markdown mode's toolbar writes Markdown", 'function composeExec('),
  slice('// _composePastedLink is', 'function handleComposePaste('),
].join('\n'), context)

function parse(marked) {
  const caret = marked.indexOf('‸')
  if (caret >= 0) return { text: marked.replace('‸', ''), start: caret, end: caret }
  const start = marked.indexOf('«')
  const end = marked.indexOf('»') - 1
  return { text: marked.replace('«', '').replace('»', ''), start, end }
}
function show(text, start, end) {
  if (start === end) return text.slice(0, start) + '‸' + text.slice(start)
  return text.slice(0, start) + '«' + text.slice(start, end) + '»' + text.slice(end)
}
function apply(model, plan) {
  const change = context._composeMarkdownApply(model, plan)
  return change ? show(change.text, change.start, change.end) : show(model.text, model.start, model.end)
}
const run = (marked, command, value) => {
  const model = parse(marked)
  return apply(model, context._composeMarkdownPlan(model, command, value))
}

// Bold goes around the selection, inside its spaces, and comes off again,
// whether the selection is the text or a caret in it.
assert.equal(run('Lunch on «Friday»?', 'bold'), 'Lunch on **«Friday»**?')
assert.equal(run('Lunch on **«Friday»**?', 'bold'), 'Lunch on «Friday»?')
assert.equal(run('Lunch on **Fri‸day**?', 'bold'), 'Lunch on Fri‸day?')
assert.equal(run('Lunch «on Friday »?', 'bold'), 'Lunch **«on Friday** »?')
// A caret gets an empty pair to type in; pressing again takes it off.
assert.equal(run('Hi ‸', 'bold'), 'Hi **‸**')
assert.equal(run('Hi **‸**', 'bold'), 'Hi ‸')
assert.equal(run('Hi *‸*', 'italic'), 'Hi ‸')
assert.equal(run('Hi **‸**', 'italic'), 'Hi ***‸***')
// Each line is marked on its own.
assert.equal(run('«one\ntwo»', 'bold'), '**«one**\n**two»**')
assert.equal(run('**«one**\n**two»**', 'bold'), '«one\ntwo»')
// Italics inside bold, and either off again.
assert.equal(run('**«bold»**', 'italic'), '***«bold»***')
assert.equal(run('***«bold»***', 'italic'), '**«bold»**')
assert.equal(run('***«bold»***', 'bold'), '*«bold»*')
assert.equal(run('«gone»', 'strikeThrough'), '~~«gone»~~')
assert.equal(run('~~«gone»~~', 'strikeThrough'), '«gone»')
assert.equal(run('«sharp»', 'underline'), '<u>«sharp»</u>')
assert.equal(run('<u>sh‸arp</u>', 'underline'), 'sh‸arp')

// An escaped * marks nothing, and * needs text beside it.
assert.deepEqual(JSON.parse(JSON.stringify(context._composeMarkdownSpans('\\*not* 2 * 3 *yes*'))), [{ kind: 'em', open: [13, 14], close: [17, 18] }])
// Nothing is marked inside code.
assert.deepEqual(Array.from(context._composeMarkdownSpans('`a *b*` c'), span => span.kind), ['code'])

// Code within a line, in a fence longer than its backticks.
assert.equal(run('Run «a*b» now', 'formatBlock', 'pre'), 'Run `«a*b»` now')
assert.equal(run('Run `«a*b»` now', 'formatBlock', 'pre'), 'Run «a*b» now')
assert.equal(run('«a`b»', 'formatBlock', 'pre'), '``«a`b»``')
// Several lines become a code block, and a caret in it takes it off.
assert.equal(run('«x = 1\ny = 2»', 'formatBlock', 'pre'), '```\n«x = 1\ny = 2»\n```')
assert.equal(run('```\nx = ‸1\ny = 2\n```', 'formatBlock', 'pre'), 'x = ‸1\ny = 2')
assert.equal(run('Text\n‸', 'formatBlock', 'pre'), 'Text\n```\n‸\n```')

// Headings go at the start of the line, inside a quote's mark.
assert.equal(run('Pla‸n', 'heading', 2), '## Pla‸n')
assert.equal(run('## Pla‸n', 'heading', 3), '### Pla‸n')
assert.equal(run('### Pla‸n', 'heading', 0), 'Pla‸n')
assert.equal(run('> Pla‸n', 'heading', 2), '> ## Pla‸n')

// Lists: on the lines with text, switched between kinds, off again.
assert.equal(run('«Bread\nCheese»', 'insertUnorderedList'), '- «Bread\n- Cheese»')
assert.equal(run('- «Bread\n- Cheese»', 'insertUnorderedList'), '«Bread\nCheese»')
assert.equal(run('- «Bread\n- Cheese»', 'insertOrderedList'), '1. «Bread\n2. Cheese»')
assert.equal(run('«Bread\n\nCheese»', 'insertUnorderedList'), '- «Bread\n\n- Cheese»')
assert.equal(run('‸', 'insertUnorderedList'), '- ‸')
// Checklist: empty boxes on the lines, from bullets and numbers too, off
// again when all are tasks, ticked or not; the list buttons turn tasks
// into their own kind.
assert.equal(run('«Bread\nCheese»', 'checklist'), '- [ ] «Bread\n- [ ] Cheese»')
assert.equal(run('- «Bread\n1. Cheese»', 'checklist'), '- [ ] «Bread\n- [ ] Cheese»')
assert.equal(run('- [ ] «Bread\n- [x] Cheese»', 'checklist'), '«Bread\nCheese»')
assert.equal(run('- [ ] «Bread»', 'insertUnorderedList'), '- «Bread»')
assert.equal(run('- [x] «Bread»', 'insertOrderedList'), '1. «Bread»')
// Numbers go on from the item above.
assert.equal(run('1. Bread\n‸Cheese', 'insertOrderedList'), '1. Bread\n2. ‸Cheese')

// A quote takes in the empty lines between, so it stays one quote.
assert.equal(run('«See you\n\nthere»', 'formatBlock', 'blockquote'), '> «See you\n>\n> there»')
assert.equal(run('> «See you\n>\n> there»', 'formatBlock', 'blockquote'), '«See you\n\nthere»')

// Indenting nests a list item under the one before it; text stays.
assert.equal(run('- Bread\n- ‸Cheese', 'indent'), '- Bread\n  - ‸Cheese')
assert.equal(run('- Bread\n  - ‸Cheese', 'outdent'), '- Bread\n- ‸Cheese')
assert.equal(run('1. Bread\n2. ‸Cheese', 'indent'), '1. Bread\n   2. ‸Cheese')
assert.equal(run('- ‸Bread', 'indent'), '- ‸Bread')
assert.equal(run('Hello‸', 'indent'), 'Hello‸')

// A line keeps an empty line above it, so the text above doesn't become a
// heading; a table keeps one below too, with the caret in its first cell.
assert.equal(run('Text‸', 'insertHorizontalRule'), 'Text\n\n---\n‸')
assert.equal(run('Text‸\nMore', 'insertHorizontalRule'), 'Text\n\n---\n‸More')
assert.equal(run('Text‸', 'table', [2, 2]), 'Text\n\n| ‸  |   |\n|---|---|\n|   |   |\n\n')

// Clear formatting takes the marks off and keeps the text.
assert.equal(run('«**bold** and *it*»', 'removeFormat'), '«bold and it»')

// Links: the one the caret is in, never an image.
const linkModel = parse('See [the menu](https://example.com/me‸nu) now')
assert.deepEqual({ ...context._composeMarkdownLinkAt(linkModel) }, { start: 4, end: 40, label: 'the menu', address: 'https://example.com/menu' })
assert.equal(context._composeMarkdownLinkAt(parse('![map](cid:m‸ap@gofer)')), null)
// The dialog's answer becomes [text](address), or the address alone when
// the text is the address; removing a link keeps its text.
const pick = parse('the «menu»')
const answer = (...fields) => Object.assign(fields, { extra: false })
assert.equal(apply(pick, context._composeMarkdownLinkPlan(pick, null, 'menu', 'menu', answer('menu', 'example.com/menu'))), 'the [menu](https://example.com/menu)‸')
assert.equal(apply(pick, context._composeMarkdownLinkPlan(pick, null, 'menu', 'menu', answer('', 'alex@example.com'))), 'the alex@example.com‸')
const link = context._composeMarkdownLinkAt(linkModel)
assert.equal(apply(linkModel, context._composeMarkdownLinkPlan(linkModel, link, 'the menu', 'the menu', Object.assign([], { extra: true }))), 'See the menu‸ now')

// Enter goes on with a list: the same bullet, the next number with its own
// spacing, an empty task box, inside the same quote and at the same depth.
const enter = marked => {
  const model = parse(marked)
  const plan = context._composeMarkdownEnterPlan(model)
  return plan ? apply(model, plan) : 'line break'
}
assert.equal(enter('- Bread‸'), '- Bread\n- ‸')
assert.equal(enter('  * Brie‸'), '  * Brie\n  * ‸')
assert.equal(enter('1. Bread‸'), '1. Bread\n2. ‸')
assert.equal(enter('9)  Bread‸'), '9)  Bread\n10)  ‸')
assert.equal(enter('- [x] Pack boots‸'), '- [x] Pack boots\n- [ ] ‸')
assert.equal(enter('> - Bread‸'), '> - Bread\n> - ‸')
assert.equal(enter('> See you‸'), '> See you\n> ‸')
// In the middle of an item, the rest goes to the next one.
assert.equal(enter('- Bre‸ad'), '- Bre\n- ‸ad')
assert.equal(enter('- Bre«a»d'), '- Bre\n- ‸d')
// An empty item ends the list, and an empty quoted line a level of quote.
assert.equal(enter('- Bread\n- ‸'), '- Bread\n‸')
assert.equal(enter('- [ ] ‸'), '‸')
assert.equal(enter('> - ‸'), '> ‸')
assert.equal(enter('> ‸'), '‸')
assert.equal(enter('> > ‸'), '> ‸')
// Elsewhere, in the marker, and in code, Enter is a line break.
assert.equal(enter('Hello‸'), 'line break')
assert.equal(enter('-‸ Bread'), 'line break')
assert.equal(enter('```\n- a‸\n```'), 'line break')
assert.equal(enter('«- Bread\nMore»'), 'line break')

// The buttons show the marks and list the caret is in.
const active = marked => context._composeMarkdownActive(parse(marked))
assert.equal(active('**Fri‸day**').bold, true)
assert.equal(active('**Fri‸day**').italic, false)
assert.equal(active('***b‸i***').italic, true)
assert.equal(active('- Bre‸ad').insertUnorderedList, true)
assert.equal(active('1. Bre‸ad').insertOrderedList, true)
assert.equal(active('- [ ] Bre‸ad').checklist, true)
assert.equal(active('- [ ] Bre‸ad').insertUnorderedList, false)
assert.equal(active('[a](https://example.com‸)').link, true)

// The editor's text comes from text, <br>s and blocks as compose reads it,
// and each offset in it is a place in the editor.
class Text {
  constructor(value) { this.nodeType = 3; this.nodeValue = value; this.parentNode = null }
  get nextSibling() { return sibling(this) }
}
class Element {
  constructor(tag, children) {
    this.nodeType = 1
    this.tagName = tag.toUpperCase()
    this.childNodes = children.map(child => typeof child === 'string' ? new Text(child) : child)
    this.childNodes.forEach(child => { child.parentNode = this })
  }
  get firstChild() { return this.childNodes[0] || null }
  get nextSibling() { return sibling(this) }
  getAttribute() { return null }
  hasAttribute() { return false }
}
function sibling(node) {
  const list = node.parentNode ? node.parentNode.childNodes : []
  return list[list.indexOf(node) + 1] || null
}
const br = () => new Element('br', [])
const editor = new Element('div', ['Hello', br(), 'world\nagain', new Element('div', ['Alex', br(), 'Lunch\n']), new Element('div', ['Bye'])])
const model = context._composeTextPieces(editor)
assert.equal(model.text, context._composeNodeText(editor))
assert.equal(model.text, 'Hello\nworld\nagain\nAlex\nLunch\nBye\n')
const names = new Map([[editor, 'editor'], [editor.childNodes[3], 'Alex div'], [editor.childNodes[4], 'Bye div']])
const point = at => {
  const place = context._composeTextPoint(model, at)
  return [place.node.nodeType === 3 ? place.node.nodeValue : names.get(place.node), place.offset]
}
assert.deepEqual(point(0), ['Hello', 0])
// A <br>, and the line break before a block, are places between nodes.
assert.deepEqual(point(5), ['editor', 1])
assert.deepEqual(point(8), ['world\nagain', 2])
assert.deepEqual(point(17), ['editor', 3])
assert.deepEqual(point(18), ['Alex', 0])
assert.deepEqual(point(22), ['Alex div', 1])
// A block's own last line break isn't text; its line ends inside it.
assert.deepEqual(point(27), ['Lunch\n', 4])
assert.deepEqual(point(28), ['Alex div', 3])
assert.deepEqual(point(29), ['Bye', 0])
assert.deepEqual(point(33), ['editor', 5])

// A table put at the end of the signature goes in line by line, its line
// breaks as line breaks: typed as text, Chrome would split the signature
// into copies, and switching to HTML would find several signatures.
const typed = []
context.document = {
  queryCommandSupported: command => command === 'insertLineBreak',
  execCommand: (command, ui, value) => { typed.push(value == null ? command : command + ' ' + value); return true },
  createRange: () => ({ setStart() {}, setEnd() {} }),
}
context.window = { getSelection: () => ({ removeAllRanges() {}, addRange() {} }) }
const signed = new Element('div', ['Text', new Element('div', ['Alex'])])
const signedModel = context._composeTextPieces(signed)
signedModel.start = signedModel.end = 9
context._composeMarkdownReplace(signed, signedModel, context._composeMarkdownApply(signedModel, context._composeMarkdownPlan(signedModel, 'table', [2, 2])))
assert.deepEqual(typed, [
  'insertLineBreak', 'insertLineBreak',
  'insertText |   |   |', 'insertLineBreak',
  'insertText |---|---|', 'insertLineBreak',
  'insertText |   |   |', 'insertLineBreak',
])

// The keys: Enter goes on with a list, Tab and Shift+Tab move its items;
// elsewhere, with Shift+Enter, Ctrl, or while an input method is writing,
// the browser keeps the key.
const done = []
Object.assign(context, {
  composeExec: (editor, command) => done.push(command),
  _composeMarkdownReplace: (editor, model, change) => done.push(JSON.stringify(show(change.text, change.start, change.end))),
  updateComposeToolbar() {},
})
const press = (marked, key, extra) => {
  context._composeMarkdownModel = () => parse(marked)
  let kept = true
  const took = context._composeMarkdownKey({}, { key, ...extra, preventDefault() { kept = false } })
  assert.equal(took, !kept)
  return took
}
assert.equal(press('- Bre‸ad', 'Tab'), true)
assert.equal(press('- Bre‸ad', 'Tab', { shiftKey: true }), true)
assert.equal(press('Hello‸', 'Tab'), false)
assert.equal(press('- Bread‸', 'Enter'), true)
assert.equal(press('- Bread‸', 'Enter', { shiftKey: true }), false)
assert.equal(press('- Bread‸', 'Enter', { ctrlKey: true }), false)
assert.equal(press('- Bread‸', 'Enter', { isComposing: true }), false)
assert.equal(press('Hello‸', 'Enter'), false)
assert.deepEqual(done, ['indent', 'outdent', JSON.stringify('- Bread\n- ‸')])

// A paste is a link when it is one web or mail address and nothing else.
assert.equal(context._composePastedLink(' https://example.com/menu\n'), 'https://example.com/menu')
assert.equal(context._composePastedLink('www.example.com'), 'https://www.example.com')
assert.equal(context._composePastedLink('alex@example.com'), 'mailto:alex@example.com')
assert.equal(context._composePastedLink('See https://example.com/menu'), '')
assert.equal(context._composePastedLink('Lunch'), '')
assert.equal(context._composePastedLink('javascript:alert(1)'), '')

// Pasted over selected text, an address makes it a link: in Markdown
// around the text, not its spaces, keeping its marks, or changing the
// address of the link it is in; in HTML with the editor's own link.
const pasted = []
let selected = ''
Object.assign(context, {
  window: { getSelection: () => ({ rangeCount: 1, isCollapsed: !selected, toString: () => selected, collapseToEnd() { pasted.push('to the end') } }) },
  _composeFormatCommand: (editor, command, value) => pasted.push(command + ' ' + value),
  _composeFormFrom: editor => editor.form,
  composeFormat: form => form.format,
  _composeMarkdownReplace: (editor, model, change) => pasted.push(show(change.text, change.start, change.end)),
})
const menu = 'https://example.com/menu'
const paste = (format, marked, url = menu) => {
  const model = parse(marked)
  context._composeMarkdownModel = () => parse(marked)
  selected = model.text.slice(model.start, model.end)
  return context._composePasteLink({ form: { format } }, url)
}
assert.equal(paste('markdown', 'See «the menu» there'), true)
assert.equal(paste('markdown', 'See« the menu »there'), true)
assert.equal(paste('markdown', '«**menu**»'), true)
assert.equal(paste('markdown', '[the «menu»](https://example.com/old)'), true)
assert.equal(paste('html', 'See «the menu»'), true)
assert.deepEqual(pasted.splice(0), [
  'See [the menu](https://example.com/menu)‸ there',
  'See [the menu](https://example.com/menu)‸ there',
  '[**menu**](https://example.com/menu)‸',
  '[the menu](https://example.com/menu)‸',
  'createLink https://example.com/menu', 'to the end',
])
// With nothing selected, an address selected, lines in Markdown, or in
// plain text, the paste goes in as usual.
assert.equal(paste('markdown', 'See ‸'), false)
assert.equal(paste('markdown', '«https://example.com/old»'), false)
assert.equal(paste('markdown', '«one\ntwo»'), false)
assert.equal(paste('plain', 'See «the menu»'), false)
assert.deepEqual(pasted, [])

console.log('compose markdown toolbar ok')
