// Checks how assets/js/dialog.js closes a dialog on a click on its
// backdrop: a click pressed and let go on the backdrop closes it, and a
// click that only ends on the dialog element, such as a press on a select
// whose phone sheet opens in the dialog, leaves it open.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/dialog.js'), 'utf8')

function setup() {
  const listeners = {}
  const attrs = {'data-tui-dialog-show-modal': 'true'}
  // A trigger inside the dialog, such as a select's.
  const trigger = {}
  const dialog = {
    open: true,
    dataset: {},
    closed: 0,
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn) },
    getAttribute(name) { return name in attrs ? attrs[name] : null },
    setAttribute(name, value) { attrs[name] = String(value) },
    removeAttribute(name) { delete attrs[name] },
    close() { this.open = false; this.closed++ },
  }
  const root = {
    id: 'rule-dialog',
    matches: (selector) => selector === '[data-tui-dialog]',
    closest: () => null,
    hasAttribute: () => false,
    getAttribute: () => null,
    setAttribute() {},
    removeAttribute() {},
    querySelector: (selector) => (selector === '[data-tui-dialog-content]' ? dialog : null),
    querySelectorAll: () => [],
  }
  trigger.closest = () => null
  dialog.closest = () => root
  let timer = null
  const document = {
    readyState: 'complete',
    addEventListener() {},
    getElementById: () => null,
    querySelector: () => null,
    querySelectorAll: (selector) => (selector === '[data-tui-dialog]' ? [root] : []),
  }
  const window = {setTimeout: (fn) => { timer = fn; return 1 }, clearTimeout() {}}
  vm.runInNewContext(source, {window, document})
  const fire = (type, target) => (listeners[type] || []).forEach((fn) => fn({type, target}))
  const runTimer = () => { if (timer) { const fn = timer; timer = null; fn() } }
  return {dialog, trigger, fire, runTimer}
}

function test(name, fn) {
  fn()
  console.log('ok - ' + name)
}

test('a click pressed on the backdrop closes the dialog', () => {
  const t = setup()
  t.fire('pointerdown', t.dialog)
  t.fire('click', t.dialog)
  t.runTimer()
  assert.equal(t.dialog.closed, 1)
})

test('a click pressed inside that ends on the dialog element leaves it open', () => {
  const t = setup()
  t.fire('pointerdown', t.trigger)
  // The phone sheet opened in the dialog under the finger: the browser
  // sends the click to the element holding both, the dialog.
  t.fire('click', t.dialog)
  t.runTimer()
  assert.equal(t.dialog.closed, 0)
  assert.equal(t.dialog.open, true)
})

test('a click with no press seen, such as from the keyboard, still closes on the backdrop', () => {
  const t = setup()
  t.fire('click', t.dialog)
  t.runTimer()
  assert.equal(t.dialog.closed, 1)
})

test('a press inside does not stop a later backdrop click', () => {
  const t = setup()
  t.fire('pointerdown', t.trigger)
  t.fire('click', t.dialog)
  t.fire('pointerdown', t.dialog)
  t.fire('click', t.dialog)
  t.runTimer()
  assert.equal(t.dialog.closed, 1)
})
