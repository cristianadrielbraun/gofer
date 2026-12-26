// Select and Deselect in the right-click menus of the mail and contact lists.
const test = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8').replace(/\r\n/g, '\n')
// app.js's inner functions, each up to its closing brace at the same depth.
const code = (...names) => names.map(name => {
  const start = source.indexOf('\n    function ' + name + '(')
  const end = source.indexOf('\n    }\n', start)
  assert.ok(start >= 0 && end > start, 'found ' + name)
  return source.slice(start, end + 6)
}).join('\n')

function page(menuSelector) {
  const listeners = {}
  const items = {}
  const item = name => (items[name] ||= {
    hidden: false, getAttribute: () => name, classList: {toggle() {}},
    querySelector: () => null, querySelectorAll: () => [], toggleAttribute() {},
  })
  const attribute = /\[data-[a-z]+-context-action="([^"]+)"\]/
  const root = {
    querySelector: selector => attribute.test(selector) ? item(selector.match(attribute)[1]) : null,
    querySelectorAll: selector => attribute.test(selector) ? [item(selector.match(attribute)[1])] : Object.values(items),
  }
  let selecting = false
  const document = {
    body: {},
    addEventListener(name, fn) { (listeners[name] ||= []).push(fn) },
    getElementById: id => id === menuSelector ? root : null,
    querySelector: () => null,
  }
  const context = vm.createContext({
    document, window: {templ: {popover: {open() {}, close() {}, isOpen: () => false}}},
    mobileMailList: {matches: false}, placePointPopover() {},
    mailSelectionModeActive: () => selecting,
    setMailSelectionMode: active => { selecting = active },
    goferT: key => key, goferTn: key => key,
  })
  context.document.body.addEventListener = () => {}
  const fire = (name, target) => (listeners[name] || []).forEach(fn => fn({target, preventDefault() {}, clientX: 0, clientY: 0}))
  return {context, items, fire, selecting: () => selecting, setSelecting: value => { selecting = value }}
}

// The menu is opened and clicked through app.js's own listeners.
function choose(p, menu, attribute, action) {
  assert.equal(p.items[action].hidden, false, action + ' is offered')
  p.fire('click', {closest: selector => selector.startsWith('#' + menu + ' ') ? {getAttribute: () => action} : null})
}

function mail() {
  const p = page('mail-context-menu')
  Object.assign(p.context, {
    selectedMailIds: new Set(), selectedMailThreads: new Map(), mailThreadSubIds: new Map(),
    lastSelectedMailId: null, mailSelectAllMatching: null, keepMailSelectionModeWhenEmpty: false,
    syncMailSelectionControls() { if (!p.context.selectedMailIds.size) p.setSelecting(false) },
    currentMailListFolderID: () => 'inbox', mailFolderIsArchive: () => false, mailFolderIsSpam: () => false,
    mailFolderIsTrash: () => false, selectionWithoutArchive: () => [], markArchiveUnavailable() {},
    selectedMailAccount: () => '', mailToolbarActionUndoes: () => false,
  })
  vm.runInContext(code('setupMailContextMenu', 'closeMailContextMenu', 'fillMailContextMenu', 'setMailContextItem',
    'showMailContextItem', 'runMailContextAction', 'pickListMessage', 'setMailSelected', 'mailThreadSelectionState',
    'dropMailThreadSubs') + '\nsetupMailContextMenu()', p.context)
  const row = id => ({dataset: {emailId: id}})
  p.rightClick = id => p.fire('contextmenu', {closest: selector => selector.startsWith('#mail-list-scroll') ? row(id) : null})
  p.choose = action => choose(p, 'mail-context-menu', 'mail', action)
  p.picked = () => [...p.context.selectedMailIds].sort()
  return p
}

function tick(p, ids) {
  ids.forEach(id => p.context.selectedMailIds.add(id))
  p.setSelecting(true)
}

test('Select adds a message to the ticked ones', () => {
  const p = mail()
  tick(p, ['a', 'b'])
  p.rightClick('c')
  assert.deepEqual(p.picked(), ['c'], 'the other items act on the clicked message alone')
  p.choose('select')
  assert.deepEqual(p.picked(), ['a', 'b', 'c'])
  assert.equal(p.selecting(), true)
})

test('an opened or right-clicked message offers Select, not Deselect', () => {
  const p = mail()
  // Opening a message puts it in the selection without ticking it.
  p.context.selectedMailIds.add('a')
  p.rightClick('a')
  assert.equal(p.items.deselect.hidden, true)
  p.choose('select')
  assert.deepEqual(p.picked(), ['a'])
  assert.equal(p.selecting(), true)
  p.rightClick('b')
  assert.equal(p.items.deselect.hidden, true)
})

test('Deselect unticks only the clicked message', () => {
  const p = mail()
  tick(p, ['a', 'b'])
  p.rightClick('a')
  assert.equal(p.items.select.hidden, true)
  p.choose('deselect')
  assert.deepEqual(p.picked(), ['b'])
  p.rightClick('b')
  p.choose('deselect')
  assert.deepEqual(p.picked(), [])
  assert.equal(p.selecting(), false)
})

test('Select takes a partly ticked thread whole', () => {
  const p = mail()
  tick(p, ['a', 'sub'])
  p.context.mailThreadSubIds.set('t', ['sub'])
  p.rightClick('t')
  p.choose('select')
  assert.deepEqual(p.picked(), ['a', 't'])
  assert.equal(p.context.mailThreadSelectionState('t'), 'all')
})

function contacts() {
  const p = page('contacts-context-menu')
  Object.assign(p.context, {
    selectedContactIds: new Set(), selectedContactInfo: new Map(),
    contactSelectAllMatching: null, lastSelectedContactId: null,
    contactsListController: () => null, URLSearchParams,
    syncContactSelection() { if (!p.context.selectedContactIds.size) p.setSelecting(false) },
  })
  p.context.window.location = {search: ''}
  vm.runInContext(code('setupContactsContextMenu', 'runContactsContextAction', 'setContactSelected') +
    '\nsetupContactsContextMenu()', p.context)
  const row = id => ({dataset: {contactId: id}})
  p.rightClick = id => p.fire('contextmenu', {closest: selector => selector.startsWith('#contacts-list-scroll') ? row(id) : null})
  p.choose = action => choose(p, 'contacts-context-menu', 'contacts', action)
  p.picked = () => [...p.context.selectedContactIds].sort()
  p.tick = ids => {
    ids.forEach(id => p.context.setContactSelected({id}, true))
    p.setSelecting(true)
  }
  return p
}

test('contacts: Select adds to the ticked ones and Deselect unticks one', () => {
  const p = contacts()
  p.tick(['a', 'b'])
  p.rightClick('c')
  assert.equal(p.items.deselect.hidden, true)
  p.choose('select')
  assert.deepEqual(p.picked(), ['a', 'b', 'c'])
  assert.deepEqual([...p.context.selectedContactInfo.keys()].sort(), ['a', 'b', 'c'])
  p.rightClick('c')
  p.choose('deselect')
  assert.deepEqual(p.picked(), ['a', 'b'])
})

test('contacts: an open contact offers Select, not Deselect', () => {
  const p = contacts()
  p.context.setContactSelected({id: 'a'}, true)
  p.rightClick('a')
  assert.equal(p.items.deselect.hidden, true)
  p.choose('select')
  assert.equal(p.selecting(), true)
})
