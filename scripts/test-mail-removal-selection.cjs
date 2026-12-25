// Keyboard focus and selection in the virtual mail list, including after removal.
const test = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => {
  const from = source.indexOf(start)
  const to = source.indexOf(end, from)
  assert.ok(from >= 0 && to > from, 'found ' + start)
  return source.slice(from, to)
}

function setup(ids = 'ABCD') {
  const opened = []
  const requests = []
  const selected = new Set()
  function makeRow(emailId, position) {
    const anchor = {
      isConnected: true,
      focus() { document.activeElement = anchor },
      closest(selector) {
        if (selector === '#mail-list-scroll') return list
        if (selector.split(', ').includes('a')) return anchor
        if (selector === '.mail-list-item' && item.dataset.emailId) return item
        return item.closest(selector)
      },
      matches: selector => selector.includes('> a'),
      blur() { document.activeElement = document.body },
      click() { opened.push(emailId) },
    }
    const item = {
      dataset: {emailId, position: String(position), isRead: String(position < 2)},
      style: {}, closest: () => null, scrollIntoView() {},
      querySelector: selector => selector === ':scope > a' ? anchor : null,
    }
    anchor.parentElement = item
    return item
  }
  const rows = [...ids].map(makeRow)
  // The virtual list reuses rows, so DOM order can differ from display order.
  const row = id => rows.find(r => r.dataset.emailId === id)
  const list = {
    folderID: 'inbox', selectedEmailId: null, withFilterParams: url => url,
    reset() {}, hydrateFromDOM() {}, switchFolder() { return this.refreshCurrentFolder() },
    async refreshCurrentFolder() {
      const index = rows.indexOf(row('B'))
      if (index < 0 || this.keepRow) return
      if (document.activeElement === rows[index].querySelector(':scope > a')) document.activeElement = document.body
      rows.splice(index, 1)
      rows.forEach((r, i) => { r.dataset.position = String(i) })
    },
  }
  const handlers = []
  const document = {
    body: {closest: () => null}, getElementById: id => id === 'calendar-main' ? null : id === 'mail-move-dialog' ? list.dialog || null : id === 'mail-labels-dialog' ? list.labelsDialog || null : {_virtualMailList: list},
    addEventListener(name, fn) {
      if (name === 'keydown') handlers.push(fn)
      if (name === 'gofer:mail-view-closed') this.closeReader = fn
    },
    querySelectorAll: selector => selector.includes('data-email-id') ? rows.slice().reverse() : [],
    querySelector: selector => selector.includes('[data-mail-move-folder]') && list.destination
      ? {getAttribute: () => list.destination} : row(selector.match(/data-email-id="([^"]+)"/)?.[1]) || null,
  }
  const context = vm.createContext({
    window: {}, document, virtualMailList: list, cssEscape: id => id,
    requestAnimationFrame: fn => fn(), mailListOnlyLayout: () => true,
    selectedMailIds: selected, lastSelectedMailId: null, mailSelectionBusy: false,
    selectedMailThreads: new Map(), mailThreadSubIds: new Map(), selectedMailAccounts: new Map(),
    syncMailSelectionControls() {}, setMailViewEmpty() { list.empty = true },
    mailActionCurrentFolderID: () => list.folderID, mailListOnlyReaderOpen: () => false, mailSelectionModeActive: () => false,
    goferT: key => key, showGoferToast() {}, showMailActionSkippedToast() {}, refreshSidebarUnread() {},
    mailFolderIsArchive: () => false, archiveSelectionBlocked: () => false,
    mailAccountsWithoutArchive: () => [], goferTn: key => key, missingFolderFromResponse: () => null,
    moveDialogSelection: null, closeMoveDialog() {}, showMailMovedToast() {}, showDeletedSendToast() {},
    fetch(path, options) {
      const targets = options.body && JSON.parse(options.body).targets
      return new Promise((resolve, reject) => requests.push({path, targets, resolve, reject}))
    },
    sendBulkMessageAction(path, targets) {
      return new Promise((resolve, reject) => requests.push({path, targets, resolve, reject}))
    },
  })
  vm.runInContext(
    slice('document.addEventListener("gofer:mail-view-closed"', 'document.body.addEventListener("htmx:afterSettle"') +
    slice('function renderedMailRows()', 'function mailThreadSelectionState(') +
    slice('function mailThreadParent(', 'function toggleMailThreadSubSelected(') +
    slice('function mailSelectionCounts()', 'function syncMailSelectAllControls(') +
    slice('function clearMailSelection(', 'function mailRowInfoFromHTML(') +
    slice('function mailRowIsThread(', 'function applyMailSelectChoice(') +
    slice('function mailSelectAllKey(', 'function selectAllMatchingMail(') +
    slice('function selectedMailTargets(', 'function mailSelectionActionName(') +
    slice('function applyOptimisticRemove(', 'function selectionWithoutArchive(') +
    slice('function setupMailKeyboardShortcuts()', 'function toggleShortcutHelp(') +
    slice('function mailDeleteFolderQuery(', 'function confirmPermanentMailDelete(') +
    slice('function deleteMessage(', 'function mailAccountsWithoutArchive(') +
    slice('function archiveThread(', 'function deleteThread(') +
    slice('function runScopedMailAction(', 'function mailActionCurrentFolderID(') +
    slice('function moveMessage(', 'function showMailMovedToast(') +
    slice('function moveMessagesOutOfFolder(', 'var moveDialogSelection') +
    slice('function openMessageLabels(', 'function openLabelsDialog(') +
    slice('function confirmMoveDialog(', 'function loadFolderRulesCount('), context)
  context.window.applyOptimisticMailRemove = context.applyOptimisticRemove
  context.window.mailRemovalBlocked = context.mailRemovalBlocked
  context.window.beginMailRemovalSelection = context.beginMailRemovalSelection
  context.setupMailKeyboardShortcuts()
  function keydown(key, repeat = false, modifiers = {}) {
    const event = {key, repeat, ...modifiers, target: document.activeElement || document.body, preventDefault() { this.defaultPrevented = true }}
    handlers.forEach(handle => handle(event))
    return !!event.defaultPrevented
  }
  function expectSelection(id) {
    assert.deepEqual([...selected], id ? [id] : [], 'the adjacent row is selected')
    if (id) assert.equal(document.activeElement, row(id).querySelector(':scope > a'), 'the selected link has focus')
  }
  return {context, list, row, opened, requests, expectSelection, document, keydown, makeRow}
}

