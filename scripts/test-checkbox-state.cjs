// Checks components/baseui/mirror.js and components/checkbox/checkbox-group.js.
// A script that sets .checked, .indeterminate or .disabled on the hidden input
// of a drawn checkbox, switch or radio redraws it, without a change event; a
// "select all" box checks and clears its group and shows all, some or none.
// A label set on the input moves to the drawn control.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const read = (file) => fs.readFileSync(path.join(__dirname, '..', file), 'utf8')

// A small DOM: inputs whose checked, disabled and indeterminate live on the
// prototype as in browsers, attribute selectors, change events that bubble
// to document, and a MutationObserver for the disabled attribute that
// reports after the current task.
class FakeEvent {
  constructor(type) { this.type = type; this.target = null }
}

const documentListeners = {}
const inputs = []
let observed = []
const observers = []

class HTMLInputElement {
  constructor(attrs = {}) {
    this.attrs = new Map(Object.entries(attrs))
    this._checked = false
    this._indeterminate = false
    inputs.push(this)
  }
  hasAttribute(name) { return this.attrs.has(name) }
  getAttribute(name) { return this.attrs.has(name) ? this.attrs.get(name) : null }
  setAttribute(name, value) {
    this.attrs.set(name, String(value))
    if (name === 'disabled' || name === 'aria-label') observed.push({ target: this, attributeName: name })
  }
  removeAttribute(name) {
    this.attrs.delete(name)
    if (name === 'disabled' || name === 'aria-label') observed.push({ target: this, attributeName: name })
  }
  matches(selector) { return selector.split(',').some((part) => matchOne(this, part.trim())) }
  dispatchEvent(event) {
    event.target = this
    for (const fn of documentListeners[event.type] || []) fn(event)
    return true
  }
}
Object.defineProperty(HTMLInputElement.prototype, 'checked', {
  configurable: true,
  get() { return this._checked },
  set(v) { this._checked = !!v },
})
Object.defineProperty(HTMLInputElement.prototype, 'indeterminate', {
  configurable: true,
  get() { return this._indeterminate },
  set(v) { this._indeterminate = !!v },
})
Object.defineProperty(HTMLInputElement.prototype, 'disabled', {
  configurable: true,
  get() { return this.attrs.has('disabled') },
  set(v) { if (v) this.setAttribute('disabled', ''); else this.removeAttribute('disabled') },
})

