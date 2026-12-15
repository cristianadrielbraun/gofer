// Checks Gofer's toasts: showGoferToast, updateGoferToast and
// dismissGoferToast in assets/js/app.js on top of v2's toast
// (components/toast/toast.js) with Gofer's changes. A toast keeps the id it
// was shown with and replaces the one with that id; its title, description,
// progress bar and actions keep their order; the close button, the time bar
// and the card's click come and go with their options; a toast that can't
// be closed is not closed with Escape or a swipe; the time bar stops while
// the timers are paused; the viewport goes back on top of the top layer
// for a new toast; and a toast the server asks for with a negative timeout
// stays until it's closed. Gofer's toaster (Expand) keeps the toasts
// spread out without the pointer over them.
//
// The parts are the ones components/toast/toast.templ renders, which
// TestToasterRendersTheParts in components/toast checks.
//
// Run with a path to check another copy, such as shadcn-templ's original:
//   node scripts/test-toast.cjs path/to/toast.js
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const toastSource = fs.readFileSync(process.argv[2] || path.join(__dirname, '../components/toast/toast.js'), 'utf8')
const appSource = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => {
  const from = appSource.indexOf(start)
  const to = appSource.indexOf(end, from)
  assert.ok(from >= 0 && to > from, 'found ' + start)
  return appSource.slice(from, to)
}

// A small DOM: elements with attributes, children and text, the selectors
// toast.js uses (tags and attributes, comma lists), events that bubble, and
// popovers that remember the order they were shown in.
let topLayer = []

