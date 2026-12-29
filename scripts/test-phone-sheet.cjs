// Checks components/drawer/phone_sheet.js: at phone width a mobile-sheet
// popup opens in the phone sheet instead of next to its trigger, its items
// do what they do on a wider screen, and the popup goes back where it was
// rendered once the sheet has closed, with focus back on its trigger.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../components/drawer/phone_sheet.js'), 'utf8')

// A small DOM: elements with attributes and children, the selectors the
// script uses (compound tag, [attr], [attr="value"] and .class selectors,
// lists of them, and ":scope > :is(...)"), and events that reach the
// document's listeners.
class Node {
  constructor() {
    this.parentNode = null
  }
  get isConnected() {
    let node = this
    while (node.parentNode) node = node.parentNode
    return node === env.document.documentElement
  }
  remove() {
    if (!this.parentNode) return
    const siblings = this.parentNode.childNodes
    siblings.splice(siblings.indexOf(this), 1)
    this.parentNode = null
  }
  before(node) {
    node.remove()
    const siblings = this.parentNode.childNodes
    siblings.splice(siblings.indexOf(this), 0, node)
    node.parentNode = this.parentNode
  }
  replaceWith(node) {
    this.before(node)
    this.remove()
  }
}

class Comment extends Node {}

function matchesCompound(el, selector) {
  const parts = selector.match(/^[a-z]+|\[[^\]]+\]|\.[\w-]+|:popover-open|:modal/g)
  if (!parts || parts.join('') !== selector) throw new Error('unsupported selector ' + selector)
  return parts.every((part) => {
    if (part === ':popover-open') return !!el.popoverOpen
    if (part === ':modal') return !!el.modal
    if (part[0] === '.') return el.classList.contains(part.slice(1))
    if (part[0] === '[') {
      const m = /^\[([\w-]+)(?:="([^"]*)")?\]$/.exec(part)
      return m[2] === undefined ? el.hasAttribute(m[1]) : el.getAttribute(m[1]) === m[2]
    }
    return el.tagName === part
  })
}

function splitList(selector) {
  return selector.split(/,\s*/).map((s) => s.trim())
}

function matches(el, selector, scope) {
  const scoped = /^:scope > :is\((.*)\)$/.exec(selector)
  if (scoped) return el.parentNode === scope && splitList(scoped[1]).some((s) => matchesCompound(el, s))
  return splitList(selector).some((s) => matchesCompound(el, s))
}

class Element extends Node {
  constructor(tagName, attrs = {}, children = []) {
    super()
    this.tagName = tagName
    this.attrs = new Map(Object.entries(attrs).map(([k, v]) => [k, String(v)]))
    this.childNodes = []
    this.text = ''
    children.forEach((child) => this.append(child))
  }
  get id() { return this.getAttribute('id') || '' }
  get hidden() { return this.hasAttribute('hidden') }
  set hidden(value) { this.toggleAttribute('hidden', value) }
  get classList() {
    const names = () => (this.getAttribute('class') || '').split(/\s+/)
    return { contains: (name) => names().includes(name) }
  }
  get children() { return this.childNodes.filter((n) => n instanceof Element) }
  get firstElementChild() { return this.children[0] || null }
  get parentElement() { return this.parentNode instanceof Element ? this.parentNode : null }
  get textContent() { return this.text + this.children.map((c) => c.textContent).join('') }
  getAttribute(name) { return this.attrs.has(name) ? this.attrs.get(name) : null }
  hasAttribute(name) { return this.attrs.has(name) }
  setAttribute(name, value) { this.attrs.set(name, String(value)) }
  removeAttribute(name) { this.attrs.delete(name) }
  toggleAttribute(name, force) {
    const on = force === undefined ? !this.attrs.has(name) : force
    if (on) this.attrs.set(name, '')
    else this.attrs.delete(name)
    return on
  }
  append(...nodes) {
    nodes.forEach((node) => {
      node.remove()
      this.childNodes.push(node)
      node.parentNode = this
    })
  }
  replaceChildren() {
    this.childNodes.slice().forEach((node) => node.remove())
  }
  contains(node) {
    for (let n = node; n; n = n.parentNode) if (n === this) return true
    return false
  }
  descendants() {
    return this.children.flatMap((child) => [child, ...child.descendants()])
  }
  matches(selector) { return matches(this, selector, null) }
  closest(selector) {
    for (let n = this; n instanceof Element; n = n.parentNode) if (n.matches(selector)) return n
    return null
  }
  querySelector(selector) { return this.descendants().find((el) => matches(el, selector, this)) || null }
  focus() { env.document.activeElement = this }
  showPopover() { this.popoverOpen = true }
  hidePopover() { this.popoverOpen = false }
  dispatchEvent(event) {
    event.target = this
    env.document.listeners.filter((l) => l.type === event.type).forEach((l) => l.fn(event))
    return !event.defaultPrevented
  }
}

