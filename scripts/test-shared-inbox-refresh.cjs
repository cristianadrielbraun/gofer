// Replay the app's EventSource listeners and the list's new mail behavior.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const test = require('node:test')
const vm = require('node:vm')

const script = name => fs.readFileSync(path.join(__dirname, '../assets/js', name), 'utf8')
const app = script('app.js')
const scroll = script('virtual-scroll.js')
const shared = { account_id: 'acc', folder_id: 'shared-id', folder_role: 'custom' }
const included = { ...shared, shared_in_unified_inbox: true }

function page(folderID = 'inbox') {
  const handlers = {}
  const calls = { badges: 0, arrivals: 0, urls: [], banners: 0, scheduled: 0 }
  const window = { addEventListener() {}, GoferMailSearch: { touches: () => true } }
  const context = vm.createContext({
    window, GoferMailSearch: window.GoferMailSearch, appEventSource: null, pendingSyncEvents: [], syncStatesByFolder: {},
    EventSource: function () { this.addEventListener = (name, fn) => { handlers[name] = fn } },
    mailOperationsChanged() {}, markKeptStale() {}, showBrowserTabNewMailNotification() {},
    updateMailSyncFolderProgress() {}, refreshSidebarUnread() { calls.badges++ },
    scheduleSyncRefresh() { calls.scheduled++ }, mailListNearTop: () => true,
  })
  vm.runInContext(scroll, context)
  const list = context.virtualMailList = Object.create(window.VirtualMailList.prototype)
  Object.assign(list, {
    folderID, viewMode: 'cards', selectedEmailId: '42', filters: {}, container: { scrollTop: 0 }, itemHeight: 50,
    newEmailCount: 0, removeBanner() {}, setSyncState() {}, mailListFetchLimit: () => 50,
    onNewEmail() { calls.arrivals++; window.VirtualMailList.prototype.onNewEmail.call(this) },
    showNewEmailBanner() { calls.banners++ },
    async refreshCurrentFolder(options) { calls.urls.push(this.refreshURL(options)) },
  })
  vm.runInContext(app.slice(app.indexOf('  function fillEmptyListDuringSync('), app.indexOf('  function mergeSyncRefreshOptions(')), context)
  vm.runInContext(app.slice(app.indexOf('  function mailFolderSyncStateFromEvent('),
    app.indexOf('  function currentSidebarActiveFolder(')) +
    app.slice(app.indexOf('  function mailListCanChangeForAccount('),
      app.indexOf('  window.refreshSidebarUnread =')) + '\nsetupSSE()', context)
  const send = (name, data) => handlers[name]({ data: JSON.stringify(data) })
  return { calls, list, send }
}

test('a shared arrival refreshes the unified inbox once, keeping the selection', () => {
  const { calls, send } = page()
  send('new-mail', included)
  assert.equal(calls.badges, 1)
  assert.equal(calls.arrivals, 1)
  assert.equal(calls.urls.length, 1)
  assert.match(calls.urls[0], /^\/mail\/folder\/inbox\/items\?.*selected=42/)
  send('sync-complete', shared)
  assert.equal(calls.scheduled, 0)
})

test('only the exact folder or an included inbox gets the arrival', () => {
  for (const [folder, data, want] of [
    ['inbox', shared, 0],
    ['shared-id', shared, 1],
    ['shared-id', included, 1],
    ['another-id', included, 0],
    ['sent', included, 0],
    ['inbox', { ...shared, folder_id: 'own', folder_role: 'inbox' }, 1],
  ]) {
    const { calls, send } = page(folder)
    send('new-mail', data)
    assert.equal(calls.arrivals, want, folder)
  }
})

test('a completion without a role before the arrival leaves one banner when scrolled', () => {
  const { calls, list, send } = page()
  list.container.scrollTop = 500
  send('sync-complete', { folder_id: shared.folder_id, provider: 'jmap' })
  send('new-mail', included)
  assert.equal(calls.banners, 1)
  assert.equal(calls.urls.length + calls.scheduled, 0)
  assert.equal(list.container.scrollTop, 500)
})

test('the unified inbox keeps its filters and skips an unrelated account', () => {
  const { calls, list, send } = page()
  list.filters = { accountId: 'other', unread: true }
  send('new-mail', included)
  assert.equal(calls.arrivals, 0)
  list.filters.accountId = 'acc'
  send('new-mail', included)
  assert.equal(calls.arrivals, 1)
  assert.match(calls.urls[0], /unread=1.*account_id=acc/)
})

test('an open search refreshes through the search handler only', () => {
  const { calls, list, send } = page()
  list.searchScope = { folder: 'inbox' }
  send('new-mail', included)
  assert.equal(calls.scheduled, 1)
  assert.equal(calls.arrivals, 0)
})

test('an empty list fills while a first sync is still running', () => {
  const progress = { ...shared, current: 500, total: 9000 }
  for (const [name, totalCount, data, want] of [
    ['empty', 0, progress, 1],
    ['Gmail, which marks its progress as a refresh', 0, { ...progress, refresh_only: true }, 1],
    ['nothing downloaded yet', 0, { ...progress, current: 0 }, 0],
    ['with mail', 50, progress, 0],
    ['another folder', 0, { ...progress, folder_id: 'another-id' }, 0],
  ]) {
    const { calls, list, send } = page('shared-id')
    list.totalCount = totalCount
    send('sync-progress', data)
    assert.equal(calls.scheduled, want, name)
  }
})