function parseSelector(selector) {
  return selector.split(',').map((part) => {
    part = part.trim()
    const tag = /^[a-z]+/i.exec(part)
    const attrs = [...part.matchAll(/\[([\w-]+)(?:="([^"]*)")?\]/g)].map((m) => [m[1], m[2]])
    const pseudo = /:([\w-]+)$/.exec(part)
    return { tag: tag && tag[0].toUpperCase(), attrs, pseudo: pseudo && pseudo[1] }
  })
}

class Text {
  constructor(text) {
    this.nodeType = 3
    this.data = text
    this.parentElement = null
  }
  get textContent() { return this.data }
  cloneNode() { return new Text(this.data) }
  remove() { if (this.parentElement) this.parentElement.removeChild(this) }
  get nextSibling() { return sibling(this, 1) }
}

function sibling(node, step) {
  const parent = node.parentElement
  if (!parent) return null
  return parent.childNodes[parent.childNodes.indexOf(node) + step] || null
}

class Style {
  setProperty(name, value) { this[name] = value }
  removeProperty(name) { delete this[name] }
}

class Element {
  constructor(tag, attrs = {}, ...children) {
    this.nodeType = 1
    this.tagName = tag.toUpperCase()
    this.attrs = new Map(Object.entries(attrs))
    this.childNodes = []
    this.parentElement = null
    this.style = new Style()
    this.listeners = {}
    this.disabled = false
    this.offsetHeight = 40
    if (tag === 'template') this.content = new Element('fragment')
    for (const child of children) (this.content || this).append(child)
  }
  get id() { return this.attrs.get('id') || '' }
  set id(value) { this.attrs.set('id', value) }
  get children() { return this.childNodes.filter((n) => n.nodeType === 1) }
  get firstElementChild() { return this.children[0] || null }
  get firstChild() { return this.childNodes[0] || null }
  get nextSibling() { return sibling(this, 1) }
  get isConnected() {
    let node = this
    while (node.parentElement) node = node.parentElement
    return node === html
  }
  get textContent() { return this.childNodes.map((n) => n.textContent).join('') }
  set textContent(value) {
    this.childNodes.forEach((n) => { n.parentElement = null })
    this.childNodes = []
    if (value !== '') this.append(new Text(String(value)))
  }
  getAttribute(name) { return this.attrs.has(name) ? this.attrs.get(name) : null }
  setAttribute(name, value) { this.attrs.set(name, String(value)) }
  removeAttribute(name) { this.attrs.delete(name) }
  hasAttribute(name) { return this.attrs.has(name) }
  toggleAttribute(name, force) {
    const on = force === undefined ? !this.attrs.has(name) : force
    if (on) this.attrs.set(name, '')
    else this.attrs.delete(name)
    return on
  }
  matches(selector) {
    return parseSelector(selector).some(({ tag, attrs, pseudo }) => {
      if (tag && tag !== this.tagName) return false
      if (!attrs.every(([name, value]) => this.attrs.has(name) && (value === undefined || this.attrs.get(name) === value))) return false
      if (pseudo === 'popover-open') return topLayer.includes(this)
      return !pseudo
    })
  }
  closest(selector) {
    for (let node = this; node && node.nodeType === 1; node = node.parentElement) if (node.matches(selector)) return node
    return null
  }
  contains(other) {
    for (let node = other; node; node = node.parentElement) if (node === this) return true
    return false
  }
  descendants() {
    const out = []
    for (const child of this.children) out.push(child, ...child.descendants())
    return out
  }
  querySelectorAll(selector) { return this.descendants().filter((el) => el.matches(selector)) }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null }
  removeChild(node) {
    this.childNodes.splice(this.childNodes.indexOf(node), 1)
    node.parentElement = null
  }
  insertBefore(node, ref) {
    if (node.parentElement) node.parentElement.removeChild(node)
    const index = ref ? this.childNodes.indexOf(ref) : this.childNodes.length
    this.childNodes.splice(index < 0 ? this.childNodes.length : index, 0, node)
    node.parentElement = this
    return node
  }
  append(...nodes) { nodes.forEach((n) => this.insertBefore(typeof n === 'string' ? new Text(n) : n, null)) }
  prepend(node) { this.insertBefore(node, this.childNodes[0] || null) }
  remove() { if (this.parentElement) this.parentElement.removeChild(this) }
  replaceChildren(...nodes) {
    this.childNodes.forEach((n) => { n.parentElement = null })
    this.childNodes = []
    this.append(...nodes)
  }
  replaceWith(node) {
    const parent = this.parentElement
    parent.insertBefore(node, this)
    parent.removeChild(this)
  }
  cloneNode(deep) {
    const copy = new Element(this.tagName.toLowerCase(), Object.fromEntries(this.attrs))
    if (deep) for (const child of (this.content || this).childNodes) (copy.content || copy).append(child.cloneNode(true))
    return copy
  }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn) }
  removeEventListener(type, fn) { this.listeners[type] = (this.listeners[type] || []).filter((f) => f !== fn) }
  showPopover() {
    assert.ok(!topLayer.includes(this), 'showPopover on a shown popover')
    topLayer.push(this)
  }
  hidePopover() {
    assert.ok(topLayer.includes(this), 'hidePopover on a hidden popover')
    topLayer = topLayer.filter((el) => el !== this)
  }
  setPointerCapture() {}
}

// dispatch sends an event to target and its ancestors, like a bubbling
// DOM event, and says whether a listener called preventDefault.
function dispatch(target, type, props = {}) {
  let stopped = false
  const event = {
    type, target, button: 0, pointerId: 1, pointerType: 'mouse', clientX: 0, clientY: 0, ...props,
    defaultPrevented: false,
    preventDefault() { this.defaultPrevented = true },
    stopPropagation() { stopped = true },
  }
  for (let node = target; node && !stopped; node = node.parentElement) {
    for (const fn of [...(node.listeners[type] || [])]) fn(event)
  }
  return event
}

const h = (tag, attrs, ...children) => new Element(tag, attrs, ...children)
const slot = (name, attrs = {}, ...children) => h('div', { 'data-slot': name, ...attrs }, ...children)