class CustomEvent {
  constructor(type, init = {}) {
    this.type = type
    this.detail = init.detail
    this.cancelable = !!init.cancelable
    this.defaultPrevented = false
  }
  preventDefault() {
    if (this.cancelable) this.defaultPrevented = true
  }
}

const el = (tag, attrs, ...children) => new Element(tag, attrs, children)

let env

// setup renders a page with the phone sheet, a menu and a select, and loads
// the script into it.
function setup({ phone = true } = {}) {
  const timers = []
  const observers = []
  const calls = []
  const media = { matches: phone, listeners: [], addEventListener(type, fn) { this.listeners.push(fn) } }

  const sheetBody = el('div', { 'data-phone-sheet-body': '' })
  const sheet = el('div', { id: 'phone-sheet', 'data-slot': 'drawer-popup' }, sheetBody)
  const portal = el('div', { 'data-slot': 'drawer-portal', hidden: '' }, el('div', { 'data-slot': 'drawer-viewport' }, sheet))

  const menuTrigger = el('button', { 'aria-haspopup': 'menu', 'data-templ-controls': 'sort-menu', 'aria-label': 'Sort messages', 'aria-expanded': 'false' })
  const newest = el('button', { 'data-slot': 'dropdown-menu-item' })
  const keepOpen = el('button', { 'data-slot': 'dropdown-menu-item', 'data-templ-close-on-click': 'false' })
  const menuPopup = el('div', { id: 'sort-menu', 'data-slot': 'dropdown-menu-content', class: 'mobile-sheet w-44' }, newest, keepOpen)
  const menuPositioner = el('div', { 'data-dropdown-menu-positioner': '', hidden: '' }, menuPopup)

  const selectTrigger = el('button', { 'data-slot': 'select-trigger', 'data-templ-controls': 'format-select', 'aria-expanded': 'false' })
  const plain = el('div', { 'data-slot': 'select-item', 'data-templ-value': 'plain' }, el('div', {}))
  plain.firstElementChild.text = 'Plain text'
  const selectPopup = el('div', { id: 'format-select', 'data-slot': 'select-content', class: 'mobile-sheet' }, plain)
  const selectPositioner = el('div', { hidden: '' }, selectPopup)

  // A combobox asks to open on its trigger, the anchor that names its popup.
  const comboTrigger = el('button', { 'data-slot': 'combobox-trigger', 'data-templ-combobox-anchor': 'zone-combo', 'data-templ-controls': 'zone-combo', 'aria-haspopup': 'dialog', 'aria-expanded': 'false' })
  const berlin = el('div', { 'data-slot': 'combobox-item', 'data-templ-value': 'Europe/Berlin' })
  const comboPopup = el('div', { id: 'zone-combo', 'data-slot': 'combobox-content', class: 'mobile-sheet' }, berlin)
  const comboPositioner = el('div', { hidden: '' }, comboPopup)

  const plainPopup = el('div', { id: 'plain-menu', 'data-slot': 'dropdown-menu-content', class: 'w-44' })
  const plainPositioner = el('div', { 'data-dropdown-menu-positioner': '' }, plainPopup)

  const otherButton = el('button', { 'aria-label': 'Filters' })
  const dialogField = el('input', {})

  // Compose: a modal v2 dialog, open, with a menu of its own.
  const composeTrigger = el('button', { 'aria-haspopup': 'menu', 'data-templ-controls': 'compose-more', 'aria-label': 'More compose options' })
  const composePopup = el('div', { id: 'compose-more', 'data-slot': 'dropdown-menu-content', class: 'mobile-sheet' })
  const composePositioner = el('div', { 'data-dropdown-menu-positioner': '' }, composePopup)
  const compose = el('div', { 'data-slot': 'dialog-content', 'data-open': '' }, composeTrigger, composePositioner)

  const body = el('body', {}, menuTrigger, menuPositioner, selectTrigger, selectPositioner, comboTrigger, comboPositioner, plainPositioner, otherButton, dialogField, compose, portal)
  const documentElement = el('html', {}, body)
  const document = {
    documentElement,
    body,
    activeElement: body,
    readyState: 'complete',
    listeners: [],
    addEventListener(type, fn) { this.listeners.push({ type, fn }) },
    removeEventListener(type, fn) { this.listeners = this.listeners.filter((l) => l.type !== type || l.fn !== fn) },
    getElementById: (id) => documentElement.descendants().find((e) => e.id === id) || null,
    querySelector: (selector) => documentElement.querySelector(selector),
    createComment: () => new Comment(),
  }
  env = { document }

  const drawer = {
    open: (id, container) => {
      calls.push('drawer.open ' + id)
      ;(container || body).append(portal)
      drawer.opened = true
      portal.hidden = false
    },
    close: (id) => { calls.push('drawer.close ' + id); drawer.opened = false },
    isOpen: () => drawer.opened,
    opened: false,
  }
  const select = { setValue: (trigger, value) => calls.push('select.setValue ' + trigger.getAttribute('data-templ-controls') + ' ' + value) }

  const context = {
    window: { matchMedia: () => media, templ: { drawer, select } },
    document,
    Node,
    Element,
    CustomEvent,
    CSS: { escape: (s) => s },
    Date,
    MutationObserver: class { constructor(fn) { this.fn = fn; observers.push(this) } observe() {} },
    setTimeout: (fn) => timers.push(fn),
  }
  vm.runInNewContext(source, context)

  const flush = () => observers.forEach((o) => o.fn([]))
  const runTimers = () => timers.splice(0).forEach((fn) => fn())
  // The drawer's exit ends: its portal hides.
  const finishClose = () => { portal.hidden = true; flush(); runTimers() }
  const click = (target) => {
    const event = new CustomEvent('click', {})
    target.dispatchEvent(event)
  }
  const askOpen = (positioner, type) => positioner.dispatchEvent(new CustomEvent(type, { cancelable: true, detail: { open: true } }))
  return {
    api: context.window.templ.phoneSheet,
    document, calls, media, sheet, sheetBody, portal, flush, runTimers, finishClose, click, askOpen,
    menuTrigger, menuPopup, menuPositioner, newest, keepOpen,
    selectTrigger, selectPopup, selectPositioner, plain,
    comboTrigger, comboPopup, comboPositioner, berlin,
    plainPopup, plainPositioner, otherButton, dialogField,
    compose, composePositioner, composePopup, body,
  }
}

