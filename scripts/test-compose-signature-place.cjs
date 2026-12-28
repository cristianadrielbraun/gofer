// Checks where the signature goes when From changes: it takes the place of the
// one before, so what is written above it stays above.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '..', 'assets', 'js', 'app.js'), 'utf8')
function slice(from, to) {
  const start = source.indexOf(from)
  const end = source.indexOf(to, start)
  assert.ok(start >= 0 && end > start, `${from} not found`)
  return source.slice(start, end)
}

// As much of a page as the signature code needs: a list of blocks, each with
// a tag and its text. "P:Hello" is a paragraph, "P:" an empty one.
class Block {
  constructor(tagName, text) {
    Object.assign(this, { nodeType: 1, tagName, textContent: text, parentNode: null })
  }
  querySelector() { return null }
  setAttribute() {}
  getAttribute(name) { return name === 'data-gofer-signature' ? 'auto' : null }
  get previousSibling() { return this.parentNode.childNodes[this.index - 1] || null }
  get index() { return this.parentNode.childNodes.indexOf(this) }
  put(at, html) {
    const blocks = parse(html)
    blocks.forEach(block => { block.parentNode = this.parentNode })
    this.parentNode.childNodes.splice(at, 0, ...blocks)
  }
  insertAdjacentHTML(where, html) { this.put(this.index + (where === 'afterend' ? 1 : 0), html) }
  remove() { this.parentNode.childNodes.splice(this.index, 1); this.parentNode = null }
  set outerHTML(html) { this.put(this.index, html); this.remove() }
}
const parse = html => html.split('|').filter(Boolean).map(part => new Block(part.slice(0, part.indexOf(':')), part.slice(part.indexOf(':') + 1)))
class Holder {
  constructor() { this.childNodes = [] }
  set innerHTML(html) { this.childNodes = parse(html); this.childNodes.forEach(block => { block.parentNode = this }) }
  get firstChild() { return this.childNodes[0] || null }
  get firstElementChild() { return this.firstChild }
  get textContent() { return this.childNodes.map(block => block.textContent).join('') }
  insertBefore(block, before) {
    block.remove()
    block.parentNode = this
    this.childNodes.splice(before ? before.index : this.childNodes.length, 0, block)
  }
  insertAdjacentHTML(where, html) {
    const blocks = parse(html)
    blocks.forEach(block => { block.parentNode = this })
    this.childNodes.splice(where === 'afterbegin' ? 0 : this.childNodes.length, 0, ...blocks)
  }
  toString() { return this.childNodes.map(block => block.tagName + ':' + block.textContent).join('|') }
}

const context = vm.createContext({
  Node: { ELEMENT_NODE: 1 },
  document: { createElement: () => new Holder() },
  composeModeForForm: form => form.mode,
  composeFormat: () => 'html',
  composeSignatureHTML: sig => '|SIG:' + sig.id,
  existingComposeSignature: editor => editor.childNodes.find(block => block.tagName === 'SIG'),
  autoComposeSignatureWasEdited: block => block.textContent.endsWith('edited'),
  autoComposeSignatureSpacerHTML: () => 'P:|P:',
  autoComposeSignatureGapHTML: () => 'P:',
  placeComposeCursorBeforeSignature() {},
  syncComposeEditor() {},
  refreshComposeMacros() {},
  uploadComposeSignatureImages() {},
})
vm.runInContext(slice('// _removeAutoComposeSignature takes out', 'function syncComposeAccountItems('), context)
vm.runInContext(slice('// applyDefaultComposeSignature puts in', 'function applyDefaultComposeSignatureWhenReady('), context)
vm.runInContext(slice('// _composeQuoteStart is where', 'function insertComposeSignature('), context)
vm.runInContext(slice('function insertComposeSignatureWithPlacement(', 'function _composeDataURLFile('), context)

function compose(mode, html) {
  const editor = new Holder()
  editor.innerHTML = html
  const form = { mode, editor, querySelector: () => editor }
  context._rememberComposeQuoteStart(form)
  return form
}
const from = (form, id, placement = 'before') => context.insertComposeSignatureWithPlacement(form, { id }, 'auto', placement)
const write = (form, text) => { form.editor.childNodes[0].textContent = text }

