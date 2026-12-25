const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// A folder or tag can keep table columns of its own ("Only for this
// folder"); every other place shows the list's columns.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/ui-settings.js'), 'utf8')

const styles = {}
const scroll = {
  id: 'mail-list-scroll',
  dataset: {folderId: 'inbox'},
  style: {setProperty(name, value) { styles[name] = value }},
  querySelector() { return null },
}
const saved = []
const context = {
  location: {search: ''},
  URLSearchParams,
  localStorage: {getItem() { return null }, setItem() {}},
  CustomEvent: function (name, options) { this.detail = options && options.detail },
  fetch(url, options) {
    if (options && options.method === 'PATCH') saved.push(JSON.parse(options.body))
    return Promise.resolve({ok: true, json: () => ({}), text: () => ''})
  },
  setTimeout(callback) { callback(); return 0 },
  clearTimeout() {},
  document: {
    body: {dataset: {uiSettings: JSON.stringify({mail_table_columns: 'from,subject,date', timezone: 'UTC'})}, dispatchEvent() {}},
    documentElement: {style: {setProperty() {}}, setAttribute() {}, dataset: {}, classList: {toggle() {}, add() {}, remove() {}}},
    addEventListener() {},
    getElementById(id) { return id === 'mail-list-scroll' ? scroll : null },
    querySelector() { return null },
    querySelectorAll() { return [] },
  },
}
context.window = context
vm.runInNewContext(source + '\nwindow.GoferSettings = GoferSettings', context)
const table = context.GoferListLayouts.mail.table

function open(folderID, tag) {
  scroll.dataset.folderId = folderID
  scroll.dataset.tableColumnsPlace = context.mailTableColumnsPlace(folderID, tag)
  table.apply()
}
const shown = () => scroll.dataset.mailTableColumns

// Before the list sets its place, the folder comes from the page.
delete scroll.dataset.tableColumnsPlace
scroll.dataset.folderId = 'sent'
assert.equal(table.hasPlace(), true)

open('inbox')
assert.equal(shown(), 'from,subject,date')

// The flag color column is off until someone turns it on, so the list
// looks as it did for everyone who never chose columns.
assert.equal(table.normalizeIds('').indexOf('flagColor'), -1)
assert.equal(table.normalizeIds('').indexOf('starred') >= 0, true)

// Sent starts from the list's columns, then keeps its own.
open('sent')
assert.equal(table.hasOwn(), false)
table.setOwn(true)
assert.equal(table.hasOwn(), true)
assert.equal(shown(), 'from,subject,date')
table.saveColumns(['to', 'subject', 'date'])
table.saveWidths('1,1,1,1,1,9,5,2')
assert.equal(shown(), 'to,subject,date')
assert.equal(context.GoferSettings.get('mail_table_columns'), 'from,subject,date', 'Sent leaves the list columns alone')

// Dragged widths show before they are saved, without saving them.
table.applyWidths('1,1,1,1,1,1,1,1')
assert.equal(table.widths(), '1,1,1,1,1,9,5,2')

open('inbox')
assert.equal(shown(), 'from,subject,date')
assert.equal(table.hasOwn(), false)

// An account folder and a tag are places of their own too.
open('acct_f_0123')
assert.equal(table.hasPlace(), true)
assert.equal(shown(), 'from,subject,date')
open('inbox', {label: 'Receipts', accountId: 'acct'})
assert.equal(scroll.dataset.tableColumnsPlace, 'tag:acct:Receipts')

// Search results are no place, so they show the list's columns.
open('search')
assert.equal(table.hasPlace(), false)
table.setOwn(true)
assert.equal(table.hasOwn(), false)
assert.equal(shown(), 'from,subject,date')

// A change made where the place has no columns of its own reaches the list.
open('inbox')
table.saveColumns(['from', 'date'])
open('sent')
assert.equal(shown(), 'to,subject,date')
open('acct_f_0123')
assert.equal(shown(), 'from,date')

// Turning it off brings Sent back to the list's columns.
open('sent')
table.setOwn(false)
assert.equal(shown(), 'from,date')
assert.deepEqual(JSON.parse(context.GoferSettings.get('mail_table_place_columns')), {})

// The flag is a display column of its own. It can be shown when the star
// is hidden and can be removed without hiding the star.
open('inbox')
table.saveColumns(['starred', 'flagColor', 'from', 'date'])
assert.equal(shown(), 'starred,flagColor,from,date')
table.saveColumns(['flagColor', 'from', 'date'])
assert.equal(shown(), 'flagColor,from,date')
assert.match(scroll.dataset.mailTableHidden, /\bstarred\b/)
table.saveColumns(['starred', 'from', 'date'])
assert.equal(shown(), 'starred,from,date')
assert.match(scroll.dataset.mailTableHidden, /\bflagColor\b/)

// Account and Account Marker are independent choices for one column.
// Both previous width formats still describe the same columns by name.
assert.equal(table.normalizeIds('').includes('account'), false)
assert.deepEqual([...table.normalizeIds('accountMarker,account,to,subject')], ['accountMarker', 'account', 'to', 'subject'])
const width = (saved, id) => table.ratios(saved)[table.ids.indexOf(id)]
for (const old of ['1,2,4,5,6,7,8,9', '1,2,3,4,5,6,7,8,9']) {
  assert.equal(width(old, 'from'), 6)
  assert.equal(width(old, 'to'), 7)
  assert.equal(width(old, 'subject'), 8)
  assert.equal(width(old, 'date'), 9)
  assert.equal(width(old, 'account'), width('', 'account'))
}
// Before Account, resizing saved fractions for the visible text columns
// and left any hidden columns (here From) at their default weights.
const scaled = '0.8,0.8,0.8,0.8,1,3,0.3,0.5,0.2'
assert.ok(width(scaled, 'account') < 1)
assert.equal(width(scaled, 'to'), 0.3)
const contacts = context.GoferListLayouts.contacts.table
assert.deepEqual([...contacts.ratios('1,2,3,4,5,6,7,8,9,10')], [1,2,3,4,5,6,7,8,1.4,1.4,9,10])