// The second message has the same ID as the conversation row. Only the
// conversation row stands for the entire thread.
function conversation() {
  const state = setup()
  const {context, list, row, makeRow, document, opened} = state
  const parent = row('B')
  Object.assign(parent.dataset, {hasThread: 'true', accountId: 'demo'})
  list.expandedThreads = new Map()
  const children = ['X', 'B', 'Y'].map(id => {
    const child = makeRow(id)
    child.dataset = {subEmailId: id}
    child.querySelector(':scope > a').click = () => opened.push('single:' + id)
    return child
  })
  const slot = {
    querySelector: () => parent,
    querySelectorAll: () => list.expandedThreads.get('B')?.placeholder ? [] : children,
  }
  for (const item of [parent, ...children]) {
    item.closest = selector => selector === '.mail-list-thread-slot' && list.expandedThreads.has('B') ? slot : null
  }
  list.toggleThreadExpand = (id, options) => {
    assert.equal(id, 'B')
    assert.equal(options.select, false)
    if (list.expandedThreads.has(id)) list.expandedThreads.delete(id)
    else list.expandedThreads.set(id, {})
    list.renderedChildren = list.expandedThreads.has(id) ? children.length : 0
  }
  context.selectKeyboardMailRow(parent)
  function expectChild(index) {
    const child = children[index]
    const id = child.dataset.subEmailId
    assert.deepEqual([...context.selectedMailIds], [id])
    assert.equal(document.activeElement, child.querySelector(':scope > a'))
    assert.equal(context.mailRowIsThread(id), false)
    assert.equal(context.selectedMailAccounts.get(id), 'demo')
  }
  return {...state, children, expectChild, slot}
}

for (const [right, down, up, left] of [['ArrowRight', 'ArrowDown', 'ArrowUp', 'ArrowLeft'], ['l', 'j', 'k', 'h']]) {
  test(right + ' expands in place and the keys follow visible messages both ways', () => {
    const {keydown, list, expectSelection, expectChild, opened, requests, context} = conversation()
    keydown(right)
    assert.ok(list.expandedThreads.has('B'))
    expectSelection('B')
    keydown(right)
    expectChild(0)
    keydown(up)
    expectSelection('B')
    keydown(down)
    expectChild(0)
    keydown(down, true)
    expectChild(1)
    keydown(down, true)
    expectChild(2)
    keydown(down)
    expectSelection('C')
    keydown(up)
    expectChild(2)
    keydown(left)
    expectSelection('B')
    assert.equal(context.mailRowIsThread('B'), true)
    assert.ok(list.expandedThreads.has('B'))
    keydown(left)
    expectSelection('B')
    assert.equal(list.expandedThreads.size, 0)
    assert.deepEqual([opened, requests, list.selectedEmailId], [[], [], null])
  })
}

test('the focused child owns open, read and removal even when its ID matches the parent', () => {
  for (const [index, id] of [[0, 'X'], [1, 'B']]) {
    const {list, keydown, opened, context, requests, expectChild} = conversation()
    list.expandedThreads.set('B', {})
    for (let i = 0; i <= index; i++) keydown('j')
    expectChild(index)
    context.toggleRead = id => opened.push('read:' + id)
    context.toggleThreadRead = () => assert.fail('marked the whole conversation')
    keydown('Enter')
    keydown('o')
    keydown('u')
    assert.deepEqual(opened, ['single:' + id, 'single:' + id, 'read:' + id])
    keydown('Delete')
    assert.equal(requests[0].targets[0].id, id)
    assert.equal(requests[0].targets[0].thread, false)
  }
})

test('expansion leaves a multiple selection intact and skips loading rows', () => {
  const {list, keydown, context, expectSelection} = conversation()
  context.setMailSelected('A', true)
  keydown('l')
  assert.deepEqual([...context.selectedMailIds], ['B', 'A'])
  assert.ok(list.expandedThreads.has('B'))
  list.expandedThreads.set('B', {placeholder: true})
  keydown('l', true)
  assert.ok(list.expandedThreads.has('B'))
  context.setMailSelected('A', false)
  keydown('j')
  expectSelection('C')
})

// A focused element outside the rows, which only matches the given selector.
function focusedControl(name) {
  const control = {closest: selector => selector.split(', ').includes(name) ? control : null, matches: () => false}
  return control
}

test('list shortcuts leave fields, editors and menus alone', () => {
  const {list, keydown, context, document, opened, expectSelection, row} = conversation()
  for (const control of ['input', 'select', 'textarea', '[data-compose-editor]', "[role='menu']", "[role='listbox']"]) {
    document.activeElement = focusedControl(control)
    for (const key of ['Enter', 'j', 'h', 'ArrowRight', 'e', 'Delete']) assert.equal(keydown(key), false, control + ' ' + key)
  }
  for (const control of ['a', 'button', "[role='button']"]) {
    document.activeElement = focusedControl(control)
    for (const key of ['Enter', 'ArrowLeft', 'ArrowRight']) assert.equal(keydown(key), false, control + ' ' + key)
  }
  document.activeElement = focusedControl('#mail-view')
  for (const key of ['ArrowLeft', 'ArrowRight']) assert.equal(keydown(key), false, 'the reader scrolls sideways')
  document.activeElement = {isContentEditable: true, closest: () => null}
  assert.equal(keydown('l'), false)
  row('B').querySelector(':scope > a').focus()
  for (const modifier of ['altKey', 'ctrlKey', 'metaKey', 'isComposing']) {
    assert.equal(keydown('ArrowRight', false, {[modifier]: true}), false)
  }
  context.mailListOnlyReaderOpen = () => true
  for (const key of ['Enter', 'j', 'h', 'ArrowRight']) assert.equal(keydown(key), false)
  expectSelection('B')
  assert.deepEqual(opened, [])
  assert.equal(list.expandedThreads.size, 0)
})

test('Tab to a message with the parent ID must not delete the whole conversation', () => {
  const {children, keydown, requests} = conversation()
  keydown('l')
  children[1].querySelector(':scope > a').focus()
  keydown('Delete')
  assert.equal(requests[0].targets[0].id, 'B')
  assert.equal(requests[0].targets[0].thread, false)
})

// Clicking a folder, a toolbar button or a button in the open message leaves
// the focus there.
test('the mail shortcuts still work after a click on a link or a button', () => {
  for (const control of ['a', 'button', "[role='button']", '#mail-view']) {
    for (const [key, id] of [['j', 'C'], ['ArrowDown', 'C'], ['k', 'A'], ['ArrowUp', 'A']]) {
      const {keydown, document, expectSelection} = conversation()
      document.activeElement = focusedControl(control)
      assert.equal(keydown(key), true, control + ' ' + key)
      expectSelection(id)
    }
    for (const key of ['e', 'Delete', '#', 's', 'u']) {
      const {keydown, document, requests, context} = conversation()
      context.toggleThreadRead = id => requests.push({targets: [{id, thread: true}]})
      document.activeElement = focusedControl(control)
      assert.equal(keydown(key), true, control + ' ' + key)
      assert.deepEqual(Array.from(requests[0].targets, t => [t.id, t.thread]), [['B', true]], control + ' ' + key)
    }
    const {keydown, document, list, opened} = conversation()
    document.activeElement = focusedControl(control)
    keydown('l')
    assert.ok(list.expandedThreads.has('B'))
    document.activeElement = focusedControl(control)
    keydown('o')
    assert.deepEqual(opened, ['B'])
  }
})

test('Tab to another row leaves the actions with the selected one', () => {
  const {keydown, row, requests} = conversation()
  row('C').querySelector(':scope > a').focus()
  keydown('e')
  assert.deepEqual(requests.map(r => r.targets[0].id), ['B'])
})

