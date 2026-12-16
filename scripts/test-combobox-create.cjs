// Checks combobox.Create in components/combobox/combobox.js, as the mail
// rules' categories field uses it: typed text becomes a category with Enter,
// a comma, the Create item or the list closing (so sending the form keeps
// it); text that is an item's label, case ignored, chooses that item; each
// category is a chip and a "tags" input; and typed text stays text, never
// markup.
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
    this.nodeType = 3
  }
  get textContent() { return this.text }
  set textContent(t) { this.text = t }
  cloneNode() { return new Text(this.text) }
  remove() {
    if (this.parentNode) this.parentNode.childNodes.splice(this.parentNode.childNodes.indexOf(this), 1)
    this.parentNode = null
  }
}

class Element {
  constructor(tag, attrs = {}, ...children) {
    this.tagName = tag.toUpperCase()
    this.nodeType = 1
    this.attrs = { ...attrs }
    this.childNodes = []
    this.parentNode = null
    this.hidden = false
    this.value = attrs.value || ''
    this.style = {}
    children.forEach((c) => this.append(typeof c === 'string' ? new Text(c) : c))
  }
  get id() { return this.attrs.id || '' }
  set id(v) { this.attrs.id = v }
  get name() { return this.attrs.name || '' }
  set name(v) { this.attrs.name = v }
  get type() { return this.attrs.type || '' }
  set type(v) { this.attrs.type = v }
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
  addEventListener() {}
  focus() { focused.push(this) }
  detach(n) {
    if (n.parentNode) n.parentNode.childNodes.splice(n.parentNode.childNodes.indexOf(n), 1)
  }
  append(...nodes) {
    nodes.forEach((n) => {
      this.detach(n)
      n.parentNode = this
      this.childNodes.push(n)
    })
  }
  prepend(node) { this.insertBefore(node, this.childNodes[0] || null) }
  insertBefore(node, ref) {
    this.detach(node)
    node.parentNode = this
    const at = ref ? this.childNodes.indexOf(ref) : -1
    if (at === -1) this.childNodes.push(node)
    else this.childNodes.splice(at, 0, node)
  }
  before(node) { this.parentNode.insertBefore(node, this) }
  after(node) {
    const sibs = this.parentNode.childNodes
    this.parentNode.insertBefore(node, sibs[sibs.indexOf(this) + 1] || null)
  }
  remove() {
    this.detach(this)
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

// A template's content is not in the document.
function template(child) {
  const el = new Element('template')
  el.content = { firstElementChild: child }
  return el
}

function matchesOne(el, selector) {
  if (selector === ':popover-open') return false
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
let focused = []

// The categories field as mail_rules.templ renders it for a rule with the
// category Receipts, the rules having Receipts and Shopping.
function setup() {
  events = []
  focused = []
  const indicator = (selected) => {
    const span = new Element('span', { 'aria-hidden': 'true', 'data-selected': '' })
    span.hidden = !selected
    return span
  }
  const item = (value, selected) => new Element('div', Object.assign({ id: 'cb-option-' + value, role: 'option', 'data-slot': 'combobox-item', 'data-templ-value': value }, selected ? { 'data-selected': 'true', 'aria-selected': 'true' } : { 'aria-selected': 'false' }),
    new Element('span', { class: 'truncate select-item-text' }, value), indicator(selected))
  const creator = new Element('div', { id: 'cb-create', role: 'option', 'data-slot': 'combobox-item', 'data-templ-create': 'Add “{value}”', 'data-templ-value': '' },
    new Element('svg', {}), new Element('span', { class: 'truncate select-item-text' }))
  creator.hidden = true
  const list = new Element('div', { id: 'cb-list', 'data-slot': 'combobox-list' }, item('Receipts', true), item('Shopping', false), creator, template(item('', false)))
  const popup = new Element('div', { id: 'cb', 'data-slot': 'combobox-content', 'data-chips': 'true' }, list)
  const positioner = new Element('div', {}, popup)
  positioner.hidden = true
  const chip = (value) => new Element('div', { 'data-slot': 'combobox-chip', 'data-templ-value': value }, value, new Element('button', { 'data-slot': 'combobox-chip-remove' }))
  const input = new Element('input', { 'data-slot': 'combobox-chip-input', role: 'combobox', 'data-templ-controls': 'cb' })
  const anchor = new Element('div', { 'data-slot': 'combobox-chips', 'data-templ-combobox-anchor': 'cb', role: 'toolbar' }, chip('Receipts'), input, template(chip('')))
  const rootInput = new Element('input', { 'aria-hidden': 'true', tabindex: '-1', 'data-templ-name': 'tags', value: 'Receipts' })
  const root = new Element('div', {}, anchor, new Element('div', { 'data-templ-portal': '' }, new Element('div', { 'data-base-ui-portal': '' }, positioner)), rootInput,
    new Element('input', { type: 'hidden', name: 'tags', value: 'Receipts' }))
  const listeners = {}
  let dismiss = null
  const window = {
    templ: {
      lifecycle: { register() {} },
      dismiss: { useDismiss: (o) => { dismiss = o.onOpenChange; return () => {} } },
      focusManager: { useFloatingFocusManager: () => ({ open() {}, close() {}, unmount() {} }) },
      anchorPositioning: { useAnchorPositioning: () => ({ cleanup() {}, positioned: new Promise(() => {}) }) },
      transition: { open() {}, close(parts, popup, done) { done() }, isEnding: () => false },
    },
    addEventListener() {},
  }
  const document = {
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn) },
    getElementById: (id) => root.descendants().find((d) => d.id === id) || null,
    querySelectorAll: (s) => root.querySelectorAll(s),
    querySelector: (s) => root.querySelector(s),
    createElement: (tag) => new Element(tag),
    createTextNode: (t) => new Text(t),
  }
  class Event { constructor(type) { this.type = type } }
  class CustomEvent extends Event {}
  vm.runInNewContext(source, { window, document, Element, Node: { TEXT_NODE: 3 }, Event, CustomEvent, requestAnimationFrame() {} })
  const fire = (type, init) => {
    const event = { type, defaultPrevented: false, preventDefault() { this.defaultPrevented = true }, ...init }
    ;(listeners[type] || []).forEach((fn) => fn(event))
    return event
  }
  const type = (text) => {
    input.value = text
    fire('input', { target: input })
  }
  const key = (k) => fire('keydown', { target: input, key: k })
  const chips = () => anchor.querySelectorAll('[data-slot="combobox-chip"]').map((c) => c.getAttribute('data-templ-value'))
  const sent = () => root.children.filter((c) => c.getAttribute('name') === 'tags').map((c) => c.value)
  const items = () => list.querySelectorAll('[data-slot="combobox-item"]').filter((i) => i !== creator)
  const chosen = () => items().filter((i) => i.hasAttribute('data-selected')).map((i) => i.getAttribute('data-templ-value'))
  return { input, anchor, creator, fire, type, key, chips, sent, items, chosen, close: () => dismiss(false) }
}

function test(name, fn) {
  fn()
  console.log('ok - ' + name)
}

test('Enter adds the typed text as a new category', () => {
  const t = setup()
  t.type('Travel')
  const enter = t.key('Enter')
  assert.ok(enter.defaultPrevented, 'Enter adds the category, it doesn\'t send the form')
  assert.deepEqual(t.chips(), ['Receipts', 'Travel'])
  assert.deepEqual(t.sent(), ['Receipts', 'Travel'], 'one "tags" value per category, as before')
  assert.deepEqual(t.chosen(), ['Receipts', 'Travel'], 'the new category has its item, chosen')
  assert.equal(t.items()[2].id, 'cb-option-Travel')
  assert.equal(t.items()[2].querySelector('[aria-hidden="true"]').hidden, false, 'with its check')
  assert.equal(t.input.value, '')
  assert.ok(t.creator.hidden, 'Create hides again')
})

test('a comma ends a category too', () => {
  const t = setup()
  t.type('Bills')
  assert.ok(t.key(',').defaultPrevented, 'the comma isn\'t typed')
  assert.deepEqual(t.chips(), ['Receipts', 'Bills'])
})

test('Create shows while the typed text is no category', () => {
  const t = setup()
  t.type('shop')
  assert.equal(t.creator.hidden, false, 'shop is part of Shopping, not Shopping')
  assert.equal(t.creator.querySelector('.select-item-text').textContent, 'Add “shop”')
  t.type('SHOPPING ')
  assert.ok(t.creator.hidden, 'Shopping is there, case ignored')
  t.type('')
  assert.ok(t.creator.hidden)
})

test('choosing Create adds the category', () => {
  const t = setup()
  t.type('Lunch on Friday')
  t.fire('click', { target: t.creator.querySelector('.select-item-text') })
  assert.deepEqual(t.chips(), ['Receipts', 'Lunch on Friday'])
  assert.deepEqual(t.sent(), ['Receipts', 'Lunch on Friday'])
})

test('typed text that is a category, case ignored, chooses it', () => {
  const t = setup()
  const count = t.items().length
  t.type('shopping')
  t.key('Enter')
  assert.deepEqual(t.chips(), ['Receipts', 'Shopping'], 'the category as the rules spell it')
  assert.equal(t.items().length, count, 'no second Shopping')
  t.type('RECEIPTS')
  t.key('Enter')
  assert.deepEqual(t.chips(), ['Receipts', 'Shopping'], 'a chosen one stays chosen')
  assert.equal(t.input.value, '')
})

test('Enter with nothing typed adds nothing and doesn\'t send the form', () => {
  const t = setup()
  assert.ok(t.key('Enter').defaultPrevented)
  assert.deepEqual(t.chips(), ['Receipts'])
})

test('without Create, Enter on text that matches nothing doesn\'t send the form', () => {
  // Like the time field or the time zone field: "abc" is no item.
  const t = setup()
  t.creator.remove()
  t.type('abc')
  assert.ok(t.key('Enter').defaultPrevented, 'the event or rule isn\'t saved')
  assert.deepEqual(t.chips(), ['Receipts'])
})

test('text left in the field is added when the list closes, without taking focus', () => {
  const t = setup()
  t.type('Finance')
  focused = []
  t.close()
  assert.deepEqual(t.chips(), ['Receipts', 'Finance'], 'sending the form keeps it')
  assert.deepEqual(t.sent(), ['Receipts', 'Finance'])
  assert.deepEqual(focused, [], 'the focus stays where it went')
  assert.equal(t.input.value, '')
})

test('a typed category is text, never markup', () => {
  const t = setup()
  t.type('<b>Finance</b>')
  t.key('Enter')
  const chip = t.anchor.querySelectorAll('[data-slot="combobox-chip"]')[1]
  assert.equal(chip.textContent, '<b>Finance</b>')
  assert.ok(chip.childNodes[0] instanceof Text, 'its label is a text node')
  assert.equal(chip.querySelectorAll('b').length, 0)
  assert.deepEqual(t.sent(), ['Receipts', '<b>Finance</b>'])
})