// same compares two elements without printing the whole tree.
function same(actual, expected, message) {
  assert.ok(actual === expected, message)
}

function test(name, fn) {
  fn()
  console.log('ok - ' + name)
}

test('a mobile-sheet menu opens in the sheet at phone width', () => {
  const t = setup()
  const accepted = t.askOpen(t.menuPositioner, 'dropdownmenu-open-change')
  assert.equal(accepted, false, 'the menu does not open next to its trigger')
  same(t.menuPopup.parentNode, t.sheetBody)
  assert.deepEqual(t.calls, ['drawer.open phone-sheet'])
  assert.equal(t.menuTrigger.getAttribute('aria-expanded'), 'true')
  assert.ok(t.menuTrigger.hasAttribute('data-popup-open'))
  assert.equal(t.sheet.getAttribute('aria-label'), 'Sort messages')
  assert.ok(t.api.holds('sort-menu'))
  assert.ok(t.api.holds(t.menuPositioner))
  assert.ok(t.api.holds(t.newest))
  assert.ok(!t.api.holds(t.otherButton))
})

test('wider screens and popups without mobile-sheet open as before', () => {
  const wide = setup({ phone: false })
  assert.equal(wide.askOpen(wide.menuPositioner, 'dropdownmenu-open-change'), true)
  same(wide.menuPopup.parentNode, wide.menuPositioner)
  assert.deepEqual(wide.calls, [])

  const t = setup()
  assert.equal(t.askOpen(t.plainPositioner, 'dropdownmenu-open-change'), true)
  same(t.plainPopup.parentNode, t.plainPositioner)
  assert.deepEqual(t.calls, [])
})