test('the keys go on from an expand arrow that was clicked', () => {
  for (const [key, check] of [
    ['j', s => s.expectChild(0)], ['ArrowRight', s => s.expectChild(0)], ['k', s => s.expectSelection('A')],
    ['ArrowLeft', s => assert.equal(s.list.expandedThreads.size, 0)],
    // Expanding a conversation doesn't select it.
    ['Delete', s => assert.deepEqual(s.requests.map(r => r.targets[0].id), ['D'])],
  ]) {
    const state = conversation()
    const {context, list, row, document, keydown} = state
    context.selectKeyboardMailRow(row('D'))
    list.expandedThreads.set('B', {})
    const toggle = {
      parentElement: row('B').querySelector(':scope > a'), matches: () => false,
      closest: selector => selector.includes('[data-thread-toggle]') || selector.includes('button') ? toggle
        : selector === '.mail-list-item' ? row('B') : null,
    }
    document.activeElement = toggle
    keydown(key)
    check(state)
  }
})

test('the star of one message never acts on the whole conversation', () => {
  for (const key of ['Delete', '#', 'e', 's', 'u', 'Enter', 'ArrowRight']) {
    const {children, keydown, requests, opened, document, context} = conversation()
    keydown('l')
    const link = children[0].querySelector(':scope > a')
    const star = {
      parentElement: link, dataset: {emailId: 'X'}, blur: link.blur,
      matches: () => false,
      closest: selector => selector.includes('button') ? star : selector.endsWith('.thread-sub-item') ? children[0] : null,
    }
    document.activeElement = star
    context.toggleRead = id => requests.push({id})
    context.toggleThreadRead = id => requests.push({id, thread: true})
    const handled = keydown(key)
    keydown(key, true)
    assert.deepEqual(requests, [], key)
    assert.equal(handled, false, key)
    assert.equal(document.activeElement, star)
    assert.deepEqual([...context.selectedMailIds], ['B'])
    assert.deepEqual(opened, [])
    if (key !== 'Delete') continue
    context.selectKeyboardMailRow(children[0])
    document.activeElement = star
    keydown(key)
    assert.deepEqual(requests.map(r => [r.targets[0].id, r.targets[0].thread]), [['X', false]])
  }
})

test('moving focus within a multiple selection keeps the explicit targets', () => {
  const {context, keydown, requests} = conversation()
  context.setMailSelected('A', true)
  keydown('l')
  keydown('j')
  keydown('Delete')
  assert.deepEqual(Array.from(requests[0].targets, t => [t.id, t.thread]), [['B', true], ['A', false]])
})

test('removing a child keeps focus in the list without opening a message', async () => {
  for (const id of ['X', 'B']) {
    const {list, keydown, expectSelection, requests, opened} = conversation()
    list.keepRow = id === 'X'
    keydown('l')
    keydown('j')
    if (id === 'B') keydown('j')
    keydown('Delete')
    assert.equal(requests[0].targets[0].thread, false)
    requests[0].resolve({updated: 1})
    await settle()
    expectSelection(id === 'X' ? 'B' : 'C')
    assert.equal(list.renderedChildren, 0, 'the virtual list recalculates the row height')
    assert.deepEqual(opened, [])
  }
})

test('returning to the list preserves the individual message and its action scope', () => {
  const {list, keydown, document, expectChild} = conversation()
  keydown('l')
  keydown('j')
  keydown('j')
  list.selectedInThread = true
  document.activeElement = document.body
  document.closeReader({detail: {emailId: 'B'}})
  expectChild(1)
})

test('a late page of messages must not redirect focus from the search box', async () => {
  const {list, keydown, document, context, row} = setup()
  let respond
  Object.assign(list, {
    navigationMode: 'pagination', pageStart: 0, pageSize: 4, totalCount: 8,
    loadPage: start => new Promise(resolve => {
      list.isLoading = true
      respond = () => { list.pageStart = start; resolve() }
    }),
  })
  context.selectKeyboardMailRow(row('D'))
  keydown('j')
  const input = {}
  document.activeElement = input
  respond()
  await settle()
  assert.equal(document.activeElement, input)
})

for (const [direction, next] of [[1, 'D'], [-1, 'A']]) {
  const {context, list, row, opened, requests, expectSelection} = setup()
  context.selectKeyboardMailRow(row('B'))
  list.selectedEmailId = 'B'
  context.performMailSelectionAction('delete')
  assert.equal(requests[0].targets[0].id, 'B')
  expectSelection('C')
  assert.equal(list.empty, true)
  assert.equal(list.selectedEmailId, null)
  assert.equal(row('C').dataset.isRead, 'false')
  assert.deepEqual(opened, [])
  context.moveKeyboardMailSelection(direction)
  expectSelection(next)
}

{
  const {context, row, opened, expectSelection} = setup()
  context.selectKeyboardMailRow(row('B'))
  context.performMailSelectionAction('delete')
  expectSelection('C')
  context.openKeyboardSelectedMail()
  assert.deepEqual(opened, ['C'])
}

{
  const {context, row, requests, expectSelection} = setup()
  context.selectKeyboardMailRow(row('B'))
  for (const id of ['C', 'D', 'A', null]) {
    context.performMailSelectionAction('delete')
    expectSelection(id)
  }
  assert.deepEqual(requests.map(r => r.targets[0].id), ['B', 'C', 'D', 'A'])
}

{
  const {context, row, requests, expectSelection} = setup('DBAC')
  row('B').dataset.hasThread = 'true'
  row('A').closest = selector => selector.includes('[hidden]') ? {} : null
  context.selectKeyboardMailRow(row('B'))
  context.performMailSelectionAction('delete')
  assert.equal(requests[0].targets[0].thread, true)
  expectSelection('C')
}

{
  const {context, list, row, expectSelection} = setup()
  // The next two rows are cached but their shells haven't been shown yet.
  let hidden = true
  for (const id of ['C', 'D']) row(id).closest = () => hidden ? {} : null
  Object.assign(list, {
    cache: new Map([[2, {id: 'C'}], [3, {id: 'D'}]]), indexById: new Map([['C', 2], ['D', 3]]), windowStart: 0, effectiveCount: 4,
    offsetAtPosition: pos => pos * 100,
    scrollToOffset(offset) { assert.equal(offset, 200) },
    render() { hidden = false },
  })
  context.selectKeyboardMailRow(row('B'))
  context.performMailSelectionAction('delete')
  expectSelection('C')
}

for (const action of ['delete', 'archive']) {
  const {context, row, requests, expectSelection} = setup()
  context.selectKeyboardMailRow(row('B'))
  context.setMailSelected('C', true)
  context.performMailSelectionAction(action)
  assert.equal(requests[0].targets.length, 2)
  expectSelection(null)
}

{
  const {context, row, expectSelection} = setup()
  context.selectKeyboardMailRow(row('B'))
  context.performMailSelectionAction('delete', null, [{id: 'A', thread: false}])
  expectSelection('B')
}

