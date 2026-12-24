// Table rows in the mail and contacts lists are as tall as input.css makes
// them (--list-table-row, --list-table-sub-row). A style can make them
// shorter (Express), and the virtual lists must space their rows by the same
// size, or rows overlap or leave gaps between them.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

let vars = {}
const window = {
  location: {pathname: '/folder/inbox', search: ''},
  addEventListener() {},
  matchMedia: () => ({matches: false}),
  getComputedStyle: () => ({fontSize: '16px', getPropertyValue: name => vars[name] || ''}),
}
const document = {documentElement: {}, getElementById() { return null }, querySelector() { return null }, addEventListener() {}}
const context = vm.createContext({window, document, URLSearchParams, Map, Set, Promise, setTimeout() {}, requestAnimationFrame() {}})
vm.runInContext(fs.readFileSync(path.join(__dirname, '../assets/js/virtual-scroll.js'), 'utf8'), context)

// The sizes the virtual mail list gives its rows, in pixels at a 16px root.
function mailRowHeights(viewMode) {
  const l = Object.create(window.VirtualMailList.prototype)
  l.viewMode = viewMode
  l.container = {scrollTop: 0}
  l.positionAtOffset = () => 0
  l.offsetAtPosition = () => 0
  l.forgetThreadHeights = () => {}
  l.invalidateOffsets = () => {}
  l.render = () => {}
  l.refreshRowMetrics()
  return [l.itemHeight, l.subItemHeight]
}

// input.css's own sizes.
const css = fs.readFileSync(path.join(__dirname, '../assets/css/input.css'), 'utf8')
assert.match(css, /--list-table-row: 2\.75rem;/, 'input.css sets the table row height')
assert.match(css, /--list-table-sub-row: 2rem;/, 'input.css sets the thread row height')
vars = {'--list-table-row': ' 2.75rem', '--list-table-sub-row': ' 2rem'}
assert.deepEqual(mailRowHeights('table'), [44, 32], 'mail table rows follow input.css')
assert.equal(vm.runInContext('contactRowRem("table", 2)', context), 2.75, 'contact table rows follow input.css')

// A style with shorter rows.
vars = {'--list-table-row': '1.625rem', '--list-table-sub-row': '1.5rem'}
assert.deepEqual(mailRowHeights('table'), [26, 24], 'mail table rows follow the style')
assert.equal(vm.runInContext('contactRowRem("table", 2)', context), 1.625, 'contact table rows follow the style')
assert.deepEqual(mailRowHeights('cards'), [113, 48], 'cards keep their own size')

// A page without the sizes keeps the old ones.
vars = {}
assert.deepEqual(mailRowHeights('table'), [44, 32], 'no sizes: the old table rows')

console.log('List table row height tests passed')