test('a menu item closes the sheet after the page handled it', () => {
  const t = setup()
  t.menuTrigger.focus()
  t.askOpen(t.menuPositioner, 'dropdownmenu-open-change')
  t.newest.focus()
  t.click(t.newest)
  assert.deepEqual(t.calls, ['drawer.open phone-sheet'], 'not before the page handled the press')
  t.runTimers()
  assert.deepEqual(t.calls, ['drawer.open phone-sheet', 'drawer.close phone-sheet'])
  assert.equal(t.menuTrigger.getAttribute('aria-expanded'), 'false')
  t.finishClose()
  same(t.menuPopup.parentNode, t.menuPositioner, 'the popup is back in its positioner')
  same(t.menuPositioner.firstElementChild, t.menuPopup)
  assert.equal(t.menuPositioner.childNodes.length, 1, 'no placeholder is left behind')
  same(t.document.activeElement, t.menuTrigger, 'focus is back on the trigger')
  assert.ok(!t.api.holds('sort-menu'))
})

test('an item that keeps its menu open keeps the sheet open', () => {
  const t = setup()
  t.askOpen(t.menuPositioner, 'dropdownmenu-open-change')
  t.click(t.keepOpen)
  t.runTimers()
  assert.deepEqual(t.calls, ['drawer.open phone-sheet'])
  assert.ok(t.api.holds('sort-menu'))
})

test('a select item sets the value and closes the sheet', () => {
  const t = setup()
  const changes = []
  t.document.addEventListener('select-change', (e) => changes.push(e.detail))
  t.askOpen(t.selectPositioner, 'select-open-change')
  same(t.selectPopup.parentNode, t.sheetBody)
  t.click(t.plain.firstElementChild)
  assert.equal(JSON.stringify(changes), JSON.stringify([{ value: 'plain', label: 'Plain text' }]))
  assert.deepEqual(t.calls, ['drawer.open phone-sheet', 'select.setValue format-select plain', 'drawer.close phone-sheet'])
  t.finishClose()
  same(t.selectPopup.parentNode, t.selectPositioner)
})

test('focus an item moved elsewhere stays there', () => {
  const t = setup()
  t.askOpen(t.menuPositioner, 'dropdownmenu-open-change')
  // The item opened a dialog, which took focus.
  t.dialogField.focus()
  t.api.close()
  t.finishClose()
  same(t.document.activeElement, t.dialogField)
})

test('focus an item gives back to the text it changed stays there', () => {
  const t = setup()
  // The menu opened while the person was writing there.
  t.dialogField.focus()
  t.askOpen(t.menuPositioner, 'dropdownmenu-open-change')
  t.newest.focus()
  t.click(t.newest)
  t.dialogField.focus()
  t.runTimers()
  t.finishClose()
  same(t.document.activeElement, t.dialogField)
})