async function checkRollback() {
  for (const action of ['refused', 'offline', 'navigate', 'search', 'open']) {
    const {context, list, row, document, requests, expectSelection} = setup()
    list.keepRow = true
    context.selectKeyboardMailRow(row('B'))
    context.performMailSelectionAction('delete')
    expectSelection('C')
    const input = {}
    if (action === 'navigate') context.moveKeyboardMailSelection(1)
    if (action === 'search') document.activeElement = input
    if (action === 'open') list.selectedEmailId = 'C'
    if (action === 'offline') requests[0].reject(new Error('Offline'))
    else requests[0].resolve({updated: 0})
    await new Promise(resolve => setImmediate(resolve))
    assert.equal(row('B').style.pointerEvents, '')
    if (action === 'search') assert.equal(document.activeElement, input)
    else expectSelection(action === 'navigate' ? 'D' : action === 'open' ? 'C' : 'B')
  }
}

function virtualList(document = {}, timers = {}) {
  const window = {addEventListener() {}}
  document.getElementById ??= () => null
  document.querySelector ??= () => null
  document.addEventListener ??= () => {}
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../assets/js/virtual-scroll.js'), 'utf8'),
    {window, document, URLSearchParams, setTimeout() {}, requestAnimationFrame() {}, ...timers})
  return Object.create(window.VirtualMailList.prototype)
}

// Use the real loading, positioning, focus restoration and keyboard handlers.
// The pool drops focus when the current link leaves the rendered range.
function virtualConversation(viewMode) {
  const state = conversation()
  const {list, row, slot, children, document} = state
  const parents = [...'ABCD'].map(row)
  const links = [...parents, ...children].map(r => r.querySelector(':scope > a'))
  const loads = []
  let placeholders
  Object.setPrototypeOf(list, virtualList(document, {
    setTimeout(fn, delay) { if (delay === 100) placeholders = fn },
  }))
  delete list.toggleThreadExpand
  delete list.refreshCurrentFolder
  const rect = pos => {
    const top = list.offsetAtPosition(pos) - list.container.scrollTop
    const height = list.getHeight(pos)
    return {top, height, bottom: top + height}
  }
  for (const [pos, parent] of parents.entries()) {
    const closest = parent.closest
    parent.closest = selector => selector.includes('[hidden]') && parent.hidden ? parent : closest(selector)
    parent.getBoundingClientRect = () => rect(pos)
    parent.querySelector(':scope > a').getBoundingClientRect = () => rect(pos)
  }
  for (const child of children) child.querySelector(':scope > a').getBoundingClientRect = () => rect(1)
  document.createElement = tag => {
    if (tag !== 'template') return {firstElementChild: row('B')}
    // Each character represents one cached message.
    const tmp = {content: {querySelector(selector) {
      const id = selector.match(/data-sub-email-id="([^"]+)"/)[1]
      return tmp.innerHTML.includes(id) ? {remove() { tmp.innerHTML = tmp.innerHTML.replace(id, '') }} : null
    }}}
    return tmp
  }
  Object.assign(list, {
    viewMode, navigationMode: 'pagination', pageStart: 0, pageSize: 4, totalCount: 4,
    itemHeight: viewMode === 'cards' ? 113 : 44, subItemHeight: viewMode === 'cards' ? 48 : 32,
    container: {scrollTop: 0, clientHeight: 480, dataset: {}, getBoundingClientRect: () => ({top: 0, bottom: 480})},
    spacerTop: {style: {}}, spacerBottom: {style: {}}, expandedThreadGap: 15,
    windowStart: 0, effectiveCount: 4, overscan: 10, threadFetches: new Map(),
    cache: new Map(parents.map((r, pos) => [pos, {id: r.dataset.emailId, html: 'row'}])),
    indexById: new Map(parents.map((r, pos) => [r.dataset.emailId, pos])),
    itemsContainer: {
      style: {}, contains: node => links.includes(node),
      querySelector: selector => links.find(link => {
        const r = link.parentElement
        if (r.dataset.subEmailId) return slot.querySelectorAll().includes(r) && selector.includes('data-sub-email-id="' + r.dataset.subEmailId + '"')
        return !r.hidden && selector.includes('data-email-id="' + r.dataset.emailId + '"')
      }),
    },
    renderPooled(first, last) {
      parents.forEach((r, pos) => { r.hidden = pos < first || pos > last })
      if (list.expandedThreads.has('B')) state.context.rememberMailThreadSubs(slot)
      const active = document.activeElement?.parentElement
      if (active && (active.hidden || (active.dataset.subEmailId && !slot.querySelectorAll().includes(active)))) {
        document.activeElement = document.body
      }
      return []
    },
    captureRenderedLayout: () => new Map(parents.map((r, i) => [r.dataset.emailId, rect(i)])),
    animateLayoutShift() {}, captureListTransition() {}, captureScrollAnchor() {}, restoreScrollAnchor() {},
    applyPaneLayoutDensity() {}, updateStickySearchGroup() {}, ensureRangeLoaded() {},
    maybeLoadAtEdges() {}, evictFarChunks() {}, syncSelectionClasses() {}, replaceUrl() {}, updateHeader() {}, updateSyncHeader() {},
    getThreadDataAttr: () => 'thread', threadPlaceholderCount: () => 3,
    threadSubItemsHTML: html => ({html, count: html.length}),
    fetchHTML: url => new Promise(resolve => loads.push({url, resolve})),
    ingestHTML() {
      list.expandedThreads.clear()
      list.threadFetches.clear()
      list.invalidateOffsets()
      if (links.includes(document.activeElement)) document.activeElement = document.body
    },
  })
  slot.querySelectorAll = () => {
    const thread = list.expandedThreads.get('B')
    return thread && !thread.placeholder ? children.filter(r => thread.html.includes(r.dataset.subEmailId)) : []
  }
  list.render()
  return {...state, loads, showPlaceholders: () => placeholders()}
}

