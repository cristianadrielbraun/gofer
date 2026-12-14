// Checks what a select shows in components/select/select.js: a choice shows
// the chosen item's text, as templUI's selectbox did, not its value; and a
// script that fills in the select's input and fires input on it (the account
// form does, with a found server's settings) has the select show that value
// without a change of its own. setItems replaces the items with a list the
// page gets later (the avatars page's providers), keeping the value shown.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../components/select/select.js'), 'utf8')

// A small DOM with the selectors select.js uses on a select's parts.
class Text {
  constructor(text) {
    this.textContent = text
    this.parentNode = null
  }
  remove() {
    if (this.parentNode) this.parentNode.childNodes.splice(this.parentNode.childNodes.indexOf(this), 1)
    this.parentNode = null
  }
  cloneNode() { return new Text(this.textContent) }
}

class Element {
  constructor(tag, attrs = {}, ...children) {
    this.tagName = tag.toUpperCase()
    this.attrs = { ...attrs }
    this.childNodes = []
    this.parentNode = null
    this.hidden = false
    this.value = attrs.value || ''
    children.forEach((c) => this.append(typeof c === 'string' ? new Text(c) : c))
  }
  get children() { return this.childNodes.filter((n) => n instanceof Element) }
  get firstElementChild() { return this.children[0] || null }
  get parentElement() { return this.parentNode instanceof Element ? this.parentNode : null }
  get textContent() { return this.childNodes.map((n) => n.textContent).join('') }
  set textContent(t) {
    this.childNodes.forEach((n) => { n.parentNode = null })
    this.childNodes = []
    this.append(new Text(t))
  }
  get previousElementSibling() {
    const sibs = this.parentNode.children
    return sibs[sibs.indexOf(this) - 1] || null
  }
  get nextElementSibling() {
    const sibs = this.parentNode.children
    return sibs[sibs.indexOf(this) + 1] || null
  }
  getAttribute(n) { return n in this.attrs ? this.attrs[n] : null }
  setAttribute(n, v) { this.attrs[n] = String(v) }
  removeAttribute(n) { delete this.attrs[n] }
  hasAttribute(n) { return n in this.attrs }
  toggleAttribute(n, on) { if (on) this.attrs[n] = ''; else delete this.attrs[n] }
  append(...nodes) { nodes.forEach((n) => { if (n.parentNode) n.remove(); n.parentNode = this; this.childNodes.push(n) }) }
  appendChild(node) { this.append(node); return node }
  cloneNode() {
    const copy = new Element(this.tagName.toLowerCase(), this.attrs)
    this.childNodes.forEach((c) => copy.append(c.cloneNode(true)))
    return copy
  }
  prepend(...nodes) { nodes.forEach((n) => { n.parentNode = this }); this.childNodes.unshift(...nodes) }
  remove() { Text.prototype.remove.call(this) }
  matches(selector) { return selector.split(',').some((s) => matchesOne(this, s.trim())) }
  descendants() { return this.children.flatMap((c) => [c, ...c.descendants()]) }
  querySelectorAll(selector) {
    if (selector.startsWith(':scope > ')) return this.children.filter((c) => c.matches(selector.slice(9)))
    return this.descendants().filter((d) => d.matches(selector))
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null }
  dispatchEvent(event) {
    event.target = this
    events.push(event.type)
    return true
  }
}

function matchesOne(el, selector) {
  const parts = selector.match(/^[a-z]+|\[[^\]]+\]/g)
  if (!parts || parts.join('') !== selector) throw new Error('unsupported selector ' + selector)
  return parts.every((part) => {
    if (part[0] !== '[') return el.tagName === part.toUpperCase()
    const m = /^\[([\w-]+)(?:="([^"]*)")?\]$/.exec(part)
    return m[2] === undefined ? el.hasAttribute(m[1]) : el.getAttribute(m[1]) === m[2]
  })
}

let events = []

