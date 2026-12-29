// Checks that a menu item's own action can move focus somewhere else, such as
// back to the message for compose's menus: the menu focuses the pressed item
// before the action runs, not after it.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const context = vm.createContext({ window: { templ: {} }, cancelAnimationFrame() {}, requestAnimationFrame() {} })
vm.runInContext(fs.readFileSync(path.join(__dirname, '../components/baseui/use_list_navigation.js'), 'utf8'), context)

let focused = 'item'
const item = { focus() { focused = 'item' } }
const listeners = []
const menu = {
  addEventListener(type, run, capture) { listeners.push({ type, run, capture: !!capture }) },
  removeEventListener() {},
  setAttribute() {},
}
item.parentElement = menu
context.window.templ.listNavigation.useListNavigation({ floating: menu, items: () => [item], isOpen: () => true })

// A click as the browser delivers it: the menu's capturing listeners, the
// item's own action, then the menu's other listeners.
function click(action) {
  const event = { type: 'click', target: item }
  const run = capture => listeners.filter(l => l.type === 'click' && l.capture === capture).forEach(l => l.run(event))
  run(true)
  action()
  run(false)
}

click(() => { focused = 'message' })
assert.equal(focused, 'message')

// An item that leaves focus alone has it itself.
focused = 'message'
click(() => {})
assert.equal(focused, 'item')

console.log('menu item focus ok')
