// Checks the hover popover in components/popover/popover.js
// (listenForHover): a mouse resting on the trigger opens it, and a tap on a
// touch screen, which has no hover, or a key opens and closes it.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../components/popover/popover.js'), 'utf8')
const start = source.indexOf('  function listenForHover(content) {')
const end = source.indexOf('\n  }\n', start) + 4
assert.ok(start > 0 && end > start, 'listenForHover is in popover.js')

// An element that keeps its listeners, and contains what is inside it.
function element(inside = []) {
  const listeners = {}
  const el = {
    inside,
    contains: (node) => node === el || inside.includes(node),
    matches: () => true,
    addEventListener: (type, fn) => { (listeners[type] ||= []).push(fn) },
    removeEventListener: (type, fn) => { listeners[type] = (listeners[type] || []).filter((f) => f !== fn) },
    fire: (type, event) => (listeners[type] || []).forEach((fn) => fn({ target: el, relatedTarget: null, ...event })),
  }
  return el
}

function setup() {
  const icon = {}
  const trigger = element([icon])
  const popup = element()
  const content = { open: false }
  const timers = []
  const context = {
    triggersFor: () => [trigger],
    popupFor: () => popup,
    isOpen: (c) => c.open,
    requestOpenChange: (c, open) => { c.open = open },
    setTimeout: (fn) => { timers.push(fn); return timers.length },
    clearTimeout: (id) => { if (id) timers[id - 1] = null },
  }
  vm.runInNewContext(source.slice(start, end) + '\nthis.listenForHover = listenForHover', context)
  const cleanup = context.listenForHover(content)
  const runTimers = () => timers.splice(0).forEach((fn) => fn && fn())
  return { trigger, popup, content, icon, runTimers, cleanup }
}

const tap = (t, pointerType) => {
  t.trigger.fire('pointerdown', { pointerType })
  t.trigger.fire('click', { target: t.icon, detail: 1 })
}

let t = setup()
t.trigger.fire('pointerover', { pointerType: 'mouse' })
t.runTimers()
assert.equal(t.content.open, true, 'a mouse resting on the trigger opens it')
console.log('ok - a mouse opens it by hovering')

t = setup()
tap(t, 'touch')
assert.equal(t.content.open, true, 'a tap opens it')
tap(t, 'touch')
assert.equal(t.content.open, false, 'a second tap closes it')
console.log('ok - a tap opens and closes it')

t = setup()
tap(t, 'mouse')
assert.equal(t.content.open, false, 'a mouse click leaves it to the hover')
console.log('ok - a mouse click does not toggle it')

t = setup()
t.trigger.fire('click', { target: t.trigger, detail: 0 })
assert.equal(t.content.open, true, 'Enter opens it')
t.trigger.fire('click', { target: t.trigger, detail: 0 })
assert.equal(t.content.open, false, 'Enter again closes it')
console.log('ok - the keyboard opens and closes it')

t = setup()
t.cleanup()
tap(t, 'touch')
assert.equal(t.content.open, false, 'the listeners go with the popover')
console.log('ok - cleanup removes the tap')