for (const view of ['cards', 'table']) {
  test(view + ' keeps the next row focused when a tall thread arrives', async () => {
    for (const slow of [false, true]) {
      const {list, loads, keydown, expectSelection, opened, requests, showPlaceholders, row} = virtualConversation(view)
      keydown('l')
      keydown('l', true)
      assert.equal(loads.length, 1)
      if (slow) showPlaceholders()
      keydown('j')
      expectSelection('C')
      if (slow) {
        // The placeholders pushed C down, but it's still sliding into place.
        const link = row('C').querySelector(':scope > a')
        const {top, bottom} = link.getBoundingClientRect()
        link.getBoundingClientRect = () => ({top: top - 20, bottom: bottom - 20})
      }
      loads[0].resolve('XBY'.padEnd(50, 'Z'))
      await settle()
      assert.equal(list.expandedThreads.get('B').subCount, 50)
      expectSelection('C')
      const top = list.offsetAtPosition(2) - list.container.scrollTop
      assert.ok(top >= 0 && top < list.container.clientHeight)
      keydown('j', true)
      expectSelection('D')
      assert.deepEqual([opened, requests, list.selectedEmailId], [[], [], null])
    }
  })

  test(view + ' page refresh respects a later collapse', async () => {
    const {list, loads, keydown, expectSelection, requests, opened} = virtualConversation(view)
    keydown('l')
    loads[0].resolve('XBY')
    await settle()
    const refresh = list.refreshCurrentFolder({noAnimation: true})
    keydown('h')
    loads[1].resolve('page')
    await refresh
    assert.equal(list.expandedThreads.has('B'), false)
    expectSelection('B')
    keydown('j')
    expectSelection('C')
    assert.deepEqual([requests, opened], [[], []])
  })

  test(view + ' page refresh keeps a later expansion in either response order', async () => {
    for (const pageFirst of [true, false]) {
      const {list, loads, keydown, expectSelection, expectChild, requests, opened, showPlaceholders} = virtualConversation(view)
      const refresh = list.refreshCurrentFolder({noAnimation: true})
      keydown('l')
      showPlaceholders()
      assert.equal(loads.length, 2)
      if (pageFirst) {
        loads[0].resolve('page')
        await refresh
        keydown('l', true)
        assert.equal(loads.length, 2)
      }
      loads[1].resolve('XBY')
      await settle()
      expectSelection('B')
      keydown('l')
      expectChild(0)
      if (!pageFirst) {
        loads[0].resolve('page')
        await refresh
      }
      expectChild(0)
      assert.deepEqual([requests, opened], [[], []])
      keydown('Delete')
      keydown('Delete', true)
      assert.deepEqual(requests.map(r => [r.targets[0].id, r.targets[0].thread]), [['X', false]])
    }
  })

  test(view + ' deleting a child keeps a later sibling focused through refresh', async () => {
    const {list, loads, keydown, expectChild, requests, opened, slot} = virtualConversation(view)
    keydown('l')
    loads[0].resolve('XBY')
    await settle()
    keydown('j')
    keydown('Delete')
    keydown('j')
    keydown('j', true)
    expectChild(2)
    requests[0].resolve({updated: 1})
    await settle()
    expectChild(2)
    assert.deepEqual(slot.querySelectorAll().map(r => r.dataset.subEmailId), ['B', 'Y'])
    loads[1].resolve('page')
    await settle()
    expectChild(2)
    assert.equal(list.expandedThreads.get('B').subCount, 2)
    keydown('Delete', true)
    keydown('Delete')
    assert.deepEqual(requests.map(r => [r.targets[0].id, r.targets[0].thread]), [['X', false], ['Y', false]])
    assert.deepEqual(opened, [])
  })

  test(view + ' a vanished child cannot receive actions after Tab to another row', async () => {
    const {list, loads, keydown, expectChild, requests, row, document, opened, context} = virtualConversation(view)
    keydown('l')
    loads[0].resolve('XBY')
    await settle()
    keydown('j')
    keydown('Delete')
    keydown('j')
    requests[0].resolve({updated: 1})
    await settle()
    keydown('j')
    expectChild(2)
    // The page now has a single message in place of the conversation.
    row('B').dataset.hasThread = 'false'
    loads[1].resolve('page')
    await settle()
    assert.equal(list.expandedThreads.size, 0)
    assert.equal(document.activeElement, document.body)
    assert.deepEqual([...context.selectedMailIds], [], 'the toolbar has no invisible target')
    keydown('Delete')
    assert.deepEqual(requests.map(r => [r.targets[0].id, r.targets[0].thread]), [['X', false]])
    row('C').querySelector(':scope > a').focus()
    keydown('Delete')
    assert.deepEqual(requests.map(r => [r.targets[0].id, r.targets[0].thread]), [['X', false], ['C', false]])
    assert.deepEqual(opened, [])
  })
}

// Replacing the list destroys the focused link. Restore focus by ID only
// if the list still owns it when the response arrives.
async function checkRefresh() {
  const document = {}
  const scrolled = Object.assign(virtualList(document), {
    viewMode: 'cards', windowStart: 100, prevFirst: 125, prevLast: 150, overscan: 10, chunkSize: 100,
    folderID: 'archive', withFilterParams: url => url + '&unread=1&sort_order=asc',
  })
  assert.equal(scrolled.refreshURL({afterRemoval: true}), '/mail/folder/archive/items?start=115&limit=100&view=cards&unread=1&sort_order=asc')
  Object.assign(scrolled, {cache: new Map(), indexById: new Map()})
  for (const [pos, id] of [[1, 'B'], [2, 'C'], [1, 'C'], [2, 'D']]) {
    scrolled.setCachedRow(pos, id, '<div></div>', 'cards')
  }
  assert.equal(scrolled.indexById.get('C'), 1, 'replacing the old row does not drop the new index')

  for (const moveFocus of [false, true]) for (const [attribute, selector, data] of [
    ['data-email-id', '.mail-list-item', {emailId: 'C'}],
    ['data-sub-email-id', '.thread-sub-item', {subEmailId: 'C'}],
    ['data-thread-toggle', '[data-thread-toggle]', {}],
  ]) {
    const list = virtualList(document)
    const input = {matches: () => false}
    const link = {
      matches: query => query.includes(selector),
      dataset: attribute === 'data-thread-toggle' ? {threadToggle: 'C'} : {},
      parentElement: {dataset: data},
    }
    const replacement = {focus() { document.activeElement = replacement }}
    document.activeElement = link
    let respond
    Object.assign(list, {
      container: {scrollTop: 0, clientHeight: 300}, itemHeight: 100, effectiveCount: 3,
      windowStart: 0, frontierUp: 0, overscan: 10, spacerTop: {style: {}}, spacerBottom: {style: {}},
      itemsContainer: {
        style: {}, contains: node => node === link,
        querySelector: selector => selector.includes(attribute + '="C"') ? replacement : null,
      },
      applyPaneLayoutDensity() {}, updateStickySearchGroup() {}, _rebuildOffsets() {},
      positionAtOffset: offset => offset / 100, totalHeight: () => 300,
      ensureRangeLoaded() {}, maybeLoadAtEdges() {}, evictFarChunks() {}, syncSelectionClasses() {},
      refreshURL: () => '/items', fetchHTML: () => new Promise(resolve => { respond = resolve }),
      ingestHTML() {}, updateHeader() {}, updateSyncHeader() {}, removeBanner() {},
      renderPooled() { if (document.activeElement === link) document.activeElement = null },
    })
    const refresh = list.refreshCurrentFolder({noAnimation: true, afterRemoval: true})
    if (moveFocus) document.activeElement = input
    respond()
    await refresh
    assert.equal(document.activeElement, moveFocus ? input : replacement)
  }
}

test('delete rollback respects subsequent actions', checkRollback)
test('virtual refresh preserves focus by ID', checkRefresh)

function startAction(action, ids, dialog) {
  const state = setup(ids)
  const {context, list, row} = state
  context.selectKeyboardMailRow(row('B'))
  if (action !== 'archive') list.selectedEmailId = 'B'
  if (action === 'readerDelete') context.deleteMessage('B')
  else if (action === 'reader') context.archiveThread('B', null, false)
  else if (action === 'move') {
    context.confirmMoveDialog('B', false)
    assert.equal(state.requests.length, 0, 'no destination, no move')
    state.expectSelection('B')
    list.dialog = dialog
    list.destination = 'projects'
    context.confirmMoveDialog('B', false)
  } else context.performMailSelectionAction(action)
  const request = state.requests[0]
  const readerPath = {reader: 'B/thread/archive', readerDelete: 'B?folder_id=inbox'}[action]
  assert.equal(request.path, '/api/messages/' + (readerPath || action))
  if (!readerPath) assert.equal(request.targets[0].id, 'B')
  state.respond = async (result = 'success') => {
    const data = {updated: result === 'noop' ? 0 : 1, count: 1}
    if (result === 'failure') request.reject(new Error('Offline'))
    else request.resolve(readerPath || action === 'move' ? {ok: true, json: async () => data} : data)
    await new Promise(resolve => setImmediate(resolve))
  }
  return state
}

