// Checks what components/combobox/combobox.js offers the page for a list it
// gets later, such as the time zones or the Google Fonts library: setItems
// makes the items, copies of the first, in order and with their labels, and
// keeps the chosen one marked; showValue shows a value the page worked out
// without a change of its own. Both find the list in the phone sheet too,
// where the list is away from its combobox.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../components/combobox/combobox.js'), 'utf8')

// A small DOM with the selectors combobox.js uses on these parts.
class Text {
  constructor(text) {
    this.text = text
    this.parentNode = null
  }
  get textContent() { return this.text }
  set textContent(t) { this.text = t }
  cloneNode() { return new Text(this.text) }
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
  get id() { return this.attrs.id || '' }
  set id(v) { this.attrs.id = v }
  get children() { return this.childNodes.filter((n) => n instanceof Element) }
  get firstElementChild() { return this.children[0] || null }
  get parentElement() { return this.parentNode instanceof Element ? this.parentNode : null }
  get textContent() { return this.childNodes.map((n) => n.textContent).join('') }
  set textContent(t) {
    this.childNodes.forEach((n) => { n.parentNode = null })
    this.childNodes = [new Text(t)]
    this.childNodes[0].parentNode = this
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
  append(...nodes) {
    nodes.flatMap((n) => (n instanceof Fragment ? n.take() : [n])).forEach((n) => {
      if (n.parentNode) n.parentNode.childNodes.splice(n.parentNode.childNodes.indexOf(n), 1)
      n.parentNode = this
      this.childNodes.push(n)
    })
  }
  remove() {
    if (this.parentNode) this.parentNode.childNodes.splice(this.parentNode.childNodes.indexOf(this), 1)
    this.parentNode = null
  }
  cloneNode() {
    const copy = new Element(this.tagName.toLowerCase(), this.attrs)
    copy.hidden = this.hidden
    this.childNodes.forEach((c) => copy.append(c.cloneNode(true)))
    return copy
  }
  contains(node) {
    for (let n = node; n; n = n.parentNode) if (n === this) return true
    return false
  }
  closest(selector) {
    for (let n = this; n instanceof Element; n = n.parentNode) if (n.matches(selector)) return n
    return null
  }
  matches(selector) { return selector.split(',').some((s) => matchesOne(this, s.trim())) }
  descendants() { return this.children.flatMap((c) => [c, ...c.descendants()]) }
  querySelectorAll(selector) {
    if (selector.startsWith(':scope > ')) return this.children.filter((c) => c.matches(selector.slice(9)))
    return this.descendants().filter((d) => d.matches(selector))
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null }
  dispatchEvent(event) {
    events.push(event.type)
    return true
  }
}

class Fragment {
  constructor() { this.nodes = [] }
  append(node) { this.nodes.push(node) }
  take() { const nodes = this.nodes; this.nodes = []; return nodes }
}

function matchesOne(el, selector) {
  const parts = selector.match(/^[a-z]+|\[[^\]]+\]|:not\([a-z]+\)|\.[\w-]+/g)
  if (!parts || parts.join('') !== selector) throw new Error('unsupported selector ' + selector)
  return parts.every((part) => {
    if (part.startsWith(':not(')) return el.tagName !== part.slice(5, -1).toUpperCase()
    if (part[0] === '.') return (el.getAttribute('class') || '').split(' ').includes(part.slice(1))
    if (part[0] !== '[') return el.tagName === part.toUpperCase()
    const m = /^\[([\w-]+)(?:="([^"]*)")?\]$/.exec(part)
    return m[2] === undefined ? el.hasAttribute(m[1]) : el.getAttribute(m[1]) === m[2]
  })
}

let events = []

// A time zone picker as settings.templ renders it: one item, the saved
// value, before settings-page.js lists the rest.
function setup() {
  events = []
  const indicator = () => new Element('span', { 'aria-hidden': 'true', 'data-selected': '' })
  const first = new Element('div', { id: 'tz-option-local', 'data-slot': 'combobox-item', 'data-templ-value': 'local', 'data-selected': 'true', 'aria-selected': 'true' },
    new Element('span', { class: 'select-item-text' }, 'Loading…'), indicator())
  const group = new Element('div', { 'data-slot': 'combobox-group' }, first)
  const list = new Element('div', { id: 'tz-list', 'data-slot': 'combobox-list' }, group)
  const popup = new Element('div', { id: 'tz', 'data-slot': 'combobox-content', 'data-chips': 'false' }, list)
  const positioner = new Element('div', {}, popup)
  const label = new Element('span', { 'data-slot': 'combobox-value' }, 'local')
  const trigger = new Element('button', { 'data-slot': 'combobox-trigger', 'data-templ-combobox-anchor': 'tz', 'data-templ-controls': 'tz', 'aria-haspopup': 'dialog' }, label)
  const input = new Element('input', { name: 'timezone', 'aria-hidden': 'true', tabindex: '-1', value: 'local' })
  const sheet = new Element('div', { 'data-phone-sheet-body': '' })
  const root = new Element('div', {}, new Element('div', {}, trigger, new Element('div', {}, new Element('div', {}, positioner)), input), sheet)
  const window = { templ: { lifecycle: { register() {} } }, addEventListener() {} }
  const document = {
    addEventListener() {},
    getElementById: (id) => root.descendants().find((d) => d.id === id) || null,
    querySelectorAll: (s) => root.querySelectorAll(s),
    querySelector: (s) => root.querySelector(s),
    createTextNode: (t) => new Text(t),
    createDocumentFragment: () => new Fragment(),
  }
  class Event { constructor(type) { this.type = type } }
  class CustomEvent extends Event {}
  vm.runInNewContext(source, { window, document, Element, Node: { TEXT_NODE: 3 }, Event, CustomEvent, requestAnimationFrame() {} })
  const items = () => popup.querySelectorAll('[data-slot="combobox-item"]')
  // The phone sheet as drawer/phone_sheet.js shows the popup: in its body,
  // away from the positioner.
  const showInSheet = () => {
    sheet.append(popup)
    window.templ.phoneSheet = {
      positionerOf: (p) => (p === popup ? positioner : null),
      popupOf: (p) => (p === positioner ? popup : null),
      holds: (t) => t === positioner,
    }
  }
  return { api: window.templ.combobox, trigger, label, input, items, showInSheet }
}

