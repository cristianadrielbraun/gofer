const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')

function helper(file, name) {
  const source = fs.readFileSync(path.join(__dirname, '../assets/js', file), 'utf8')
  const start = source.indexOf('function ' + name + '(')
  const end = source.indexOf('\n}', start)
  assert(start >= 0 && end > start, 'Missing helper: ' + name)
  return source.slice(start, end + 2)
}

const calls = [], toasts = []
const note = name => (...args) => { calls.push([name, ...args]) }
const context = vm.createContext({
  refreshSidebarAccountForSync: note('sidebar'),
  applyMailSyncIssueStatus: note('issue'),
  _mailSyncIsScheduledEvent: () => false,
  _mailSyncHasActiveManualRun: () => false,
  showGoferToast(toast) { toasts.push(toast) },
})
loadI18n(context)
vm.runInContext(helper('app.js', 'handleAccountSyncStatus') + '\n' + helper('settings.js', 'handleAccountPauseResult'), context)

// Pausing and resuming redraw the account in the sidebar and touch nothing
// else: they are neither a sync that ended nor one that failed.
for (const status of ['paused', 'resumed']) {
  calls.length = 0
  context.handleAccountSyncStatus({account_id: 'work', status})
  assert.deepEqual(calls, [['sidebar', 'work']], status)
}

context.handleAccountPauseResult({detail: {successful: true}})
assert.equal(toasts.length, 0, 'The redrawn card is answer enough')
context.handleAccountPauseResult({detail: {successful: false}})
assert.equal(toasts.length, 1, 'A choice that was not saved must say so')
assert.equal(toasts[0].variant, 'error')
assert(toasts[0].title && !toasts[0].title.startsWith('js.'))
// A sync button that finds everything paused says so, rather than that the
// sync failed; other errors still do.
const answer = headers => ({getResponseHeader: name => headers[name] || null, responseText: ''})
Object.assign(context, {
  _goferResponseText: () => 'answer', _mailSyncState: {active: false}, _mailSyncRunID: '', _mailSyncScopedBusyAccountID: '',
  stopMailSyncProgressState() {}, _setMailSyncButtonBusy() {}, _contactSidebarSyncActiveButton: null,
  _contactSidebarSyncButtonFromContext() {}, _setContactSidebarSyncButtonBusy() {}, window: {},
})
vm.runInContext(['_syncAnswerPaused', 'handleMailSidebarSyncResult', 'handleContactSidebarSyncResult'].map(name => helper('app.js', name)).join('\n'), context)
for (const button of ['handleMailSidebarSyncResult', 'handleContactSidebarSyncResult']) {
  for (const paused of [true, false]) {
    toasts.length = 0
    context[button]({detail: {successful: true, xhr: answer({'X-Gofer-Status': 'error', 'X-Gofer-Sync-Paused': paused ? 'true' : ''})}})
    assert.equal(toasts.length, 1)
    assert.equal(toasts[0].variant, paused ? 'warning' : 'error', button)
    assert.equal(toasts[0].title === 'Sync is paused', paused, button)
  }
}

// The new card's menu button takes the focus the closed menu had, unless the
// person is elsewhere by then, and other changes leave it alone.
const settings = fs.readFileSync(path.join(__dirname, '../assets/js/settings.js'), 'utf8')
const at = settings.indexOf('document.body.addEventListener("htmx:afterSettle"', settings.indexOf('function handleAccountPauseResult('))
const focused = [], body = {}, elsewhere = {}
let settled
context.document = {
  body: Object.assign(body, {addEventListener(name, callback) { settled = callback }}), activeElement: body,
  getElementById(id) { return {focus() { focused.push(id) }} },
}
vm.runInContext(settings.slice(at, settings.indexOf('\n})', at) + 3), context)
const settle = requestPath => settled({detail: {pathInfo: {requestPath}}})
settle('/api/accounts/work/sync-paused')
assert.deepEqual(focused, ['account-actions-menu-work-trigger'])
settle('/api/accounts/work/services')
context.document.activeElement = elsewhere
settle('/api/accounts/work/sync-paused')
assert.equal(focused.length, 1, 'Only a card redrawn by pausing, with the focus lost, takes it')
console.log('Account sync pause: sidebar refresh, sync buttons, keyboard focus and failed changes passed.')
