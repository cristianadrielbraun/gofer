// Removing a single selected row keeps the keyboard in the list, with the reader empty.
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
  const rows = [...ids].map((emailId, position) => {
    const anchor = {
      focus() { document.activeElement = anchor },
      closest: selector => selector === '#mail-list-scroll' ? list : null,
      blur() { document.activeElement = document.body },
      click() { opened.push(emailId) },
    }
    return {
      dataset: {emailId, position: String(position), isRead: String(position < 2)},
      style: {}, closest: () => null, scrollIntoView() {},
      querySelector: selector => selector === ':scope > a' ? anchor : null,
    }
  })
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
    body: {}, getElementById: id => id === 'calendar-main' ? null : id === 'mail-move-dialog' ? list.dialog || null : {_virtualMailList: list},
    addEventListener(name, fn) { if (name === 'keydown') handlers.push(fn) },
    querySelectorAll: selector => selector.includes('data-email-id') ? rows.slice().reverse() : [],
    querySelector: selector => selector.includes('[data-mail-move-folder]') && list.destination
      ? {getAttribute: () => list.destination} : row(selector.match(/data-email-id="([^"]+)"/)?.[1]) || null,
  }
  const context = vm.createContext({
    window: {}, document, virtualMailList: list, cssEscape: id => id,
    selectedMailIds: selected, lastSelectedMailId: null, mailSelectionBusy: false,
    selectedMailThreads: new Map(), mailThreadSubIds: new Map(),
    syncMailSelectionControls() {}, setMailViewEmpty() { list.empty = true },
    mailActionCurrentFolderID: () => list.folderID, mailListOnlyReaderOpen: () => false,
    goferT: key => key, showGoferToast() {}, showMailActionSkippedToast() {}, refreshSidebarUnread() {},
    mailFolderIsArchive: () => false, archiveSelectionBlocked: () => false,
    mailAccountsWithoutArchive: () => [], goferTn: key => key, missingFolderFromResponse: () => null,
    moveDialogSelection: null, closeMoveDialog() {}, showMailMovedToast() {},
    fetch(path, options) {
      const targets = options.body && JSON.parse(options.body).targets
      return new Promise((resolve, reject) => requests.push({path, targets, resolve, reject}))
    },
    sendBulkMessageAction(path, targets) {
      return new Promise((resolve, reject) => requests.push({path, targets, resolve, reject}))
    },
  })
  vm.runInContext(
    slice('function renderedMailRows()', 'function mailThreadSelectionState(') +
    slice('function clearMailSelection(', 'function mailRowInfoFromHTML(') +
    slice('function mailRowIsThread(', 'function applyMailSelectChoice(') +
    slice('function mailSelectAllKey(', 'function selectAllMatchingMail(') +
    slice('function selectedMailTargets(', 'function mailSelectionActionName(') +
    slice('function applyOptimisticRemove(', 'function selectionWithoutArchive(') +
    slice('function setupMailKeyboardShortcuts()', 'function focusMailSearch(') +
    slice('function mailDeleteFolderQuery(', 'function confirmPermanentMailDelete(') +
    slice('function deleteMessage(', 'function mailAccountsWithoutArchive(') +
    slice('function archiveThread(', 'function deleteThread(') +
    slice('function runScopedMailAction(', 'function mailActionCurrentFolderID(') +
    slice('function moveMessage(', 'function showMailMovedToast(') +
    slice('function moveMessagesOutOfFolder(', 'var moveDialogSelection') +
    slice('function confirmMoveDialog(', 'function loadFolderRulesCount('), context)
  context.window.applyOptimisticMailRemove = context.applyOptimisticRemove
  context.window.mailRemovalBlocked = context.mailRemovalBlocked
  context.window.beginMailRemovalSelection = context.beginMailRemovalSelection
  context.setupMailKeyboardShortcuts()
  function keydown(key, repeat = false) {
    const event = {key, repeat, target: document.activeElement, preventDefault() { this.defaultPrevented = true }}
    handlers.forEach(handle => handle(event))
  }
  function expectSelection(id) {
    assert.deepEqual([...selected], id ? [id] : [], 'the adjacent row is selected')
    if (id) assert.equal(document.activeElement, row(id).querySelector(':scope > a'), 'the selected link has focus')
  }
  return {context, list, row, opened, requests, expectSelection, document, keydown}
}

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

function virtualList(document = {}) {
  const window = {addEventListener() {}}
  Object.assign(document, {getElementById() {}, querySelector() {}, addEventListener() {}})
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../assets/js/virtual-scroll.js'), 'utf8'),
    {window, document, URLSearchParams, setTimeout() {}})
  return Object.create(window.VirtualMailList.prototype)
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

  for (const moveFocus of [false, true]) {
    const list = virtualList(document)
    const input = {matches: () => false}
    const link = {matches: () => true, parentElement: {dataset: {emailId: 'C'}}}
    const replacement = {focus() { document.activeElement = replacement }}
    document.activeElement = link
    let respond
    Object.assign(list, {
      container: {scrollTop: 0, clientHeight: 300}, itemHeight: 100, effectiveCount: 3,
      windowStart: 0, frontierUp: 0, overscan: 10, spacerTop: {style: {}}, spacerBottom: {style: {}},
      itemsContainer: {
        style: {}, contains: node => node === link,
        querySelector: selector => selector.includes('data-email-id="C"') ? replacement : null,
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
    if (result === 'success') requests[0].resolve({ok: true})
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