test('the pressed control is the trigger of a popup a page opens itself', () => {
  const t = setup()
  // The phone toolbar's Filters button opens the menu from its own handler.
  t.otherButton.dispatchEvent(new CustomEvent('pointerdown', {}))
  t.askOpen(t.menuPositioner, 'dropdownmenu-open-change')
  assert.equal(t.otherButton.getAttribute('aria-expanded'), 'true')
  assert.equal(t.menuTrigger.getAttribute('aria-expanded'), 'false')
  assert.equal(t.sheet.getAttribute('aria-label'), 'Filters')
  t.api.close()
  t.finishClose()
  assert.equal(t.otherButton.getAttribute('aria-expanded'), 'false')
  same(t.document.activeElement, t.otherButton)
})

test('the sheet closes when its popup leaves the page or the screen grows', () => {
  const t = setup()
  t.askOpen(t.menuPositioner, 'dropdownmenu-open-change')
  // A swap replaced the menu's positioner.
  t.menuPositioner.remove()
  t.flush()
  assert.deepEqual(t.calls, ['drawer.open phone-sheet', 'drawer.close phone-sheet'])
  t.finishClose()
  same(t.menuPopup.parentNode, null, 'the popup goes with its positioner')

  const u = setup()
  u.askOpen(u.menuPositioner, 'dropdownmenu-open-change')
  u.media.matches = false
  u.media.listeners.forEach((fn) => fn())
  assert.deepEqual(u.calls, ['drawer.open phone-sheet', 'drawer.close phone-sheet'])
})

test('an item that opens another popup leaves that one in the sheet', () => {
  const t = setup()
  t.askOpen(t.menuPositioner, 'dropdownmenu-open-change')
  // The item's own handler opens the select, as Send later opens its popover.
  t.document.addEventListener('click', (e) => {
    if (e.target === t.newest) t.askOpen(t.selectPositioner, 'select-open-change')
  })
  t.click(t.newest)
  t.runTimers()
  assert.ok(t.api.holds('format-select'))
  assert.deepEqual(t.calls, ['drawer.open phone-sheet', 'drawer.open phone-sheet'])
})

test('another popup opening moves the shown one back first', () => {
  const t = setup()
  t.askOpen(t.menuPositioner, 'dropdownmenu-open-change')
  t.askOpen(t.selectPositioner, 'select-open-change')
  same(t.menuPopup.parentNode, t.menuPositioner)
  same(t.selectPopup.parentNode, t.sheetBody)
  assert.equal(t.sheetBody.children.length, 1)
  assert.equal(t.menuTrigger.getAttribute('aria-expanded'), 'false')
  assert.ok(t.api.holds('format-select'))
})

test('a menu in a modal dialog opens the sheet in that dialog, in the top layer', () => {
  const t = setup()
  t.askOpen(t.composePositioner, 'dropdownmenu-open-change')
  same(t.composePopup.parentNode, t.sheetBody)
  same(t.portal.parentNode, t.compose, 'the sheet is in the dialog, which hides the rest of the page from screen readers')
  assert.ok(t.portal.popoverOpen, 'the sheet shows over the dialog')
  t.api.close()
  t.finishClose()
  assert.ok(!t.portal.popoverOpen)
  same(t.composePopup.parentNode, t.composePositioner)

  same(t.portal.parentNode, t.body, 'the closed sheet is back in <body>')

  // A menu outside dialogs opens the sheet in <body>.
  t.askOpen(t.menuPositioner, 'dropdownmenu-open-change')
  same(t.portal.parentNode, t.body)
  assert.ok(t.portal.popoverOpen)
})

