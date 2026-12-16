const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// Each message of a conversation keeps its menu's and its action tooltips'
// content in a template (lazyContent in internal/views/mailview.templ) until
// the pointer or focus first reaches it. setupLazyContent in app.js then puts
// the content in the page, once; a tooltip reached by keyboard focus is
// opened, since the focus that would have opened it came before it existed.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('// Menus and tooltips that every message of a conversation repeats')
const end = source.indexOf('function tooltipContentOf(element)', start)
assert(start > 0 && end > start, 'found setupLazyContent in app.js')

const listeners = {}
const opened = []
const document = { addEventListener(type, fn, capture) { listeners[type] = { fn, capture } } }
const window = { templ: { tooltip: { open(el) { opened.push(el) } } } }
vm.runInNewContext(source.slice(start, end) + '\nsetupLazyContent()', { document, window })
assert.equal(listeners.pointerover.capture, true, 'it runs before the trigger sees the pointer')
assert.equal(listeners.focusin.capture, true, 'it runs before the trigger sees focus')

// A scope with a trigger and two templates of content.
function makeScope() {
  const built = []
  const template = (name) => ({
    content: name,
    replaceWith(content) { built.push(content); scope.templates.splice(scope.templates.indexOf(this), 1) },
  })
  const scope = {
    templates: [template('menu'), template('tooltip')],
    querySelectorAll(sel) { assert.equal(sel, 'template[data-lazy-content]'); return this.templates.slice() },
  }
  const trigger = (focusVisible) => ({
    closest(sel) { return sel === '[data-lazy-scope]' ? scope : null },
    matches(sel) { assert.equal(sel, ':focus-visible'); return focusVisible },
  })
  return { scope, built, trigger }
}

// The pointer reaches a trigger: its content goes into the page, once.
const a = makeScope()
const pointed = a.trigger(false)
listeners.pointerover.fn({ type: 'pointerover', target: pointed })
assert.deepEqual(a.built, ['menu', 'tooltip'], 'the content goes in where its template was')
assert.deepEqual(opened, [], 'the pointer opens tooltips itself')
listeners.pointerover.fn({ type: 'pointerover', target: pointed })
assert.equal(a.built.length, 2, 'built only once')

// Keyboard focus reaches a trigger: the content goes in and its tooltip opens.
const b = makeScope()
const focused = b.trigger(true)
listeners.focusin.fn({ type: 'focusin', target: focused })
assert.equal(b.built.length, 2)
assert.deepEqual(opened, [focused], 'a tooltip reached by keyboard opens')
listeners.focusin.fn({ type: 'focusin', target: focused })
assert.equal(opened.length, 1, 'only when it was just built')

// Focus from a click doesn't open a tooltip.
const c = makeScope()
listeners.focusin.fn({ type: 'focusin', target: c.trigger(false) })
assert.equal(c.built.length, 2)
assert.equal(opened.length, 1)

// The pointer anywhere else builds nothing.
listeners.pointerover.fn({ type: 'pointerover', target: { closest: () => null } })
listeners.pointerover.fn({ type: 'pointerover', target: {} })

console.log('Message menus and tooltips are built when first reached.')