const grid = () => styles['--mail-list-table-columns']
table.saveColumns(['to', 'subject'])
const neither = grid()
table.saveColumns(['accountMarker', 'to', 'subject'])
assert.equal(grid(), '24px ' + neither)
table.setOwn(true)
table.saveColumns(['account', 'to', 'subject'])
const resized = table.ratios('')
resized[table.ids.indexOf('account')] = 4
table.saveWidths(resized.join(','))
const withName = grid()
assert.match(withName, /^minmax\(\d+px, 0\.33333fr\) minmax\(90px, 0\.25000fr\) minmax\(140px, 0\.41667fr\)$/)
table.saveColumns(['accountMarker', 'account', 'to', 'subject'])
assert.equal(grid(), withName)
assert.equal(shown(), 'accountMarker,account,to,subject')
table.saveColumns(['accountMarker', 'to', 'subject'])
assert.equal(grid(), '24px ' + neither)
open('sent')
assert.equal(shown(), 'accountMarker,to,subject')
open('inbox')
table.saveColumns(['account', 'to', 'subject'])
assert.equal(grid(), withName)
assert.equal(width(table.widths(), 'account'), 4)
table.saveColumns(['accountMarker'])
assert.equal(grid(), '24px')
table.setOwn(false)
assert.equal(grid(), '24px ' + neither)

// Dragging Account takes room from the next resizable column, even
// when the star and the other fixed icons stand between it and From.
const app = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const events = {}
context.document.addEventListener = context.document.body.addEventListener = (name, fn) => { events[name] = fn }
context.document.removeEventListener = () => {}
context.document.body.classList = {add() {}, remove() {}}
vm.runInNewContext(app.slice(app.indexOf('  function setupTableColumns()'), app.indexOf('  function scheduleAutoMarkRead(')) + '\nsetupTableColumns()', context)

// ArrowDown opens the dropdown without a click. Check the state before
// focus moves to the first option, including when a folder has its own.
function testArrowDownColumnChecks() {
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../components/baseui/use_list_navigation.js'), 'utf8'), context)
  const keys = {}
  const choices = {}
  const place = {setAttribute(name, value) { this[name] = value }, querySelector() { return null }}
  const menu = {
    dataset: {tableColumnsList: 'mail'},
    querySelector(selector) {
      if (selector === '[data-mail-table-place-item]') return place
      const id = selector.match(/data-mail-table-column-check="(\w+)"/)?.[1]
      const item = choices[id]
      if (!item) return null
      return {closest: () => item, classList: {toggle(name, hide) { item.hidden = hide }}}
    },
  }
  const positioner = {querySelector: selector => selector === '[data-mail-table-column-menu]' ? menu : null}
  context.templ.listNavigation.useListNavigation({
    reference: {getAttribute() {}, addEventListener(type, fn) { keys[type] = fn }},
    isOpen: () => false,
    onOpenChange(open) {
      events['dropdownmenu-open-change']?.({target: positioner, detail: {open}})
    },
  })
  table.setOwn(true)
  for (const selected of [[], ['accountMarker'], ['account'], ['accountMarker', 'account']]) {
    table.saveColumns([...selected, 'to'])
    for (const id of table.ids) choices[id] = {setAttribute(name, value) { this[name] = value }}
    keys.keydown({key: 'ArrowDown', preventDefault() {}, stopPropagation() {}})
    for (const id of ['accountMarker', 'account', 'to']) {
      const checked = id === 'to' || selected.includes(id)
      assert.equal(choices[id].role, 'menuitemcheckbox', id)
      assert.equal(choices[id]['aria-checked'], String(checked), id)
      assert.equal(choices[id].hidden, !checked, id)
    }
    assert.equal(place['aria-checked'], 'true')
  }
  table.setOwn(false)
}
testArrowDownColumnChecks()

table.saveColumns(['accountMarker', 'account', 'starred', 'thread', 'from', 'subject'])
const cells = ['account', 'starred', 'thread', 'from', 'subject'].map((id, i) => ({
  dataset: { mailTableColumnId: id }, offsetParent: scroll,
  getBoundingClientRect: () => ({width: [120, 24, 28, 180, 300][i]}),
}))
const header = {closest: () => scroll, querySelectorAll: () => cells}
const handle = {
  closest: selector => selector === '.mail-list-table-header' ? header : cells[0],
  setAttribute() {}, removeAttribute() {},
}
events.pointerdown({target: {closest: () => handle}, clientX: 120, preventDefault() {}, stopPropagation() {}})
assert.equal(typeof events.pointermove, 'function', 'the fixed star should not block resizing Account')
events.pointermove({clientX: 150})
events.pointerup()
assert.match(grid(), /^minmax\(\d+px, 0\.25000fr\) 24px 28px minmax\(90px, 0\.25000fr\) minmax\(140px, 0\.50000fr\)$/)

// Saves wait in a queue behind earlier ones, so the request goes out a tick later.
setImmediate(() => {
  assert(saved.length > 0 && 'mail_table_place_columns' in saved[saved.length - 1], 'The places are saved with the other settings')
  console.log('Mail table columns per folder: old widths, account modes, dragging, tags and search passed.')
})