// input[a="v"][b]:not([c]) and the like.
function matchOne(el, selector) {
  let rest = selector.replace(/^input/, '')
  const nots = []
  rest = rest.replace(/:not\(\[([\w-]+)\]\)/g, (_, name) => { nots.push(name); return '' })
  for (const m of rest.matchAll(/\[([\w-]+)(?:="([^"]*)")?\]/g)) {
    if (!el.hasAttribute(m[1])) return false
    if (m[2] !== undefined && el.getAttribute(m[1]) !== m[2]) return false
  }
  return nots.every((name) => !el.hasAttribute(name))
}

class Span {
  constructor() { this.attrs = new Map(); this.tabIndex = 0; this.parts = [] }
  hasAttribute(name) { return this.attrs.has(name) }
  setAttribute(name, value) { this.attrs.set(name, String(value)) }
  removeAttribute(name) { this.attrs.delete(name) }
  toggleAttribute(name, on) { if (on) this.attrs.set(name, ''); else this.attrs.delete(name) }
  querySelectorAll() { return this.parts }
}

const registered = []
const context = {
  HTMLInputElement,
  Event: FakeEvent,
  CSS: { escape: (s) => s },
  MutationObserver: class {
    constructor(fn) { this.fn = fn; this.targets = new Set(); observers.push(this) }
    observe(target) { this.targets.add(target) }
  },
  document: {
    addEventListener(type, fn) { (documentListeners[type] = documentListeners[type] || []).push(fn) },
    querySelector(selector) { return inputs.find((el) => el.matches(selector)) || null },
    querySelectorAll(selector) { return inputs.filter((el) => el.matches(selector)) },
  },
}
context.window = context
context.window.templ = { lifecycle: { register: (selector, hooks) => registered.push({ selector, hooks }) } }
vm.createContext(context)
vm.runInContext(read('components/baseui/mirror.js'), context)
vm.runInContext(read('components/checkbox/checkbox-group.js'), context)
const { mirror, syncDisabled } = context.window.templ

// Runs what the MutationObserver would report once the task ends.
function flushObservers() {
  const records = observed
  observed = []
  for (const observer of observers) {
    const mine = records.filter((r) => observer.targets.has(r.target))
    if (mine.length) observer.fn(mine)
  }
}

let changes = 0
documentListeners.change = documentListeners.change || []
documentListeners.change.unshift(() => changes++)

// A script's write redraws the control, once per real change.
{
  const input = new HTMLInputElement()
  const calls = []
  mirror(input, 'checkbox', (name) => calls.push(name))
  input.checked = true
  input.checked = true
  input.indeterminate = true
  assert.deepEqual(calls, ['checked', 'indeterminate'])
  assert.equal(input.checked, true, 'the value still reads back')
  assert.equal(changes, 0, 'a script write fires no change event, as on a native input')

  // Set up again under the same key, it replaces its listener; another key adds one.
  const again = []
  mirror(input, 'checkbox', (name) => again.push(name))
  const other = []
  mirror(input, 'checkbox-group', (name) => other.push(name))
  input.checked = false
  assert.deepEqual(calls, ['checked', 'indeterminate'], 'the replaced listener is not called')
  assert.deepEqual(again, ['checked'])
  assert.deepEqual(other, ['checked'])
}

// A disabled attribute set by a script or a swap redraws it too.
{
  const input = new HTMLInputElement()
  const calls = []
  mirror(input, 'switch', (name) => calls.push(name))
  input.setAttribute('disabled', '')
  flushObservers()
  assert.deepEqual(calls, ['disabled'])
}

// A label a script sets on the input moves to the control people reach.
{
  const input = new HTMLInputElement()
  const root = new Span()
  mirror(input, 'checkbox', (name) => { if (name === 'aria-label') context.window.templ.moveLabel(root, input) })
  input.setAttribute('aria-label', 'Deselect all')
  flushObservers()
  assert.equal(root.attrs.get('aria-label'), 'Deselect all')
  assert.equal(input.hasAttribute('aria-label'), false)
  flushObservers()
  assert.equal(root.attrs.get('aria-label'), 'Deselect all', 'removing it from the input leaves the moved one')
}

// The drawn control follows disabled and gets its own tab stop back.
{
  const input = new HTMLInputElement()
  const root = new Span()
  const thumb = new Span()
  root.parts = [thumb]
  root.tabIndex = -1 // a row check out of the tab order on purpose
  input.disabled = true
  syncDisabled(root, input)
  assert.equal(root.hasAttribute('data-disabled'), true)
  assert.equal(root.attrs.get('aria-disabled'), 'true')
  assert.equal(thumb.hasAttribute('data-disabled'), true)
  assert.equal(root.tabIndex, -1)
  input.disabled = false
  syncDisabled(root, input)
  assert.equal(root.hasAttribute('data-disabled'), false)
  assert.equal(root.hasAttribute('aria-disabled'), false)
  assert.equal(root.tabIndex, -1, 'enabled again, it keeps the tab stop it had')

  const plain = new Span()
  input.disabled = true
  syncDisabled(plain, input)
  input.disabled = false
  syncDisabled(plain, input)
  assert.equal(plain.tabIndex, 0)
}

// A "select all" box and its group (components/checkbox/checkbox-group.js).
{
  const group = { 'data-checkbox-group': 'folders' }
  const parent = new HTMLInputElement({ ...group, 'data-checkbox-group-parent': '' })
  const a = new HTMLInputElement(group)
  const b = new HTMLInputElement(group)
  const outsider = new HTMLInputElement({ 'data-checkbox-group': 'other' })
  const init = (selector) => registered.find((r) => r.selector === selector).hooks.init
  for (const box of [a, b, outsider]) init('input[data-checkbox-group]:not([data-checkbox-group-parent])')(box)
  init('input[data-checkbox-group][data-checkbox-group-parent]')(parent)
  assert.equal(parent.checked, false)
  assert.equal(parent.indeterminate, false)

  // Checking one shows the parent mixed.
  a.checked = true
  a.dispatchEvent(new FakeEvent('change'))
  assert.equal(parent.checked, false)
  assert.equal(parent.indeterminate, true)

  // The parent's click checks every box of its group, and each tells its
  // listeners; the other group is left alone.
  changes = 0
  parent.checked = true
  parent.dispatchEvent(new FakeEvent('change'))
  assert.equal(a.checked, true)
  assert.equal(b.checked, true)
  assert.equal(outsider.checked, false)
  assert.equal(parent.indeterminate, false)
  assert.equal(parent.checked, true)
  assert.equal(changes, 2, 'the parent, and b which changed')

  // A script that clears a member updates the parent through its change.
  b.checked = false
  assert.equal(parent.checked, false)
  assert.equal(parent.indeterminate, true)
}

console.log('checkbox state: ok')
