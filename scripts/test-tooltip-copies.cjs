const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// A tooltip's trigger names its text by id. app.js copies some tooltips from
// a <template> (filter pills, sync errors, the contacts sort dialog), so each
// copy gets ids of its own: otherwise every copy would show the first copy's
// text. A toolbar menu's tooltip stays shut while its menu is open.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (from, to) => {
  const start = source.indexOf(from)
  const end = source.indexOf(to, start) + to.length
  assert(start > 0 && end > start, 'Missing ' + from)
  return source.slice(start, end)
}

// A tiny element: attributes, children and the few lookups the code uses.
class El {
  constructor(attrs = {}, children = []) { this.attrs = {...attrs}; this.children = children }
  get id() { return this.attrs.id || '' }
  set id(value) { this.attrs.id = value }
  getAttribute(name) { return name in this.attrs ? this.attrs[name] : null }
  setAttribute(name, value) { this.attrs[name] = String(value) }
  all() { return this.children.flatMap((child) => [child, ...child.all()]) }
  test(selector) {
    if (selector.startsWith('#')) return this.id === selector.slice(1)
    const name = selector.match(/^\[([^\]=]+)\]$/)
    if (name) return name[1] in this.attrs
    throw new Error('unexpected selector ' + selector)
  }
  matches(selector) { return this.test(selector) }
  querySelectorAll(selector) { return this.all().filter((el) => el.test(selector)) }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null }
}

const copy = () => {
  const text = new El({id: 'tip-from-server'})
  const trigger = new El({'data-templ-tooltip-trigger': 'tip-from-server'})
  return {root: new El({}, [trigger, new El({}, [text])]), trigger, text}
}

const context = {CSS: {escape: (value) => value}}
vm.runInNewContext(slice('var renewedTooltipCount = 0', '\n}\n'), context)
const first = copy()
const second = copy()
context.renewTooltipIds(first.root)
context.renewTooltipIds(second.root)
assert.notEqual(first.text.id, second.text.id, 'each copy has its own text id')
assert.equal(first.trigger.getAttribute('data-templ-tooltip-trigger'), first.text.id, 'a copy points at its own text')
assert.equal(second.trigger.getAttribute('data-templ-tooltip-trigger'), second.text.id, 'so does the next one')

// A trigger that is the copy itself also gets a new id.
const self = new El({'data-templ-tooltip-trigger': 'tip-from-server'}, [new El({id: 'tip-from-server'})])
context.renewTooltipIds(self)
assert.equal(self.getAttribute('data-templ-tooltip-trigger'), self.children[0].id)
assert.notEqual(self.children[0].id, 'tip-from-server')

// The menu guard: a tooltip asked to open over its open menu is refused.
let listener
// The button is the tooltip's trigger and the menu's: it names the menu's
// popup in data-templ-controls.
const menu = {open: false, matches: (selector) => selector === '[data-slot="dropdown-menu-content"]'}
const button = {getAttribute: (name) => (name === 'data-templ-controls' ? 'menu-popup' : null)}
const guard = {
  CSS: context.CSS,
  document: {
    addEventListener(name, fn) { assert.equal(name, 'tooltip-open-change'); listener = fn },
    querySelector: (selector) => (selector === '[data-templ-tooltip-trigger="menu-tip"]' ? button : null),
    getElementById: (id) => (id === 'menu-popup' ? menu : null),
  },
}
guard.window = {templ: {dropdownmenu: {isOpen: (target) => target === menu && menu.open}}}
vm.runInNewContext(slice('// menuPopupFor returns the v2 menu', '\n}\n'), guard)
vm.runInNewContext(slice("// A menu button's tooltip (compose.templ composeMenuTooltip)", '\n})\n'), guard)
const ask = (open) => {
  let refused = false
  listener({detail: {open}, target: {id: 'menu-tip'}, preventDefault() { refused = true }})
  return refused ? 'refused' : 'allowed'
}
assert.equal(ask(true), 'allowed', 'with its menu shut it opens')
menu.open = true
assert.equal(ask(true), 'refused', 'with its menu open it stays shut')
assert.equal(ask(false), 'allowed', 'closing is never refused')

console.log('Copied tooltips get their own ids; menu tooltips stay shut over their menu.')