test('a menu in a dialog that is not modal opens the sheet in <body>', () => {
  const t = setup()
  t.compose.setAttribute('data-templ-modal', 'false')
  t.askOpen(t.composePositioner, 'dropdownmenu-open-change')
  same(t.portal.parentNode, t.body)
})

test('the sheet leaves a dialog that closes under it', () => {
  const t = setup()
  t.askOpen(t.composePositioner, 'dropdownmenu-open-change')
  // An item closed compose, which stays in the page, hidden.
  t.compose.removeAttribute('data-open')
  t.compose.dispatchEvent(new CustomEvent('dialog-close', {}))
  same(t.portal.parentNode, t.body, 'the sheet is back in <body>')
  assert.ok(!t.portal.popoverOpen)
  assert.ok(!t.api.holds('compose-more'))
  assert.deepEqual(t.calls, ['drawer.open phone-sheet', 'drawer.close phone-sheet'])
})

test('the sheet leaves a dialog that goes away under it', () => {
  const t = setup()
  t.askOpen(t.composePositioner, 'dropdownmenu-open-change')
  // An item closed compose, which took the dialog off the page.
  t.compose.remove()
  t.flush()
  same(t.portal.parentNode, t.body, 'the sheet stays on the page')
  assert.ok(!t.portal.popoverOpen)
  assert.ok(!t.api.holds('compose-more'))
  assert.deepEqual(t.calls, ['drawer.open phone-sheet', 'drawer.close phone-sheet'])

  // The next menu opens in the sheet as before.
  t.finishClose()
  t.askOpen(t.menuPositioner, 'dropdownmenu-open-change')
  same(t.menuPopup.parentNode, t.sheetBody)
})

test('a press that opens a select keeps the sheet open through its click', () => {
  const t = setup()
  const viewport = t.sheet.parentNode
  const dismissal = 'data-templ-disable-pointer-dismissal'
  // A select opens as the press starts; the click that ends the press lands
  // on its trigger, outside the sheet.
  t.selectTrigger.dispatchEvent(new CustomEvent('pointerdown', {}))
  t.askOpen(t.selectPositioner, 'select-open-change')
  assert.equal(viewport.getAttribute(dismissal), 'true', 'that click is no press outside')
  t.selectTrigger.dispatchEvent(new CustomEvent('pointerup', {}))
  t.click(t.selectTrigger)
  assert.equal(viewport.getAttribute(dismissal), 'true', 'until the click was handled')
  t.runTimers()
  assert.ok(!viewport.hasAttribute(dismissal), 'a press outside closes the sheet again')

  // A popup that opens on a click, after the press, leaves it as it is.
  const u = setup()
  u.menuTrigger.dispatchEvent(new CustomEvent('pointerdown', {}))
  u.menuTrigger.dispatchEvent(new CustomEvent('pointerup', {}))
  u.askOpen(u.menuPositioner, 'dropdownmenu-open-change')
  assert.ok(!u.sheet.parentNode.hasAttribute(dismissal))
})

test('a combobox opens in the sheet, and its item closes it', () => {
  const t = setup()
  const accepted = t.askOpen(t.comboTrigger, 'combobox-open-change')
  assert.equal(accepted, false)
  same(t.comboPopup.parentNode, t.sheetBody)
  same(t.api.positionerOf(t.comboPopup), t.comboPositioner, 'combobox.js finds its positioner from the popup')
  same(t.api.popupOf(t.comboPositioner), t.comboPopup)
  assert.equal(t.comboTrigger.getAttribute('aria-expanded'), 'true')
  // combobox.js takes the value; the sheet closes after it.
  t.click(t.berlin)
  assert.deepEqual(t.calls, ['drawer.open phone-sheet'])
  t.runTimers()
  assert.deepEqual(t.calls, ['drawer.open phone-sheet', 'drawer.close phone-sheet'])
  t.finishClose()
  same(t.comboPopup.parentNode, t.comboPositioner)
  same(t.api.positionerOf(t.comboPopup), null)
})