// The Toaster as components/toast/toast.templ renders it.
const viewport = slot('toast-viewport', { popover: 'manual', 'data-templ-timeout': '5000', 'data-templ-limit': '3', 'data-templ-expand': 'true' })
const icon = (type) => h('template', { 'data-templ-toast-icon': type }, h('svg', { 'data-toast-icon': type === 'loading' ? 'spinner' : type }))
const portal = h('div', { 'data-base-ui-portal': '', 'data-slot': 'toast-portal' },
  viewport,
  h('template', { 'data-templ-toast-list': '' },
    slot('toast', { class: 'gofer-toast-card' },
      slot('toast-content', { class: 'gofer-toast-content' },
        slot('toast-countdown', { class: 'gofer-toast-progress-wrap' }, h('div', { class: 'gofer-toast-progress' })),
        h('span', {},
          h('p', { 'data-slot': 'toast-title' }),
          h('p', { 'data-slot': 'toast-description' }),
          slot('toast-progress', {}, slot('toast-progress-bar')),
          slot('toast-actions', {},
            h('span', { 'data-slot': 'toast-action-label' }),
            h('button', { type: 'button', 'data-slot': 'toast-action' }))),
        h('button', { type: 'button', 'data-slot': 'toast-close', 'aria-label': 'Close' }, 'x')))),
  icon('success'), icon('info'), icon('warning'), icon('error'), icon('loading'))
const body = h('body', {}, portal)
const html = h('html', {}, body)

const timers = new Map()
let timerID = 0
const finishing = []
const lifecycle = {}
const document = {
  activeElement: null,
  documentElement: html,
  body,
  addEventListener() {},
  removeEventListener() {},
  getElementById: (id) => html.descendants().find((el) => el.id === id) || null,
  createElement: (tag) => h(tag),
}
const context = vm.createContext({
  document,
  queueMicrotask,
  getComputedStyle: () => ({ transform: 'none' }),
  ResizeObserver: class { observe() {} disconnect() {} },
  MutationObserver: class { observe() {} disconnect() {} },
  setTimeout: (fn, ms) => { timers.set(++timerID, { fn, ms }); return timerID },
  clearTimeout: (id) => timers.delete(id),
  AbortController,
  goferT: (key) => key,
})
context.window = context
context.addEventListener = () => {}
context.removeEventListener = () => {}
context.templ = {
  lifecycle: { register: (selector, part) => { lifecycle[selector] = part } },
  transition: { animationsFinished: (el, done) => finishing.push(done) },
  focusManager: { createFocusGuard: () => h('span') },
}
vm.runInContext(toastSource, context)
vm.runInContext(slice('var _goferToastCount = 0', 'var _mailSyncRunID'), context)
lifecycle['[data-slot="toast-viewport"]'].init(viewport)

const settle = () => new Promise((resolve) => setImmediate(resolve))
const part = (toast, name) => toast.querySelector(`[data-slot="${name}"]`)
const textParts = (toast) => toast.querySelector('span').children.map((el) => el.getAttribute('data-slot'))