// A new message: the text stays above the signature, and nothing is added to
// a message with nothing written.
const fresh = compose('new', '')
from(fresh, 'Alex')
assert.equal(String(fresh.editor), 'P:|P:|SIG:Alex')
from(fresh, 'Work')
assert.equal(String(fresh.editor), 'P:|P:|SIG:Work')
write(fresh, 'Hello')
from(fresh, 'Alex')
assert.equal(String(fresh.editor), 'P:Hello|P:|SIG:Alex')

// The sender before had no signature.
const unsigned = compose('new', 'P:Hello')
from(unsigned, 'Alex')
assert.equal(String(unsigned.editor), 'P:Hello|P:|SIG:Alex')

// A reply: under the text, above the quoted message.
const quoted = 'P:|P:Bo wrote:|BLOCKQUOTE:Lunch on Friday?'
const reply = compose('reply', quoted)
from(reply, 'Alex')
assert.equal(String(reply.editor), 'P:|P:|SIG:Alex|P:Bo wrote:|BLOCKQUOTE:Lunch on Friday?')
write(reply, 'Yes')
from(reply, 'Work')
assert.equal(String(reply.editor), 'P:Yes|P:|SIG:Work|P:Bo wrote:|BLOCKQUOTE:Lunch on Friday?')
const unsignedReply = compose('reply', quoted)
write(unsignedReply, 'Yes')
from(unsignedReply, 'Alex')
assert.equal(String(unsignedReply.editor), 'P:Yes|P:|SIG:Alex|P:Bo wrote:|BLOCKQUOTE:Lunch on Friday?')

// The next sender wants it on the other side of the quoted message.
from(reply, 'Alex', 'after')
assert.ok(String(reply.editor).startsWith('P:Yes|') && String(reply.editor).endsWith('BLOCKQUOTE:Lunch on Friday?|P:|P:|SIG:Alex'), String(reply.editor))
from(reply, 'Work', 'before')
assert.ok(String(reply.editor).startsWith('P:Yes|P:|SIG:Work|P:Bo wrote:'), String(reply.editor))

// A reopened draft doesn't know where its quoted message starts.
const draft = compose('new', 'P:Yes|P:|SIG:Alex|P:Bo wrote:|BLOCKQUOTE:Lunch on Friday?')
draft.mode = 'reply'
from(draft, 'Work')
assert.equal(String(draft.editor), 'P:Yes|P:|SIG:Work|P:Bo wrote:|BLOCKQUOTE:Lunch on Friday?')

// One changed by hand stays.
const edited = compose('new', 'P:Hello|P:|SIG:Alex edited')
assert.equal(from(edited, 'Work'), false)
assert.equal(String(edited.editor), 'P:Hello|P:|SIG:Alex edited')

// A sender with no signature: the one of the sender before goes, with the
// line above it, and comes back in the same place. A message that only opens
// keeps what it has, and so does one whose signatures couldn't be loaded.
async function withoutSignature() {
  let answer = { default_signature: null }
  context.composeSignatureCacheKey = () => 'key'
  context.composeSignaturePlacement = () => 'before'
  context.loadComposeSignatures = () => Promise.resolve(answer)
  const cases = [
    ['new', '', 'P:', 'P:|P:|SIG:Alex'],
    ['new', 'P:Hello', 'P:Hello', 'P:Hello|P:|SIG:Alex'],
    ['reply', quoted, quoted, 'P:|P:|SIG:Alex|P:Bo wrote:|BLOCKQUOTE:Lunch on Friday?'],
  ]
  for (const [mode, html, without, back] of cases) {
    const form = compose(mode, html)
    from(form, 'Work')
    const signed = String(form.editor)
    answer = { default_signature: null }
    await context.applyDefaultComposeSignature(form, true)
    assert.equal(String(form.editor), signed)
    answer = null
    await context.applyDefaultComposeSignature(form, true, true)
    assert.equal(String(form.editor), signed)
    answer = { default_signature: null }
    await context.applyDefaultComposeSignature(form, true, true)
    assert.equal(String(form.editor), without)
    answer = { default_signature: { id: 'Alex' } }
    await context.applyDefaultComposeSignature(form, true, true)
    assert.equal(String(form.editor), back)
  }
  answer = { default_signature: null }
  await context.applyDefaultComposeSignature(edited, true, true)
  assert.equal(String(edited.editor), 'P:Hello|P:|SIG:Alex edited')
}

withoutSignature().then(() => console.log('compose signature place ok'), err => { console.error(err); process.exit(1) })
