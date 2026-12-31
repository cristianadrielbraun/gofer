const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')

// The page's whole mail sync state, from its variables to the handlers of the
// server's events, run against a page without a sidebar or an open dialog.
const app = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const from = app.indexOf('\nvar _mailSyncRunID = ""')
const to = app.indexOf('\nvar _contactSidebarSyncActiveButton', from)
assert(from >= 0 && to > from, 'Missing the mail sync code')

function page() {
  const context = vm.createContext({
    window: {}, setTimeout() {},
    document: { querySelector: () => null, querySelectorAll: () => [], getElementById: () => null, addEventListener() {} },
    showGoferToast(toast) { context.toast = toast },
    _mailSyncIssuesByAccount: {}, _mailSyncIssueOrder: [],
  })
  loadI18n(context)
  vm.runInContext(app.slice(from, to), context)
  const button = { hasAttribute: () => true, getAttribute: () => 'work', dataset: {}, closest() { return button } }
  return {
    context,
    state: () => vm.runInContext('_mailSyncState', context),
    accounts: () => Object.values(vm.runInContext('_mailSyncState.accounts', context)).map(account => account.id),
    click(mode) { context.handleMailSidebarSyncStart({ target: button }, mode) },
    answer(run, mode) {
      const headers = { 'X-Gofer-Mail-Sync-Run-ID': run, 'X-Gofer-Mail-Sync-Mode': mode || 'sync' }
      context._goferResponseText = () => 'Mail sync started for 1 account.'
      context.handleMailSidebarSyncResult({ detail: { successful: true, xhr: { getResponseHeader: name => headers[name] || null, responseText: '' } } })
    },
    manual(phase, run, extra) {
      context.handleMailManualSyncEvent(phase, Object.assign({ run_id: run, mode: 'sync', account_ids: ['work'], accounts_total: 1, accounts_done: phase === 'complete' ? 1 : 0 },
        phase === 'progress' ? { account_id: 'work', account_index: 1, status: 'syncing' } : {}, phase === 'complete' ? { status: 'ok' } : {}, extra))
    },
    scheduled(phase, done) {
      context.handleMailScheduledSyncEvent(phase, Object.assign({ run_id: 'background', kind: 'scheduled', account_ids: ['work', 'home', 'club'], accounts_total: 3, accounts_done: done || 0 },
        phase === 'progress' ? { account_id: 'home', account_index: 2, status: 'synced' } : {}, phase === 'complete' ? { status: 'ok' } : {}))
    },
  }
}

function finished(p, message) {
  assert.equal(p.context.toast.icon, 'success', message + ': the popup says the sync is done')
  assert.equal(p.context.toast.duration > 0, true, message + ': the popup goes away by itself')
  assert.equal(p.state().active, false, message + ': no sync is left running')
}

// Both orders in which the answer to the click and the first event can come.
for (const answerFirst of [true, false]) {
  const order = answerFirst ? 'answer first' : 'event first'
  const start = p => {
    p.click()
    if (answerFirst) p.answer('mine')
    p.manual('started', 'mine')
    if (!answerFirst) p.answer('mine')
    p.manual('progress', 'mine')
  }

  let p = page()
  start(p)
  assert.equal(p.context.toast.icon, 'spinner')
  p.manual('complete', 'mine')
  finished(p, order + ', alone')

  // A background sync of every account was running when one was picked, and
  // ends before or after it.
  for (const endsFirst of [true, false]) {
    const name = order + ', background sync ends ' + (endsFirst ? 'first' : 'last')
    p = page()
    p.scheduled('started')
    p.scheduled('progress', 1)
    start(p)
    assert.deepEqual(p.accounts(), ['work'], name + ': only the picked account is listed')
    if (endsFirst) p.scheduled('complete', 3)
    p.manual('complete', 'mine')
    finished(p, name)
    if (endsFirst) continue
    const popup = p.context.toast
    p.scheduled('progress', 2)
    assert.equal(p.state().kind, 'scheduled', name + ': the background sync shows again')
    p.scheduled('complete', 3)
    assert.equal(p.state().active, false, name)
    assert.equal(p.context.toast, popup, name + ': the background sync has no popup')
  }
}

// A sync can be over before the click's own answer arrives.
let p = page()
p.click()
p.manual('started', 'mine')
p.manual('progress', 'mine')
p.manual('complete', 'mine')
p.answer('mine')
finished(p, 'answer last')

// A Gmail repair goes on while an account is synced: the popup stays for it.
p = page()
p.click('repair')
p.answer('repair', 'repair')
p.manual('started', 'repair', { mode: 'repair', account_ids: ['gmail'] })
p.click()
p.answer('mine')
p.manual('started', 'mine')
p.manual('complete', 'mine')
assert.equal(p.context.toast.icon, 'spinner', 'The repair is still running')
assert.equal(p.state().active, true)
p.manual('complete', 'repair', { mode: 'repair', account_ids: ['gmail'] })
finished(p, 'repair after sync')

console.log('Mail sync popup: finishing beside background syncs, repairs and late answers passed.')