async function main() {
  // A toast is there as soon as it's shown, with the id it was shown with,
  // in a viewport in the top layer.
  let undone = 0
  let clicked = 0
  const moved = context.showGoferToast({
    id: 'mail-moved', title: 'Lunch on Friday?', description: 'Moved to Archive', variant: 'success', icon: 'success',
    duration: 5000, dismissible: true, secondaryActionLabel: 'Undo', onSecondaryAction: () => { undone++ },
  })
  assert.ok(moved, 'showGoferToast returns the toast')
  assert.equal(moved.id, 'mail-moved')
  assert.equal(moved.parentElement, viewport)
  assert.deepEqual(topLayer, [viewport], 'the viewport shows in the top layer')
  await settle()
  assert.deepEqual(textParts(moved), ['toast-title', 'toast-description', 'toast-actions'])
  assert.equal(part(moved, 'toast-title').textContent, 'Lunch on Friday?')
  assert.equal(moved.getAttribute('data-variant'), 'success')
  assert.equal(part(moved, 'toast-content').firstElementChild.getAttribute('data-toast-icon'), 'success', 'the icon comes first')
  assert.ok(part(moved, 'toast-close'), 'a dismissible toast has a close button')
  assert.equal(part(moved, 'toast-countdown').style['--gofer-toast-countdown'], '5000ms', 'the time bar lasts as long as the toast')
  assert.equal(part(moved, 'toast-content').getAttribute('role'), null, 'a toast without onClick is no button')

  // Its actions are buttons that run their handler and not the card's.
  const undo = part(moved, 'toast-action')
  assert.equal(undo.textContent, 'Undo')
  dispatch(undo, 'click')
  assert.equal(undone, 1)

  // A second toast stacks with the first and puts the viewport back on top
  // of what opened in the top layer since.
  const menu = h('div', { popover: 'manual' })
  body.append(menu)
  menu.showPopover()
  const second = context.showGoferToast({ title: 'Saved', icon: 'info', duration: 3000 })
  assert.notEqual(second.id, 'mail-moved')
  assert.deepEqual(topLayer, [menu, viewport], 'a new toast is above the menu')
  await settle()
  assert.equal(part(second, 'toast-close'), null, 'a toast is not dismissible unless asked')
  assert.equal(part(second, 'toast-actions'), null, 'no actions, no row')

  // Gofer's toaster keeps its toasts spread out, each readable, without
  // the pointer over them, and their timers keep running.
  for (const el of [moved, second]) {
    assert.ok(el.hasAttribute('data-expanded'), 'spread out without hovering')
    assert.ok(part(el, 'toast-content').hasAttribute('data-expanded'), 'its text shows')
  }
  assert.ok(viewport.hasAttribute('data-expanded'))
  assert.ok(!viewport.hasAttribute('data-timers-paused'), 'spread out is not paused')

  // The time bars stop while the pointer is over the toasts.
  dispatch(viewport, 'mouseenter')
  assert.ok(viewport.hasAttribute('data-timers-paused'))
  dispatch(viewport, 'mouseleave')
  assert.ok(!viewport.hasAttribute('data-timers-paused'))

  // Showing the same id again changes that toast: a sending toast becomes
  // sent, with a new timer, so the time bar starts over.
  const sending = context.showGoferToast({ id: 'compose-status-toast', title: 'Sending', icon: 'spinner', duration: 0 })
  await settle()
  assert.equal(part(sending, 'toast-countdown'), null, 'no timer, no time bar')
  assert.equal(part(sending, 'toast-content').firstElementChild.getAttribute('data-toast-icon'), 'spinner')
  const sent = context.showGoferToast({ id: 'compose-status-toast', title: 'Sent', icon: 'success', variant: 'success', duration: 5000, dismissible: true })
  assert.equal(sent, sending, 'the same toast')
  await settle()
  assert.equal(part(sent, 'toast-title').textContent, 'Sent')
  assert.equal(part(sent, 'toast-content').firstElementChild.getAttribute('data-toast-icon'), 'success')
  const bar = part(sent, 'toast-countdown').firstElementChild
  assert.ok(part(sent, 'toast-close'))
  context.showGoferToast({ id: 'compose-status-toast', title: 'Sent', icon: 'success', duration: 5000, dismissible: true })
  await settle()
  assert.notEqual(part(sent, 'toast-countdown').firstElementChild, bar, 'a new timer starts the time bar over')

  // A progress bar sits under the description, and updateGoferToast moves
  // it and changes the words.
  const transfer = context.showGoferToast({
    id: 'mail-transfer-1', title: 'Moving 4 emails', description: 'Starting', icon: 'spinner', progress: 20,
    width: 'min(24rem, calc(100vw - 2rem))', actions: [{ label: 'Details', onClick() {} }, { label: 'Hide', onClick() {} }],
  })
  await settle()
  assert.deepEqual(textParts(transfer), ['toast-title', 'toast-description', 'toast-progress', 'toast-actions'])
  assert.equal(part(transfer, 'toast-progress-bar').style.width, '20%')
  assert.equal(transfer.style.width, 'calc(min(24rem, calc(100vw - 2rem)) - 2rem)', 'width is the room with the 1rem edge')
  const details = part(transfer, 'toast-action')
  context.updateGoferToast(transfer, { description: '2 of 4', progress: 50 })
  await settle()
  assert.equal(part(transfer, 'toast-description').textContent, '2 of 4')
  assert.equal(part(transfer, 'toast-progress-bar').style.width, '50%')
  assert.equal(part(transfer, 'toast-action'), details, 'the same actions are not made again')

  // A toast that can't be closed is not closed with Escape or swiped.
  document.activeElement = transfer
  dispatch(transfer, 'keydown', { key: 'Escape' })
  dispatch(part(transfer, 'toast-title'), 'pointerdown')
  await settle()
  assert.ok(!transfer.hasAttribute('data-ending-style'), 'Escape leaves it')
  assert.ok(!transfer.hasAttribute('data-swiping'), 'no swipe starts')
  document.activeElement = null

  // A description shown first and a title added later keep their order.
  const later = context.showGoferToast({ id: 'later', description: 'Checking the folders' })
  await settle()
  assert.deepEqual(textParts(later), ['toast-description'])
  context.updateGoferToast(later, { title: 'Sync' })
  await settle()
  assert.deepEqual(textParts(later), ['toast-title', 'toast-description'])

  // A toast with onClick is a button; its close button and actions are not
  // part of that button's click.
  const missing = context.showGoferToast({
    id: 'mail-missing-folder', title: 'No Trash folder', icon: 'error', variant: 'error', duration: 10000, dismissible: true,
    actionLabel: 'Choose a folder', onClick: () => { clicked++ },
  })
  await settle()
  const card = part(missing, 'toast-content')
  assert.equal(card.getAttribute('role'), 'button')
  assert.equal(card.getAttribute('tabindex'), '0')
  assert.equal(part(missing, 'toast-action-label').textContent, 'Choose a folder')
  assert.equal(part(missing, 'toast-action'), null, 'words, not a button')
  dispatch(part(missing, 'toast-title'), 'click')
  assert.equal(clicked, 1)
  dispatch(card, 'keydown', { key: 'Enter' })
  assert.equal(clicked, 2)
  dispatch(part(missing, 'toast-close'), 'click')
  assert.equal(clicked, 2, 'closing is no click on the card')
  await settle()
  assert.ok(missing.hasAttribute('data-ending-style'), 'the close button closes it')

  // dismissGoferToast takes the element or the id; the toast leaves once
  // its exit animation has finished.
  context.dismissGoferToast('mail-moved')
  await settle()
  assert.ok(moved.hasAttribute('data-ending-style'))
  assert.equal(part(moved, 'toast-countdown').parentElement, part(moved, 'toast-content'), 'the time bar stays while it leaves')
  finishing.splice(0).forEach((done) => done())
  await settle()
  assert.ok(!moved.isConnected, 'gone after its exit animation')
  assert.equal(document.getElementById('mail-moved'), null)

  // A toast the server asks for: a negative timeout keeps it until it's
  // closed, and its type colors the card.
  const stub = h('div', { 'data-templ-toast': '', 'data-templ-type': 'error', 'data-templ-timeout': '-1', 'data-templ-description': 'Refused.' })
  body.append(stub)
  const before = new Set(viewport.children)
  lifecycle['[data-templ-toast]'].init(stub)
  await settle()
  assert.ok(!stub.isConnected, 'the request is taken out of the page')
  const refused = viewport.children.find((el) => !before.has(el))
  assert.equal(part(refused, 'toast-description').textContent, 'Refused.')
  assert.equal(refused.getAttribute('data-variant'), 'error')
  assert.equal(part(refused, 'toast-countdown'), null, 'no timer')
  assert.ok(part(refused, 'toast-close'), 'server toasts can be closed')

  // When the last toast is gone, the viewport leaves the top layer.
  context.templ.toast.close()
  await settle()
  finishing.splice(0).forEach((done) => done())
  await settle()
  assert.equal(viewport.children.length, 0)
  assert.ok(!topLayer.includes(viewport))

  console.log('toast tests passed')
}

main().catch((error) => {
  console.error(error)
  process.exit(1)
})