const zones = [['UTC', 'UTC (UTC+0)'], ['Europe/Berlin', 'Europe/Berlin (UTC+1)'], ['Asia/Tokyo', 'Asia/Tokyo (UTC+9)']]
const summary = (t) => t.items().map((i) => i.getAttribute('data-templ-value') + '=' + i.textContent + (i.hasAttribute('data-selected') ? '*' : ''))

function test(name, fn) {
  fn()
  console.log('ok - ' + name)
}

test('setItems makes the items, in order, with their labels', () => {
  const t = setup()
  t.input.value = 'Europe/Berlin'
  t.api.setItems(t.trigger, zones)
  assert.deepEqual(summary(t), ['UTC=UTC (UTC+0)', 'Europe/Berlin=Europe/Berlin (UTC+1)*', 'Asia/Tokyo=Asia/Tokyo (UTC+9)'], 'the one item there was, for no entry, is gone; the value the combobox has is chosen')
  assert.equal(t.items()[2].id, 'tz-option-Asia/Tokyo', 'each copy has its own id, for the list to name it')
  assert.equal(t.items()[1].getAttribute('aria-selected'), 'true')
  assert.equal(t.label.textContent, 'Europe/Berlin (UTC+1)', 'the trigger shows the chosen item\'s label')
  assert.deepEqual(events, [], 'no change: nothing was chosen')
})

test('an item that is there stays, with the entry\'s label', () => {
  const t = setup()
  const kept = t.items()[0]
  t.api.setItems(t.trigger, [['UTC', 'UTC'], ['local', 'Automatic']])
  assert.equal(t.items()[1], kept)
  assert.deepEqual(summary(t), ['UTC=UTC', 'local=Automatic*'])
})

test('showValue shows the value the page worked out, without a change', () => {
  const t = setup()
  t.api.setItems(t.trigger, zones)
  t.api.showValue(t.trigger, 'Asia/Tokyo')
  assert.equal(t.input.value, 'Asia/Tokyo')
  assert.equal(t.label.textContent, 'Asia/Tokyo (UTC+9)')
  assert.deepEqual(summary(t).filter((s) => s.endsWith('*')), ['Asia/Tokyo=Asia/Tokyo (UTC+9)*'])
  assert.deepEqual(events, [], 'the browser\'s time zone is shown, not saved')
})

test('the items are found in the phone sheet', () => {
  const t = setup()
  t.showInSheet()
  t.api.setItems(t.trigger, zones)
  t.api.showValue(t.trigger, 'UTC')
  assert.deepEqual(summary(t), ['UTC=UTC (UTC+0)*', 'Europe/Berlin=Europe/Berlin (UTC+1)', 'Asia/Tokyo=Asia/Tokyo (UTC+9)'])
  assert.equal(t.label.textContent, 'UTC (UTC+0)')
})

test('showValue finds the combobox from its input, which page scripts know it by', () => {
  const t = setup()
  t.api.setItems(t.trigger, zones)
  t.api.showValue(t.input, 'Europe/Berlin')
  assert.equal(t.input.value, 'Europe/Berlin')
  assert.equal(t.label.textContent, 'Europe/Berlin (UTC+1)')
})

test('a value taken away shows the trigger\'s placeholder again', () => {
  const t = setup()
  t.label.setAttribute('data-templ-placeholder', 'Search contacts')
  t.api.setItems(t.trigger, zones)
  t.api.showValue(t.trigger, 'UTC')
  assert.ok(!t.label.hasAttribute('data-placeholder'))
  t.api.showValue(t.trigger, '')
  assert.equal(t.input.value, '')
  assert.equal(t.label.textContent, 'Search contacts')
  assert.ok(t.label.hasAttribute('data-placeholder'), 'drawn as a placeholder')
  assert.deepEqual(summary(t).filter((s) => s.endsWith('*')), [])
})