function setup() {
  events = []
  const item = (value, text) => new Element('div', { 'data-slot': 'select-item', 'data-templ-value': value },
    new Element('span', { class: 'select-item-text' }, text),
    new Element('span', { 'aria-hidden': 'true', 'data-selected': '' }))
  const html = item('html', 'HTML')
  const plain = item('plain', 'Plain text')
  html.attrs['data-selected'] = ''
  const popup = new Element('div', { id: 'compose-format', 'data-slot': 'select-content' }, new Element('div', { role: 'listbox' }, html, plain))
  const positioner = new Element('div', {}, popup)
  const value = new Element('span', { 'data-slot': 'select-value' }, 'HTML')
  const trigger = new Element('button', { 'data-slot': 'select-trigger', 'data-templ-controls': 'compose-format' }, value)
  const input = new Element('input', { name: 'compose_format', 'aria-hidden': 'true', tabindex: '-1', value: 'html' })
  const root = new Element('div', {}, trigger, new Element('div', {}, new Element('div', {}, positioner)), input)
  const listeners = {}
  const document = {
    addEventListener: (type, fn) => { (listeners[type] ||= []).push(fn) },
    getElementById: (id) => root.descendants().find((d) => d.getAttribute('id') === id) || null,
    querySelectorAll: (s) => root.querySelectorAll(s),
    querySelector: (s) => root.querySelector(s),
    createTextNode: (t) => new Text(t),
  }
  const window = {
    templ: { lifecycle: { register() {} } },
    addEventListener() {},
  }
  class Event {
    constructor(type, init = {}) { this.type = type; this.bubbles = !!init.bubbles; this.isTrusted = false }
  }
  class CustomEvent extends Event {
    constructor(type, init = {}) { super(type, init); this.detail = init.detail }
  }
  vm.runInNewContext(source, { window, document, Element, Event, CustomEvent, setTimeout, clearTimeout })
  const fire = (type, target) => (listeners[type] || []).forEach((fn) => fn({ type, target, isTrusted: false }))
  return { window, trigger, value, input, html, plain, popup, fire }
}

const shown = (t) => t.value.textContent.trim()

function test(name, fn) {
  fn()
  console.log('ok - ' + name)
}

test('a choice shows the chosen item\'s text', () => {
  const t = setup()
  t.window.templ.select.setValue(t.trigger, 'plain')
  assert.equal(shown(t), 'Plain text', 'the text of the item, not its value')
  assert.equal(t.input.value, 'plain')
  assert.ok(t.plain.hasAttribute('data-selected'))
  assert.ok(!t.html.hasAttribute('data-selected'))
  assert.deepEqual(events, ['change'])
})

test('a script that fills in the input has the select show it', () => {
  const t = setup()
  t.input.value = 'plain'
  t.fire('input', t.input)
  assert.equal(shown(t), 'Plain text')
  assert.ok(t.plain.hasAttribute('data-selected'), 'the item is the chosen one')
  assert.ok(!t.html.hasAttribute('data-selected'))
  assert.deepEqual(events, [], 'no change of its own: the script fires what it needs')
})

// The items of the select, in order: value=text, * for the chosen one.
const items = (t) => t.popup.querySelectorAll('[data-slot="select-item"]').map((i) =>
  i.getAttribute('data-templ-value') + '=' + i.firstElementChild.textContent + (i.hasAttribute('data-selected') ? '*' : ''))

test('setItems makes the items the entries, keeping the value', () => {
  const t = setup()
  t.window.templ.select.setItems(t.trigger, [['markdown', 'Markdown'], ['html', 'Rich text'], ['plain', 'Plain text']])
  assert.deepEqual(items(t), ['markdown=Markdown', 'html=Rich text*', 'plain=Plain text'])
  assert.equal(t.popup.querySelectorAll('[data-slot="select-item"]')[1], t.html, 'an item that stays keeps its element')
  assert.equal(shown(t), 'Rich text', 'the value shows its new label')
  assert.deepEqual(events, [], 'no change: the value is the same')
})

test('setItems drops items with no entry and shows the value the page set', () => {
  const t = setup()
  t.input.value = 'markdown'
  t.window.templ.select.setItems(t.trigger, [['markdown', 'Markdown'], ['plain', 'Plain text']])
  assert.deepEqual(items(t), ['markdown=Markdown*', 'plain=Plain text'])
  assert.equal(shown(t), 'Markdown')
  assert.deepEqual(events, [])
  t.window.templ.select.setValue(t.trigger, 'plain')
  assert.equal(shown(t), 'Plain text', 'a new item can be chosen')
  assert.deepEqual(items(t), ['markdown=Markdown', 'plain=Plain text*'])
})