for (const action of ['move', 'archive', 'reader', 'delete']) {
  test(action + ' selects the next row without opening it', async () => {
    for (const [ids, next] of [['ABCD', 'C'], ['CBA', 'A'], ['AB', 'A'], ['B', null]]) {
      const {context, list, row, opened, expectSelection, respond} = startAction(action, ids)
      await respond()
      assert.equal(row('B'), undefined)
      expectSelection(next)
      assert.equal(list.selectedEmailId, null)
      if (action !== 'archive') assert.equal(list.empty, true)
      assert.deepEqual(opened, [])
      if (ids === 'ABCD') {
        assert.equal(row('C').dataset.isRead, 'false')
        context.moveKeyboardMailSelection(1)
        expectSelection('D')
        context.moveKeyboardMailSelection(-1)
        context.moveKeyboardMailSelection(-1)
        expectSelection('A')
      }
    }
  })

  test(action + ' leaves a retained row selected', async () => {
    for (const result of ['success', 'failure', 'noop']) {
      const {list, expectSelection, respond} = startAction(action)
      list.keepRow = true
      await respond(result)
      expectSelection('B')
      if (action === 'move' || action === 'reader') assert.equal(list.selectedEmailId, 'B')
    }
  })

  test(action + ' respects later focus and navigation', async () => {
    for (const result of ['success', 'failure']) {
      const {context, row, list, expectSelection, respond} = startAction(action)
      context.selectKeyboardMailRow(row('D'))
      list.selectedEmailId = 'D'
      await respond(result)
      expectSelection('D')
      assert.equal(list.selectedEmailId, 'D')
      const search = startAction(action)
      const input = {}
      search.document.activeElement = input
      await search.respond(result)
      assert.equal(search.document.activeElement, input)
    }
  })
}

// The Move dialog is still closing when the move starts, and hands focus
// back once it has gone.
test('Move waits for dialog-close, even when the dialog already returned focus', async () => {
  const close = []
  const dialog = {closest: () => null, addEventListener(event, fn) { assert.equal(event, 'dialog-close'); close.push(fn) }}
  const {document, respond, expectSelection} = startAction('move', 'ABCD', dialog)
  document.activeElement = {}
  await respond()
  close.forEach(fn => fn())
  await settle()
  expectSelection('C')
})

test('Move selects the next row when the dialog returned focus before the list was refreshed', async () => {
  const close = []
  const dialog = {closest: () => null, addEventListener(event, fn) { close.push(fn) }}
  const {document, respond, expectSelection} = startAction('move', 'ABCD', dialog)
  // Focus comes back a moment after dialog-close, to the reader's Move button.
  document.activeElement = {inside: 'the dialog'}
  Promise.resolve().then(() => { document.activeElement = {inside: 'the reader'} })
  close.forEach(fn => fn())
  await settle()
  await respond()
  await settle()
  expectSelection('C')
})

test('Move does not wait for a dialog that has already gone', async () => {
  const dialog = {closest: selector => selector === '[hidden]' ? {} : null, addEventListener() { assert.fail('waited for a hidden dialog') }}
  const {respond, expectSelection} = startAction('move', 'ABCD', dialog)
  await respond()
  expectSelection('C')
})

test('a move the server did nothing with says so', async () => {
  const state = startAction('move')
  const toasts = []
  state.context.showGoferToast = toast => toasts.push(toast.title)
  state.list.keepRow = true
  await state.respond('noop')
  state.expectSelection('B')
  assert.deepEqual(toasts, ['js.mail.move.email_failed'])
})

test('a folder switch supersedes a pending removal', async () => {
  for (const action of ['move', 'reader', 'archive']) {
    const {list, respond, context} = startAction(action)
    list.folderID = 'projects'
    await respond()
    assert.equal(context.selectedMailIds.has('C'), false)
  }
})

test('scoped actions advance only if the result disappears', async () => {
  for (const action of ['archive', 'delete']) {
    for (const keepRow of [false, true]) {
      const {context, row, requests, list, expectSelection} = setup()
      list.keepRow = keepRow
      list.selectedEmailId = 'B'
      context.selectKeyboardMailRow(row('B'))
      const pending = context.runScopedMailAction('B', action, true)
      expectSelection('B')
      requests[0].resolve({ok: true, json: async () => ({updated: 1})})
      await pending
      expectSelection(keepRow ? 'B' : 'C')
      assert.equal(list.selectedEmailId, keepRow ? 'B' : null)
    }
  }
})

test('deleting from the reader respects a later selection on rollback', async () => {
  for (const result of ['success', 'failure', 'navigate']) {
    const {context, list, requests, row, expectSelection} = setup()
    list.selectedEmailId = 'B'
    context.selectKeyboardMailRow(row('B'))
    context.deleteMessage('B')
    expectSelection('C')
    assert.equal(list.empty, true)
    assert.equal(requests[0].path, '/api/messages/B?folder_id=inbox')
    if (result === 'navigate') context.moveKeyboardMailSelection(1)
    if (result === 'success') requests[0].resolve({ok: true, json: async () => ({status: 'deleted'})})
    else requests[0].reject(new Error('Offline'))
    await new Promise(resolve => setImmediate(resolve))
    expectSelection(result === 'failure' ? 'B' : result === 'navigate' ? 'D' : 'C')
    assert.equal(list.selectedEmailId, result === 'failure' ? 'B' : null)
  }
})

test('a move leaves a more recent keyboard selection alone and closes the removed reader', async () => {
  const {context, list, expectSelection, respond} = startAction('move')
  context.moveKeyboardMailSelection(1)
  context.moveKeyboardMailSelection(1)
  await respond()
  expectSelection('D')
  assert.equal(list.selectedEmailId, null)
  assert.equal(list.empty, true)
})

for (const key of ['Delete', '#', 'E']) {
  test('holding ' + key + ' sends one request and never seeds a new selection', async () => {
    const {context, keydown, requests, row, expectSelection} = setup()
    context.selectKeyboardMailRow(row('B'))
    keydown(key)
    for (let i = 0; i < 3; i++) keydown(key, true)
    assert.deepEqual(requests.map(r => r.targets[0].id), ['B'])
    assert.equal(requests[0].path, key === 'E' ? '/api/messages/archive' : '/api/messages/delete')
    requests[0].resolve({updated: 1})
    await settle()
    keydown(key, true)
    expectSelection('C')
    keydown(key)
    assert.deepEqual(requests.map(r => r.targets[0].id), ['B', 'C'])
    const empty = setup()
    empty.keydown(key, true)
    assert.equal(empty.requests.length, 0)
    empty.expectSelection(null)
  })
}

