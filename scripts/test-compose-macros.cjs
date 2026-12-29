// Macros in a message: they show the name and address in From, who is in To
// and Cc, the subject and the date it goes out, follow changes, go out as plain text, keep their places in a
// draft and through a change of format, and nothing else can become one.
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

class Node {
  static TEXT_NODE = 3
  static ELEMENT_NODE = 1
  parentNode = null
  get siblings() { return this.parentNode ? this.parentNode.childNodes : [this] }
  get nextSibling() { return this.siblings[this.siblings.indexOf(this) + 1] || null }
  get previousSibling() { return this.siblings[this.siblings.indexOf(this) - 1] || null }
  get nodeName() { return this.tagName || '#text' }
  contains(node) { for (; node; node = node.parentNode) if (node === this) return true; return false }
  remove() { if (this.parentNode) this.siblings.splice(this.siblings.indexOf(this), 1); this.parentNode = null }
}
class Text extends Node {
  nodeType = 3
  constructor(value) { super(); this.nodeValue = value }
  get textContent() { return this.nodeValue }
  cloneNode() { return new Text(this.nodeValue) }
  splitText(at) {
    const rest = new Text(this.nodeValue.slice(at))
    this.nodeValue = this.nodeValue.slice(0, at)
    rest.parentNode = this.parentNode
    this.siblings.splice(this.siblings.indexOf(this) + 1, 0, rest)
    return rest
  }
}
class Element extends Node {
  nodeType = 1
  constructor(tag, attrs = {}, children = []) {
    super()
    this.tagName = tag.toUpperCase()
    this.attrs = { ...attrs }
    this.childNodes = []
    this.append(children)
  }
  append(children) {
    for (const child of children) {
      const node = child instanceof Node ? child : new Text(child)
      node.parentNode = this
      this.childNodes.push(node)
    }
  }
  get firstChild() { return this.childNodes[0] || null }
  get lastChild() { return this.childNodes.at(-1) || null }
  get textContent() { return this.childNodes.map(child => child.textContent).join('') }
  set textContent(value) { this.childNodes = []; if (value) this.append([String(value)]) }
  getAttribute(name) { return name in this.attrs ? this.attrs[name] : null }
  setAttribute(name, value) { this.attrs[name] = String(value) }
  hasAttribute(name) { return name in this.attrs }
  removeAttribute(name) { delete this.attrs[name] }
  toggleAttribute(name, on) { if (on) this.attrs[name] = ''; else delete this.attrs[name] }
  matches(selector) {
    if (selector === 'a[href]') return this.tagName === 'A' && 'href' in this.attrs
    if (selector === 'a[data-gofer-macro-href]') return this.tagName === 'A' && 'data-gofer-macro-href' in this.attrs
    if (selector === 'div' || selector === 'img') return this.tagName === selector.toUpperCase()
    if (selector === 'pre') return this.tagName === 'PRE'
    if (selector === 'code') return this.tagName === 'CODE'
    const attr = selector.match(/^\[([\w-]+)\]$/)
    assert.ok(attr, 'unknown selector ' + selector)
    return attr[1] in this.attrs
  }
  closest(selector) { return this.matches(selector) ? this : this.parentNode && this.parentNode.closest(selector) }
  querySelectorAll(selector) {
    return this.childNodes.flatMap(child => child.nodeType === 1 ? [...(child.matches(selector) ? [child] : []), ...child.querySelectorAll(selector)] : [])
  }
  insertBefore(node, before) { node.remove(); node.parentNode = this; this.childNodes.splice(before ? this.childNodes.indexOf(before) : this.childNodes.length, 0, node) }
  appendChild(node) { this.insertBefore(node, null) }
  replaceChild(put, old) { put.parentNode = this; this.childNodes[this.childNodes.indexOf(old)] = put }
  cloneNode() { return new Element(this.tagName, this.attrs, this.childNodes.map(child => child.cloneNode(true))) }
  get innerHTML() {
    return this.childNodes.map(child => child.nodeType === 3 ? child.nodeValue
      : `<${child.tagName.toLowerCase()}${Object.entries(child.attrs).map(([name, value]) => ` ${name}="${value}"`).join('')}>${child.innerHTML}</${child.tagName.toLowerCase()}>`).join('')
  }
  set innerHTML(html) {
    this.childNodes = []
    let at = this
    for (const [, close, tag, attrs, text] of html.matchAll(/<(\/?)(\w+)([^>]*)>|([^<]+)/g)) {
      if (text) at.append([text])
      else if (close) at = at.parentNode
      else {
        const child = new Element(tag, Object.fromEntries([...attrs.matchAll(/ ([\w-]+)="([^"]*)"/g)].map(match => [match[1], match[2]])))
        at.append([child])
        at = child
      }
    }
  }
}
class Template extends Element {
  constructor() { super('template'); this.content = new Element('content') }
  get innerHTML() { return this.content.innerHTML }
  set innerHTML(html) { this.content.innerHTML = html }
}
const h = (tag, attrs, ...children) => new Element(tag, attrs, children)
const macro = (kind, text) => h('data', { 'data-gofer-macro': kind }, text)
// Macros are shown as ⟨text⟩.
const show = node => node.nodeType === 3 ? node.nodeValue
  : node.hasAttribute('data-gofer-macro') ? '⟨' + node.textContent + '⟩'
  : node.childNodes.map(show).join('') + (/^(DIV|P)$/.test(node.tagName) && node.parentNode ? '\n' : '')

const status = []
const context = vm.createContext({
  Node,
  window: {},
  document: { createElement: tag => tag === 'template' ? new Template() : new Element(tag) },
  existingComposeSignature: editor => editor.querySelectorAll('[data-gofer-signature]')[0] || null,
  _composeSignatureUnedited: node => node.getAttribute('data-signature-html') === node.innerHTML,
  goferT: (key, params) => ({ 'js.compose.macro.name': 'Your name', 'js.compose.macro.address': 'Your address', 'js.compose.macro.date': 'Date', 'js.compose.macro.to': 'To', 'js.compose.macro.cc': 'Cc', 'js.compose.macro.subject': 'Subject' })[key] || `${key} ${params && params.macro}`,
  goferDates: {
    date: (date, zone) => date.toISOString().slice(0, 10) + (zone === 'UTC' ? '' : ' ' + zone),
    longDate: date => 'long ' + date.toISOString().slice(0, 10),
    dateTime: date => date.toISOString().slice(0, 16),
    time: date => date.toISOString().slice(11, 16),
    format: (date, format) => date.toISOString().slice(0, 10) + ' as ' + format,
  },
  getGoferTimezone: () => 'UTC',
  composeFormat: form => form.format,
  composeOneTimeActive: form => !!form.oneTime,
  composeOneTimeRow: form => ({ querySelector: selector => ({ value: selector.includes('name') ? form.oneTime.name : form.oneTime.email }) }),
  composeIdentityID: form => form.identity || '',
  syncComposeEditor: () => { context.synced++ },
  showSendStatus: (state, text) => status.push(state + ': ' + text),
  synced: 0,
})
vm.runInContext([
  slice('// A macro is a piece of the message', '// Plain text mode writes the message as text alone'),
  slice('var _COMPOSE_TEXT_BLOCK =', 'function _composeHTMLText('),
  slice('function _composeMarkdownText(', '// _composeTableMarkdown writes'),
  slice('function _composeTextPieces(', '// _composeMarkdownModel is'),
  slice('function _composeRecipientEmail(', 'function _isComposeRecipientValid('),
  slice('function _scanComposeRecipients(', '// _composeRecipientHasSeparator says'),
  slice('function _composeRecipientValueInput(', 'function _makeComposeRecipientChip('),
].join('\n'), context)

const accounts = [
  { accountId: 'home', accountName: 'Alex Example', accountEmail: 'alex@example.com' },
  { accountId: 'home', identityId: 'club', identityName: 'Alex (Chess_Club)', identityEmail: 'chess_club_@example.org' },
  { accountId: 'home', identityId: 'desk', identityName: 'Alex', identityEmail: 'alex@example.org', identityReplyTo: '"Desk, Front" <desk@example.org>, team@example.org' },
  { accountId: 'work', accountName: '', accountEmail: 'work@example.net' },
]
const formWith = (editor, more = {}) => ({
  format: 'html', account: 'home', dataset: {},
  fields: {},
  querySelector(selector) {
    if (selector === '[data-compose-editor]') return editor
    const name = selector.match(/^input\[name="(\w+)"\]$/)[1]
    assert.notEqual(name, 'bcc', 'who is in Bcc is never read')
    return name === 'account_id' ? { value: this.account } : name in this.fields ? this.fields[name] : null
  },
  original: { hidden: true },
  querySelectorAll(selector) { return selector === '[data-compose-original-item]' ? [this.original] : accounts.map(dataset => ({ dataset })) },
  ...more,
})
const day = new Date('2026-12-28T10:00:00Z')

// They follow From: the account, an identity, or one typed for this message.
let editor = h('div', {}, h('p', {}, 'Regards, ', macro('name', ''), ' (', macro('address', ''), ')'), h('p', {}, macro('date', '')))
let form = formWith(editor)
context.refreshComposeMacros(form, day)
assert.equal(show(editor), 'Regards, ⟨Alex Example⟩ (⟨alex@example.com⟩)\n⟨2026-12-28⟩\n')
assert.equal(context.synced, 1)
context.refreshComposeMacros(form, day)
assert.equal(context.synced, 1, 'nothing changed')
form.identity = 'club'
context.refreshComposeMacros(form, day)
assert.equal(show(editor), 'Regards, ⟨Alex (Chess_Club)⟩ (⟨chess_club_@example.org⟩)\n⟨2026-12-28⟩\n')
form.oneTime = { name: ' Sales ', email: 'sales@example.com' }
context.refreshComposeMacros(form, day)
assert.equal(show(editor), 'Regards, ⟨Sales⟩ (⟨sales@example.com⟩)\n⟨2026-12-28⟩\n')

// A scheduled message that is edited keeps the day it goes out.
const later = new Date(Date.now() + 3 * 864e5)
form.dataset.composeScheduledFor = later.toISOString()
context.refreshComposeMacros(form)
assert.ok(show(editor).endsWith(`⟨${later.toISOString().slice(0, 10)}⟩\n`))
form.dataset.composeScheduledFor = '2020-01-01T00:00:00Z'
context.refreshComposeMacros(form)
assert.ok(show(editor).endsWith(`⟨${new Date().toISOString().slice(0, 10)}⟩\n`))

// Without a name, the macro says so, and the message doesn't go out until
// there is one, or the macro is gone.
form = formWith(editor, { account: 'work' })
assert.equal(context.readyComposeMacros(form, day), false)
assert.deepEqual(status, ['failed: js.compose.macro.empty Your name'])
assert.equal(show(editor), 'Regards, ⟨[Your name]⟩ (⟨work@example.net⟩)\n⟨2026-12-28⟩\n')
form.account = 'home'
assert.equal(context.readyComposeMacros(form, day), true)
assert.equal(status.length, 1)

// To and Cc name everyone there, by the address when there is no name. They
// and the subject follow their fields.
const wrote = h('div', {}, h('p', {}, 'Hi ', macro('to', ''), '!'), h('p', {}, 'Copy: ', macro('cc', '')), h('p', {}, 'About ', macro('subject', '')))
form = formWith(wrote, { fields: { to: { value: '' }, cc: { value: '' }, subject: { value: '' } } })
const emptyOnes = () => wrote.querySelectorAll('[data-compose-macro-empty]').map(node => node.getAttribute('data-gofer-macro'))
context.refreshComposeMacros(form, day)
assert.equal(show(wrote), 'Hi ⟨[To]⟩!\nCopy: ⟨[Cc]⟩\nAbout ⟨[Subject]⟩\n')
assert.deepEqual(emptyOnes(), ['to', 'cc', 'subject'])
const pick = (name, ...values) => context._syncComposeRecipientField({
  dataset: { recipientName: name },
  closest: () => form,
  querySelectorAll: () => values.map(value => ({ dataset: { value } })),
})
pick('to', 'Sam  Example <sam@example.com>', '"Example, Kim \\"K\\"" <kim@example.com>', 'Lee@example.com', '<jo@example.com>', '"a, b"@example.com')
assert.equal(show(wrote.childNodes[0]), 'Hi ⟨Sam Example, Example, Kim "K", Lee@example.com, jo@example.com, "a, b"@example.com⟩!\n')
pick('to', 'Sam Example <sam@example.com>')
form.fields.subject.value = '  Lunch on\tFriday? '
context.refreshComposeMacros(form, day)
assert.equal(show(wrote), 'Hi ⟨Sam Example⟩!\nCopy: ⟨[Cc]⟩\nAbout ⟨Lunch on Friday?⟩\n')
// One that is still empty stops the message. Only then is it a problem to
// mark, until it is filled in.
status.length = 0
assert.equal(form.dataset.composeMacrosRefused, undefined)
assert.equal(context.readyComposeMacros(form, day), false)
assert.deepEqual(status, ['failed: js.compose.macro.empty_field Cc'])
assert.equal(form.dataset.composeMacrosRefused, 'true')
pick('cc', 'kim@example.com')
assert.equal(show(wrote.childNodes[1]), 'Copy: ⟨kim@example.com⟩\n')
assert.equal(form.dataset.composeMacrosRefused, undefined)
assert.equal(context.readyComposeMacros(form, day), true)
pick('cc')
assert.deepEqual(emptyOnes(), ['cc'])
assert.equal(form.dataset.composeMacrosRefused, undefined)
// In Markdown a name is still only a name.
form.format = 'markdown'
pick('to', 'Sam *Star* <sam@example.com>')
assert.equal(show(wrote.childNodes[0]), 'Hi ⟨Sam \\*Star\\*⟩!\n')
// A signature can have them, and a draft keeps them.
assert.equal(show(Object.assign(h('div', {}), { innerHTML: context._composeSignatureMacros('{{to}} {{cc}} {{subject}} {{bcc}}') })), '⟨To⟩ ⟨Cc⟩ ⟨Subject⟩ {{bcc}}')
const addressed = h('div', {}, h('p', {}, 'Hi ', macro('to', 'Sam Example'), ', ', macro('subject', 'Lunch')))
const readdressed = h('div', {}, h('p', {}, 'Hi Sam Example, Lunch'))
context._restoreComposeMacros(readdressed, context._composeMacroState(addressed))
assert.equal(show(readdressed), show(addressed))
// To and Cc together name everyone once, never anyone in Bcc.
const everyone = h('div', {}, macro('recipients', ''))
form = formWith(everyone, { fields: { to: { value: 'Sam Example <sam@example.com>, kim@example.com' }, cc: { value: 'Lee <lee@example.com>, "Sam E." <SAM@example.com>' } } })
context.refreshComposeMacros(form, day)
assert.equal(show(everyone), '⟨Sam Example, kim@example.com, Lee⟩')
form.fields = { to: { value: '' }, cc: { value: '' } }
status.length = 0
assert.equal(context.readyComposeMacros(form, day), false)
assert.match(status[0], /^failed: js\.compose\.macro\.empty_recipients /)

// Where replies go: the identity's own address for them, or else From.
const replies = h('div', {}, macro('reply_to', ''))
for (const [more, want] of [[{ identity: 'desk' }, 'desk@example.org, team@example.org'], [{ identity: 'club' }, 'chess_club_@example.org'], [{}, 'alex@example.com'], [{ oneTime: { name: 'Sales', email: 'sales@example.com' } }, 'sales@example.com']]) {
  context.refreshComposeMacros(formWith(replies, more), day)
  assert.equal(show(replies), `⟨${want}⟩`)
}

// Who wrote the message a reply or forward is about. A draft keeps it, also
// without a macro and when another app changed its text.
const answer = h('div', {}, 'Thanks ', macro('original_sender', ''))
form = formWith(answer)
context._setComposeOriginal(form, { name: 'Kim  Example', address: 'kim@example.com' })
assert.equal(form.original.hidden, false)
context.refreshComposeMacros(form, day)
assert.equal(show(answer), 'Thanks ⟨Kim Example⟩')
const kim = context._composeOriginalFromState(context._composeMacroState(h('div', {}, 'Hi'), form._composeOriginal))
assert.deepEqual({ ...kim }, { name: 'Kim  Example', address: 'kim@example.com' })
context._setComposeOriginal(form, { address: 'kim@example.com' })
context.refreshComposeMacros(form, day)
assert.equal(show(answer), 'Thanks ⟨kim@example.com⟩')
// A message of its own has none: the menu leaves it out, and one from a
// signature stops it.
for (const none of [null, undefined, { name: '', address: '' }, context._composeOriginalFromState('{'), context._composeOriginalFromState('')]) {
  context._setComposeOriginal(form, none)
  assert.equal(form.original.hidden, true)
}
status.length = 0
assert.equal(context.readyComposeMacros(form, day), false)
assert.match(status[0], /^failed: js\.compose\.macro\.empty_original /)
assert.equal(context._composeMacroState(h('div', {}, 'Hi'), form._composeOriginal), '')
assert.match(slice('function composeValuesFromSource(', 'function focusComposePrefill('), /_original: \{ name: source\.from_name \|\| "", address: source\.from_email \|\| "" \}/)
const filled = slice('function _writeComposeFormValues(', 'function expandToPane(')
assert.ok(filled.indexOf('_setComposeOriginal(form, vals._original || ') > 0 && filled.indexOf('_setComposeOriginal(') < filled.indexOf('_setComposeEditorValue('))

// Every macro in the menus is one Gofer knows, with a code for signatures.
const menu = fs.readFileSync(path.join(__dirname, '../internal/views/compose.templ'), 'utf8').match(/templ composeMacroItems\([^]*?\n}\n/)[0]
const kinds = [...menu.matchAll(/","\$this","(\w+)"\]`|@composeDateMacroItem\(action, "(\w+)"/g)].map(match => match[1] || match[2])
assert.ok(menu.includes('"$this","date+"]'), 'and one that asks for a format')
assert.deepEqual([...kinds].sort(), Object.values(context._COMPOSE_MACRO_CODES).sort())
const goKinds = fs.readFileSync(path.join(__dirname, '../internal/handler/compose_macros.go'), 'utf8').match(/composeMacroKinds = map\[string\]bool\{([^}]*)\}/)[1]
assert.deepEqual([...goKinds.matchAll(/"(\w+)"/g)].map(match => match[1]).sort(), [...kinds].sort())

// Dates come in a few kinds, or in a format of the person's own, which is
// part of the macro, so a draft and a change of format keep it.
const when = h('div', {}, macro('date_long', ''), ', ', macro('date_time', ''), ', ', macro('time', ''), ', ', macro('date+%d.%m.%Y', ''))
context.refreshComposeMacros(formWith(when), day)
const shownDates = '⟨long 2026-12-28⟩, ⟨2026-12-28T10:00⟩, ⟨10:00⟩, ⟨2026-12-28 as %d.%m.%Y⟩'
assert.equal(show(when), shownDates)
assert.equal(context._makeComposeMacro('date+%Y', '').getAttribute('title'), 'Date')
const later2 = h('div', {}, when.textContent)
context._restoreComposeMacros(later2, context._composeMacroState(when))
assert.equal(show(later2), shownDates)
context.refreshComposeMacros(formWith(later2), new Date('2027-01-02T08:15:00Z'))
assert.equal(show(later2), '⟨long 2027-01-02⟩, ⟨2027-01-02T08:15⟩, ⟨08:15⟩, ⟨2027-01-02 as %d.%m.%Y⟩')
for (const [value, want] of [[' %Y-%m\u00a0%d ', '%Y-%m %d'], ['{{%H}}', '%H'], ['  ', ''], [null, ''], ['x'.repeat(200), 'x'.repeat(100)]]) assert.equal(context._composeDateFormat(value), want)
for (const kind of ['date+', 'date+ %Y', 'date+{%Y}', 'date+' + 'x'.repeat(101), 'time+%H', 'toString', '']) assert.equal(context._composeMacroKnown(kind), false, kind)
// In a signature the format is in the code.
const datedSignature = h('div', {})
datedSignature.innerHTML = context._composeSignatureMacros('{{date-long}} {{date-time}} {{time}} {{date+%Y-%m-%d\u00a0%H:%M}} {{date+ }} {{date-other}}')
assert.deepEqual(datedSignature.querySelectorAll('[data-gofer-macro]').map(node => node.getAttribute('data-gofer-macro')), ['date_long', 'date_time', 'time', 'date+%Y-%m-%d %H:%M', 'date'])
assert.ok(datedSignature.textContent.endsWith('{{date-other}}'))
assert.equal(context._composeMacroCode('date+%Y'), 'date+%Y')
assert.equal(context._composeMacroCode('date_long'), 'date-long')

// Typing the subject is what updates it, and without anyone to send to, that
// is what the message says, not that To is empty.
assert.match(source, /if \(event\.target\.name === "subject"\) refreshComposeMacros\(form\)\n  _markComposeDirty\(form\)/)
for (const [from, to] of [['function sendCompose(', 'function prepareComposeSchedule('], ['function scheduleCompose(', 'function composeAddress(']]) {
  const code = slice(from, to)
  assert.ok(code.indexOf('composeHasRecipients(form)') > 0 && code.indexOf('composeHasRecipients(form)') < code.indexOf('readyComposeMacros('))
}

// A mail link around an address follows it; one with its own text doesn't.
const linked = h('div', {}, h('a', { href: 'mailto:alex@example.com' }, macro('address', 'alex@example.com')), h('a', { href: 'mailto:alex@example.com' }, 'Write to ', macro('address', 'alex@example.com')))
context.refreshComposeMacros(formWith(linked, { account: 'work' }), day)
assert.deepEqual(linked.childNodes.map(link => link.getAttribute('href')), ['mailto:work@example.net', 'mailto:alex@example.com'])

// Only Gofer's kinds are macros.
const odd = h('div', {}, macro('bcc', 'kim@example.com'))
assert.equal(context._composeMacros(odd).length, 0)
context.refreshComposeMacros(formWith(odd), day)
assert.equal(odd.textContent, 'kim@example.com')

// A draft keeps the places of its macros. Its text comes back in other
// pieces and with other spaces, and the macros are found again.
const written = h('div', {}, h('p', {}, 'Alex Example wrote this. ', h('b', {}, macro('name', 'Alex Example')), ', ', macro('date', '2026-12-28'), macro('name', 'Alex Example')))
const saved = context._composeMacroState(written)
assert.deepEqual(JSON.parse(saved).items, [{ kind: 'name', at: 21, length: 11 }, { kind: 'date', at: 33, length: 10 }, { kind: 'name', at: 43, length: 11 }])
let opened = h('div', {}, h('p', {}, 'Alex Example  wrote this.\n', h('b', {}, 'Alex\u00a0Example'), ', 2026-12-28Alex Example'))
context._restoreComposeMacros(opened, saved)
assert.equal(show(opened), 'Alex Example  wrote this.\n⟨Alex\u00a0Example⟩, ⟨2026-12-28⟩⟨Alex Example⟩\n')
assert.equal(context._composeMacroState(opened), saved)
assert.equal(opened.querySelectorAll('[data-gofer-macro]')[0].getAttribute('contenteditable'), 'false')
// Changed anywhere by another app, or with nothing saved, it's all text.
for (const [text, state] of [['Alex Example wrote that. Alex Example, 2026-12-28Alex Example', saved], ['Alex Example wrote this. Alex Example, 2026-12-28Alex Example', ''], ['Hi', '{'], ['Hi', '{"items":3}']]) {
  opened = h('div', {}, text)
  context._restoreComposeMacros(opened, state)
  assert.equal(show(opened), text)
}
// A kind Gofer doesn't have stays text.
opened = h('div', {}, 'Alex Example wrote this. Alex Example, 2026-12-28Alex Example')
context._restoreComposeMacros(opened, saved.replace('"date"', '"bcc"'))
assert.equal(show(opened), 'Alex Example wrote this. ⟨Alex Example⟩, 2026-12-28⟨Alex Example⟩')
assert.equal(context._composeMacroState(h('div', {}, 'Alex Example')), '')

// A change of format keeps them, with values that read the same there.
const change = (from, format, read, identity) => {
  const copy = context._composeWithMacroWords(from)
  const target = h('div', {}, read(copy.editor))
  context._composeMacrosFromWords(formWith(target, { format, identity, dataset: { composeScheduledFor: '' } }), target, copy.words)
  return target
}
const rich = h('div', {}, h('p', {}, 'Hi, ', h('b', {}, macro('name', 'x')), ' and ', macro('name', 'x')), h('p', {}, h('a', { href: 'https://example.com' }, macro('address', 'x'))))
assert.equal(show(change(rich, 'plain', context._composeNodeText)), 'Hi, ⟨Alex Example⟩ and ⟨Alex Example⟩\n⟨alex@example.com⟩ <https://example.com>\n')
const asMarkdown = change(rich, 'markdown', context._composeNodeMarkdown, 'club')
assert.equal(show(asMarkdown).trim(), 'Hi, **⟨Alex (Chess_Club)⟩** and ⟨Alex (Chess_Club)⟩\n\n[⟨chess_club\\_@example.org⟩](https://example.com)')
assert.equal(show(rich).includes('gofermacro'), false, 'the message itself is left alone')
// In a link's address, as in [write](mailto:…), a macro becomes the address.
const link = h('div', {}, h('a', { href: 'mailto:x' }, 'write'))
context._composeMacrosFromWords(formWith(link), link, [{ word: 'x', kind: 'address' }])
assert.equal(link.childNodes[0].getAttribute('href'), 'mailto:alex@example.com')

// In a signature, a macro is a code. In a message it becomes a macro, also
// in a mail link's address, as written or as Markdown writes it. Other text
// in braces, and codes in other links, stay as they are.
const codes = context._composeSignatureLinkCodes('<p>{{my-name}}, {{date}} {{my-phone}} <a href="mailto:%7B%7Bmy-address%7D%7D?subject={{date}}">write</a> <a href="https://example.com/{{my-address}}">site</a></p>')
assert.equal(codes, '<p>{{my-name}}, {{date}} {{my-phone}} <a href="mailto:{{my-address}}?subject=%7B%7Bdate%7D%7D">write</a> <a href="https://example.com/%7B%7Bmy-address%7D%7D">site</a></p>')
const plainSignature = '<p>Regards, {name} <a href="mailto:alex@example.com">Alex</a></p>'
assert.equal(context._composeSignatureMacros(context._composeSignatureLinkCodes(plainSignature)), plainSignature)
const markup = context._composeSignatureMacros(codes)
const signature = h('div', { 'data-gofer-signature': 'auto', 'data-signature-html': markup })
signature.innerHTML = markup
const signed = h('div', {}, h('p', {}, 'Hi'), signature)
const signedForm = formWith(signed, { dataset: { composeScheduledFor: '2099-01-04T09:30:00Z' } })
const mailLink = () => signed.querySelectorAll('a[href]')[0].getAttribute('href')
context.refreshComposeMacros(signedForm)
assert.equal(show(signature).trim(), '⟨Alex Example⟩, ⟨2099-01-04⟩ {{my-phone}} write site')
assert.equal(mailLink(), 'mailto:alex@example.com?subject=%7B%7Bdate%7D%7D')
// They follow From, and the signature still counts as the one Gofer put in,
// so another account's can take its place.
signedForm.identity = 'club'
context.refreshComposeMacros(signedForm)
assert.equal(show(signature).trim(), '⟨Alex (Chess_Club)⟩, ⟨2099-01-04⟩ {{my-phone}} write site')
assert.equal(mailLink(), 'mailto:chess_club_@example.org?subject=%7B%7Bdate%7D%7D')
assert.ok(context._composeSignatureUnedited(signature))
signedForm.identity = ''
signedForm.account = 'work'
context.refreshComposeMacros(signedForm)
assert.ok(signature.querySelectorAll('[data-gofer-macro]')[0].hasAttribute('data-compose-macro-empty') && context._composeSignatureUnedited(signature))

// A draft keeps the link too, unless it is another link by then.
const signedState = context._composeMacroState(signed)
assert.deepEqual(JSON.parse(signedState).links, [{ at: 0, href: 'mailto:{{my-address}}?subject=%7B%7Bdate%7D%7D' }])
for (const [href, follows] of [['mailto:work@example.net?subject=%7B%7Bdate%7D%7D', true], ['mailto:work@example.net', false], ['https://example.com', false]]) {
  const draft = h('div', {}, h('p', {}, show(signed).replace(/[⟨⟩\n]/g, '').replace(/write site$/, '')), h('a', { href }, 'write'), ' site')
  context._restoreComposeMacros(draft, signedState)
  assert.equal(draft.querySelectorAll('[data-gofer-macro]').length, 2)
  context.refreshComposeMacros(formWith(draft))
  assert.equal(draft.querySelectorAll('a[href]')[0].getAttribute('href'), follows ? 'mailto:alex@example.com?subject=%7B%7Bdate%7D%7D' : href)
}

// The signature is still the signature in another view or a reopened draft,
// where only its text is left, so another sender's takes its place.
const reopen = (from, ...children) => {
  const target = h('div', {}, ...children)
  context._restoreComposeMacros(target, context._composeMacroState(from))
  return target
}
const sign = (html, attrs) => {
  const node = h('div', { 'data-gofer-signature': 'auto', 'data-signature-id': 'club', 'data-signature-html': html, ...attrs })
  node.innerHTML = html
  return node
}
const kept = editor => editor.querySelectorAll('[data-gofer-signature]').map(node => [node.getAttribute('data-gofer-signature'), node.getAttribute('data-signature-id'), show(node).trim(), context._composeSignatureUnedited(node)])
const regards = '<p>Regards</p><p>Alex</p>'
const block = () => { const div = h('div', {}); div.innerHTML = regards; return div }
let message = h('div', {}, h('p', {}, 'Hi'), sign(regards), h('p', {}, 'Bo wrote:'))
let again = reopen(message, h('p', {}, 'Hi'), block(), h('p', {}, 'Bo wrote:'))
assert.deepEqual(kept(again), [['auto', 'club', 'Regards\nAlex', true]])
assert.equal(again.childNodes[1].hasAttribute('data-gofer-signature'), true)
assert.equal(context._composeMacroState(again), context._composeMacroState(message))
// Changed by another app, it's ordinary text.
assert.deepEqual(kept(reopen(message, h('p', {}, 'Hello'), block(), h('p', {}, 'Bo wrote:'))), [])
// One changed in the message, or picked by hand, still is.
message = h('div', {}, h('p', {}, 'Hi'), sign(regards, { 'data-gofer-signature': 'manual', 'data-signature-html': '<p>Regards</p>' }))
assert.deepEqual(kept(reopen(message, h('p', {}, 'Hi'), block())), [['manual', 'club', 'Regards\nAlex', false]])
// In plain text and Markdown its lines get a block of their own again, with
// the macros in them, and no empty line more or less.
message = h('div', {}, 'Hi', h('br'), h('br'), sign('Regards<br></br>' + macro('name', 'Alex').textContent), 'Bo wrote:')
again = reopen(message, 'Hi', h('br'), h('br'), 'Regards', h('br'), 'Alex', h('br'), 'Bo wrote:')
assert.deepEqual(kept(again).map(found => found[2]), ['RegardsAlex'])
assert.deepEqual(again.childNodes.map(node => node.nodeName), ['#text', 'BR', 'BR', 'DIV', '#text'])
// A logo alone has no text to know it by, but its image and place.
message = h('div', {}, h('p', {}, 'Hi'), sign('<img src="cid:logo"></img>'))
const logo = () => h('div', {}, h('img', { src: 'cid:logo' }))
assert.equal(kept(reopen(message, h('p', {}, 'Hi'), logo())).length, 1)
assert.equal(kept(reopen(message, h('p', {}, 'Hi'), logo(), logo())).length, 0, 'not when another image could be it')

// And a change of format, there and back.
const linkText = change(signed, 'markdown', context._composeNodeMarkdown, 'club')
assert.match(show(linkText), /\[write\]\(mailto:⟨chess_club\\_@example\.org⟩\?subject/)
const words = context._composeWithMacroWords(signed)
assert.ok(context._composeSignatureUnedited(words.editor.childNodes[1]), 'an unchanged signature stays one')
context._composeMacrosFromWords(formWith(words.editor), words.editor, words.words)
assert.equal(words.editor.querySelectorAll('a[data-gofer-macro-href]')[0].getAttribute('href'), 'mailto:alex@example.com?subject=%7B%7Bdate%7D%7D')
// A link given another address by hand keeps that one.
signed.querySelectorAll('a[href]')[0].setAttribute('href', 'mailto:kim@example.com')
context.refreshComposeMacros(formWith(signed))
assert.equal(mailLink(), 'mailto:kim@example.com')
assert.equal(JSON.parse(context._composeMacroState(signed)).links, undefined)

// A date at the start of a line isn't a list in Markdown.
const dates = context.goferDates.date
context.goferDates.date = () => '2. Nov 2026'
assert.equal(context._composeMacroText(formWith(null, { format: 'markdown' }), 'date', day).text, '2\\. Nov 2026')
context.goferDates.date = dates

// To the Markdown buttons a macro is one piece of the text, with the caret
// before or after it.
const line = h('div', {}, 'Hi ', macro('name', 'Alex'), ' there')
const model = context._composeTextPieces(line)
assert.equal(model.text, context._composeNodeText(line))
const point = at => { const found = context._composeTextPoint(model, at); return [found.node === line ? 'editor' : found.node.nodeValue, found.offset] }
assert.deepEqual([point(2), point(3), point(5), point(7), point(9)], [['Hi ', 2], ['editor', 1], ['editor', 1], [' there', 0], [' there', 2]])
const last = h('div', {}, macro('name', 'Alex'))
const end = context._composeTextPoint(context._composeTextPieces(last), 4)
assert.deepEqual([end.node === last, end.offset], [true, 1])

// Backspace after a macro, or Delete before it, finds it, also across the
// edge of an inline element; not from another line.
const name = macro('name', 'Alex')
const after = new Text(' there')
const bold = new Text('bold')
const box = h('div', {}, h('p', {}, 'Hi ', name, h('b', {}, bold), after), h('p', {}, 'Next'))
const beside = (node, offset, before) => context._composeMacroBeside(box, node, offset, before)
assert.equal(beside(bold, 0, true), name)
assert.equal(beside(bold, 1, true), null)
assert.equal(beside(after, 0, true), null)
assert.equal(beside(box.childNodes[0].childNodes[0], 3, false), name)
assert.equal(beside(box.childNodes[0].childNodes[0], 2, false), null)
assert.equal(beside(box.childNodes[0], 2, true), name)
assert.equal(beside(box.childNodes[0], 1, false), name)
assert.equal(beside(box.childNodes[1].childNodes[0], 0, true), null)

// Sending, scheduling and pasting: the mark never leaves the editor, and
// nothing pasted or quoted brings one in.
const sanitizer = slice('function _sanitizeComposeHTML(', 'function _composeEditorText(')
assert.doesNotMatch(sanitizer.match(/var allowed = \{[^}]*\}/)[0], /\bDATA\b/)
assert.equal(context._makeComposeMacro('name', 'Alex').tagName, 'DATA')
assert.match(slice('function _composeHTMLForSending(', 'function _composeHTMLForEditor('), /return _sanitizeComposeHTML\(template\.innerHTML\)/)
assert.match(slice('function sendCompose(', 'function prepareComposeSchedule('), /if \(!readyComposeMacros\(form, new Date\(\)\)\) return\n  _syncComposeFormEditor/)
assert.match(slice('function scheduleCompose(', 'function composeAddress('), /if \(!readyComposeMacros\(form, scheduledAt\)\) return\n  var params/)

// A saved draft doesn't get another signature when it opens in the page.
assert.match(slice('function writeComposePane(', 'function collapseToDialog('), /!vals\._skipDefaultSignature && !vals\.draft_id/)

// The page runs only the actions actions.js lists, so everything the compose
// window's buttons and menus name has to be there.
const listed = fs.readFileSync(path.join(__dirname, '../assets/js/actions.js'), 'utf8').match(/var actionNames = \[([^\]]*)\]/)[1]
const compose = fs.readFileSync(path.join(__dirname, '../internal/views/compose.templ'), 'utf8')
const actions = new Set([...compose.matchAll(/\["([a-zA-Z]+)"|onAction\("([a-zA-Z]+)"/g)].map(match => match[1] || match[2]))
for (const [, action] of (compose + fs.readFileSync(path.join(__dirname, '../internal/views/settings.templ'), 'utf8')).matchAll(/composeMacro(?:Menu|Items)\("(\w+)"\)/g)) actions.add(action)
assert.ok(actions.has('insertComposeMacro') && actions.has('insertSignatureMacro') && actions.has('selectComposeAccount'))
assert.deepEqual([...actions].filter(action => !listed.includes(`"${action}"`)), [])

console.log('compose macros ok')
