// Checks that what a toolbar menu or a dialog puts in a message goes where
// the caret was: closing one gives the editor focus back with the caret at
// its start, which isn't a place anyone picked.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('function setActiveComposeEditor(')
const end = source.indexOf('function _escapeComposeHTML(', start)
assert.ok(start > 0 && end > start)

const text = {}
const elsewhere = {}
const range = (node, offset) => ({ startContainer: node, startOffset: offset, cloneRange() { return range(node, offset) } })
let selected = range(elsewhere, 0)
const selection = {
  get rangeCount() { return 1 },
  get anchorNode() { return selected.startContainer },
  getRangeAt: () => selected,
  removeAllRanges() {},
  addRange(next) { selected = next },
}
let answer
const context = vm.createContext({
  _activeComposeEditor: null,
  updateComposeToolbar: editor => context._saveComposeSelection(editor),
  window: { getSelection: () => selection, goferPrompt: options => new Promise(resolve => { answer = value => resolve([options, value]) }) },
})
vm.runInContext(source.slice(start, end), context)
const editor = {
  contains: node => node === editor || node === text,
  // As browsers do once the caret was outside.
  focus() { if (!editor.contains(selected.startContainer)) selected = range(text, 0); context.setActiveComposeEditor(editor) },
}
const place = () => [selected.startContainer === text, selected.startOffset]
const pick = offset => { selected = range(text, offset); context._saveComposeSelection(editor) }

;(async () => {
  // The first focus has no earlier place to keep.
  editor.focus()
  assert.equal(editor._composeRange.startOffset, 0)

  // A menu in the phone sheet takes the caret out of the message.
  pick(5)
  selected = range(elsewhere, 0)
  editor.focus()
  context._restoreComposeSelection(editor)
  assert.deepEqual(place(), [true, 5])

  // A place whose text is gone isn't kept.
  editor._composeRange = range({}, 9)
  selected = range(elsewhere, 0)
  editor.focus()
  assert.equal(editor._composeRange.startOffset, 0)

  // A dialog that closes focuses the editor before its answer comes, and the
  // browser tells that caret as a new selection.
  pick(7)
  selected = range(elsewhere, 0)
  const asked = context._composePrompt(editor, { title: 'Add a link' })
  editor.focus()
  context._saveComposeSelection(editor)
  assert.equal(editor._composeRange.startOffset, 0)
  answer('https://example.com')
  const [options, value] = await asked
  assert.deepEqual([options.title, value], ['Add a link', 'https://example.com'])
  editor.focus()
  context._restoreComposeSelection(editor)
  assert.deepEqual(place(), [true, 7])
  // The HTML link dialog and the date format one ask that way.
  assert.match(source.slice(source.indexOf('function composeCreateLink('), source.indexOf('function _composeMarkdownLink(')), /\n  _composePrompt\(editor, \{/)
  assert.match(source.slice(source.indexOf('function _askComposeDateFormat('), source.indexOf('function _showComposeDateSamples(')), /return _composePrompt\(editor, \{/)
  console.log('compose place ok')
})().catch(err => { console.error(err); process.exit(1) })