test('arrows repeat and separate Delete presses can target different rows immediately', () => {
  const {keydown, requests, expectSelection} = setup()
  keydown('ArrowDown')
  keydown('ArrowDown', true)
  keydown('ArrowDown', true)
  expectSelection('C')
  keydown('ArrowUp', true)
  expectSelection('B')
  for (const key of ['Delete', 'Delete', '#', '#']) keydown(key)
  assert.deepEqual(requests.map(r => r.targets[0].id), ['B', 'C', 'D', 'A'])
  expectSelection(null)
})

const settle = () => new Promise(resolve => setImmediate(resolve))

function holdRefresh(list) {
  const refresh = list.refreshCurrentFolder.bind(list)
  const waiting = []
  list.refreshCurrentFolder = () => new Promise((resolve, reject) => {
    waiting.push({finish: () => resolve(refresh()), fail: () => reject(new Error('Refresh failed'))})
  })
  return waiting
}

function trySameRow({context, requests}) {
  context.performMailSelectionAction('delete', null, [{id: 'B', thread: false}])
  context.deleteMessage('B')
  context.archiveThread('B', null, false)
  context.moveMessage('B', 'projects', false)
  assert.equal(requests.length, 1, 'no second request for B from a card or reader')
}

for (const action of ['archive', 'move', 'reader', 'delete', 'readerDelete']) {
  test(action + ' protects the original target through the mutation and delayed refresh', async () => {
    const state = startAction(action)
    const {list, keydown, requests, respond, expectSelection} = state
    const waiting = holdRefresh(list)
    await respond()
    assert.equal(waiting.length, 1)
    if (action !== 'delete' && action !== 'readerDelete') {
      keydown('Delete')
      assert.deepEqual(requests.map(r => r.targets ? r.targets[0].id : r.path.split('/')[3]), ['B'], 'a blocked Delete must not act on B or a neighbor')
      expectSelection('B')
    }
    trySameRow(state)
    waiting[0].finish()
    await settle()
    expectSelection('C')
    assert.equal(requests.length, 1, 'blocked actions are not replayed')
    keydown('Delete')
    assert.equal(requests[1].targets[0].id, 'C')
  })

  test(action + ' retries the list, never the successful mutation', async () => {
    const state = startAction(action)
    const {list, requests, respond, expectSelection, keydown} = state
    const waiting = holdRefresh(list)
    await respond()
    waiting[0].fail()
    await settle()
    if (action === 'delete' || action === 'readerDelete') expectSelection('C')
    else keydown('Delete')
    assert.equal(requests.length, 1, 'a rejected refresh does not make B actionable')
    assert.equal(waiting.length, 2)
    trySameRow(state)
    waiting[1].finish()
    await settle()
    expectSelection('C')
    assert.equal(requests.length, 1)
  })
}

test('a late retry leaves newer focus, selection and folders alone', async () => {
  for (const change of ['search', 'select', 'folder']) {
    const {context, document, list, row, respond, expectSelection} = startAction('move')
    const waiting = holdRefresh(list)
    await respond()
    waiting[0].fail()
    await settle()
    const input = {}
    if (change === 'search') document.activeElement = input
    if (change === 'folder') list.folderID = 'projects'
    if (change !== 'search') context.selectKeyboardMailRow(row('D'))
    assert.equal(waiting.length, 2)
    waiting[1].finish()
    await settle()
    if (change === 'search') assert.equal(document.activeElement, input)
    else expectSelection('D')
  }
})

test('a failed mutation or a fresh list retaining B allows a new explicit action on B', async () => {
  for (const action of ['archive', 'move', 'delete', 'reader']) {
    for (const result of ['failure', 'success']) {
      const {list, respond, requests, keydown, expectSelection} = startAction(action)
      list.keepRow = true
      await respond(result)
      expectSelection('B')
      keydown('Delete')
      assert.equal(requests[1].targets[0].id, 'B')
    }
  }
})

test('the first request owns its row immediately, including reader and toolbar actions', () => {
  for (const action of ['archive', 'move', 'reader', 'delete', 'readerDelete']) trySameRow(startAction(action))
})

test('after repeated refresh failures an explicit retry resyncs without replaying the action', async () => {
  for (const keepRow of [true, false]) {
    const {list, respond, requests, keydown, expectSelection} = startAction('archive')
    const waiting = holdRefresh(list)
    await respond()
    for (let i = 0; i < 2; i++) {
      assert.equal(waiting.length, i + 1)
      waiting[i].fail()
      await settle()
    }
    keydown('Delete')
    assert.equal(requests.length, 1)
    assert.equal(waiting.length, 3)
    list.keepRow = keepRow
    waiting[2].finish()
    await settle()
    expectSelection(keepRow ? 'B' : 'C')
    keydown('Delete')
    assert.equal(requests[1].targets[0].id, keepRow ? 'B' : 'C')
  }
})

test('a stale response cannot replace a folder opened during a removal refresh', async () => {
  let respond
  const list = Object.assign(virtualList(), {
    folderID: 'inbox', refreshURL: () => '/items', fetchHTML: () => new Promise(resolve => { respond = resolve }),
    ingestHTML() { this.folderID = 'inbox' }, render() {}, syncSelectionClasses() {}, replaceUrl() {}, updateHeader() {}, updateSyncHeader() {}, removeBanner() {},
  })
  const pending = list.refreshCurrentFolder({noAnimation: true, afterRemoval: true})
  list.folderID = 'projects'
  respond()
  await pending
  assert.equal(list.folderID, 'projects')
})

test('a reader action protects its own message while the list selection is elsewhere', async () => {
  const {context, list, requests, row, expectSelection} = setup()
  list.selectedEmailId = 'B'
  context.selectKeyboardMailRow(row('D'))
  context.archiveThread('B', null, false)
  context.deleteMessage('B')
  assert.deepEqual(requests.map(r => r.path), ['/api/messages/B/thread/archive'])
  requests[0].resolve({ok: true, json: async () => ({count: 1})})
  await settle()
  expectSelection('D')
  assert.equal(list.selectedEmailId, null)
})

test('the last pending row can be resynced without selecting or deleting it again', async () => {
  const {context, list, requests, respond, expectSelection} = startAction('delete', 'B')
  const waiting = holdRefresh(list)
  let retry
  context.showGoferToast = toast => { retry = toast.onSecondaryAction }
  await respond()
  for (let i = 0; i < 2; i++) {
    assert.equal(waiting.length, i + 1)
    waiting[i].fail()
    await settle()
  }
  expectSelection(null)
  assert.equal(typeof retry, 'function')
  retry()
  waiting[2].finish()
  await settle()
  expectSelection(null)
  assert.equal(requests.length, 1)
  assert.equal(context.mailRemovalBlocked('B'), false)
})

test('a blocked bulk action never silently skips the pending target', async () => {
  const {context, requests, keydown, respond} = startAction('archive')
  context.setMailSelected('D', true)
  keydown('Delete')
  assert.equal(requests.length, 1)
  assert.deepEqual([...context.selectedMailIds], ['B', 'D'])
  await respond('failure')
  keydown('Delete')
  assert.deepEqual(Array.from(requests[1].targets, t => t.id), ['B', 'D'])
})

test('only fresh rows release the target after a failed refresh, even if an earlier load also failed', async () => {
  const {list, respond, expectSelection, keydown, requests} = startAction('archive')
  const redraw = list.refreshCurrentFolder.bind(list)
  const loads = []
  Object.setPrototypeOf(list, virtualList())
  Object.assign(list, {
    container: {scrollTop: 0}, windowStart: 0, frontierUp: 0, filterCount: () => 0,
    refreshURL: () => '/items', captureListTransition() {},
    fetchHTML: () => new Promise((resolve, reject) => loads.push({resolve, reject})),
    ingestHTML(html) { if (html === 'fresh') redraw() },
    render() {}, syncSelectionClasses() {}, replaceUrl() {}, updateHeader() {}, updateSyncHeader() {}, removeBanner() {},
  })
  delete list.refreshCurrentFolder
  const previous = list.refreshCurrentFolder({noAnimation: true}).catch(() => {})
  await respond()
  for (let i = 0; i < 3; i++) {
    assert.equal(loads.length, i + 1)
    loads[i].reject(new Error('Offline'))
    await settle()
  }
  await previous
  await list.refreshCurrentFolder({html: 'prefetched', noAnimation: true})
  const sync = list.refreshCurrentFolder({noAnimation: true})
  loads[3].resolve('fresh')
  await sync
  expectSelection('C')
  keydown('Delete')
  assert.deepEqual(requests.map(r => r.targets[0].id), ['B', 'C'])
})

// Apply and archive in the Labels dialog: once the labels are saved, the
// emails the dialog was opened for are archived like with Archive.
function openLabels(open, ids) {
  const state = setup(ids)
  const {context, list, row} = state
  const labels = state.labels = {refreshed: [], toasts: []}
  Object.assign(context, {
    CSS: {escape: id => id},
    openLabelsDialog(targets, done, archive) { Object.assign(labels, {targets, done, archive}) },
    refreshAfterLabelMutation: id => labels.refreshed.push(id),
    showMailArchivedToast: result => labels.toasts.push(result.count),
    showGoferToast: toast => labels.toasts.push(toast.title),
  })
  context.selectKeyboardMailRow(row('B'))
  open(context, list)
  state.archive = () => labels.archive({targets: labels.targets, folderID: 'inbox', searchScope: null})
  state.respond = async (data = {updated: 1, count: 1}) => {
    const request = state.requests.at(-1)
    request.resolve(request.path === '/api/messages/archive' && !labels.fetched ? data : {ok: true, json: async () => data})
    await settle()
  }
  return state
}
const fromList = context => context.performMailSelectionAction('labels')
const fromCard = context => context.performMailSelectionAction('labels', null, [{id: 'B', thread: false}])

test('Apply and archive archives the selection and selects the next row', async () => {
  const {archive, requests, respond, row, expectSelection} = openLabels(fromList)
  const archived = archive()
  assert.deepEqual(requests.map(r => r.path), ['/api/messages/archive'])
  assert.deepEqual(Array.from(requests[0].targets, t => t.id), ['B'])
  await respond()
  await archived
  assert.equal(row('B'), undefined)
  expectSelection('C')
})

test('Apply and archive leaves the selection alone when the labels came from a card', async () => {
  const {context, archive, requests, respond, expectSelection} = openLabels(fromCard)
  context.selectKeyboardMailRow(context.mailRowById('D'))
  archive()
  assert.deepEqual(Array.from(requests[0].targets, t => t.id), ['B'])
  await respond()
  expectSelection('D')
})

test('Apply and archive still archives the right email after the selection changed', async () => {
  const {context, archive, requests, respond, expectSelection} = openLabels(fromList)
  context.selectKeyboardMailRow(context.mailRowById('D'))
  archive()
  assert.deepEqual(Array.from(requests[0].targets, t => t.id), ['B'])
  await respond()
  expectSelection('D')
})

test('Apply and archive never brings mail back after going to Archive or another folder', async () => {
  for (const folder of ['projects', 'archive']) {
    const {context, list, archive, requests, respond, expectSelection} = openLabels(fromList)
    context.mailFolderIsArchive = id => id === 'archive'
    list.folderID = folder
    context.selectKeyboardMailRow(context.mailRowById('D'))
    archive()
    assert.deepEqual(requests.map(r => r.path), ['/api/messages/archive'])
    assert.deepEqual(Array.from(requests[0].targets, t => t.id), ['B'])
    await respond()
    expectSelection('D')
  }
})

test('Apply and archive waits for the closing Labels dialog before it moves the selection', async () => {
  const close = []
  const {context, list, archive, respond, expectSelection} = openLabels(fromList)
  list.labelsDialog = {closest: () => null, addEventListener(event, fn) { assert.equal(event, 'dialog-close'); close.push(fn) }}
  let shown = false
  archive().then(() => { shown = true })
  await respond()
  assert.deepEqual([...context.selectedMailIds], ['B'])
  assert.equal(shown, false)
  close.forEach(fn => fn())
  await settle()
  expectSelection('C')
  assert.equal(shown, true)
})

test('Apply and archive reports that it could not start without an Archive folder', () => {
  const {context, archive, requests} = openLabels(fromList)
  context.archiveSelectionBlocked = () => true
  assert.ok(!archive(), 'the Labels dialog refreshes the page itself')
  assert.equal(requests.length, 0)
})

test('Apply and archive in the reader archives the conversation like its Archive button', async () => {
  for (const kept of [false, true]) {
    const {list, labels, archive, requests, respond} = openLabels((context, list) => {
      list.selectedEmailId = 'B'
      context.openMessageLabels('B', true)
    })
    list.keepRow = kept
    const archived = archive()
    assert.deepEqual(requests.map(r => r.path), ['/api/messages/B/thread/archive'])
    await respond()
    await archived
    assert.equal(list.selectedEmailId, kept ? 'B' : null)
    assert.deepEqual(labels.refreshed, kept ? ['B'] : [], 'an email that stays open shows its new labels')
    assert.deepEqual(labels.toasts, [1])
  }
})

test('Apply and archive in a message menu archives only that message', async () => {
  const {list, labels, archive, requests, respond} = openLabels((context, list) => {
    context.selectKeyboardMailRow(context.mailRowById('A'))
    list.selectedEmailId = 'A'
    context.openMessageLabels('B', false, 'projects')
  })
  labels.fetched = true
  const archived = archive()
  assert.deepEqual(requests.map(r => r.path), ['/api/messages/archive'])
  assert.deepEqual({...requests[0].targets[0]}, {id: 'B', thread: false, folder_id: 'projects'})
  await respond()
  await archived
  assert.equal(list.selectedEmailId, 'A')
  assert.deepEqual(labels.refreshed, ['A'], 'the conversation stays open and shows the new label')
  assert.deepEqual(labels.toasts, [1])
})

test('Apply and archive says when the server archived nothing', async () => {
  const {labels, archive, respond, expectSelection} = openLabels((context, list) => {
    list.selectedEmailId = 'B'
    context.openMessageLabels('B', false, 'projects')
  })
  labels.fetched = true
  archive()
  await respond({updated: 0, no_archive: 0})
  expectSelection('B')
  assert.deepEqual(labels.toasts, ['js.mail.archive.failed'])
  assert.deepEqual(labels.refreshed, ['B'])
})
