// Checks the app's own question dialogs (goferConfirm and goferPrompt in
// assets/js/actions.js) and the mail sync progress dialog (app.js) on
// shadcn-templ v2's dialog: the dialog element carries the id, fires
// dialog-close once closed, and opens through window.templ.dialog.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const actions = fs.readFileSync(path.join(__dirname, '../assets/js/actions.js'), 'utf8')
const app = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')

function slice(source, from, to) {
  const start = source.indexOf(from)
  const end = source.indexOf(to, start)
  assert(start >= 0 && end > start, 'missing ' + from)
  return source.slice(start, end)
}

// An element with the few things the helpers use.
function element(attrs = {}) {
  return {
    attrs, hidden: false, style: {}, textContent: '', value: '', listeners: {},
    getAttribute(name) { return name in this.attrs ? this.attrs[name] : null },
    setAttribute(name, value) { this.attrs[name] = String(value) },
    addEventListener(type, fn) { (this.listeners[type] = this.listeners[type] || []).push(fn) },
    fire(type) { const fns = this.listeners[type] || []; this.listeners[type] = []; fns.forEach((fn) => fn({ type })) },
    focus() {}, select() {},
  }
}

function dialogWith(parts) {
  const dialog = element({ 'data-slot': 'dialog-content' })
  dialog.querySelector = (selector) => {
    if (selector in parts) return parts[selector]
    return null
  }
  dialog.querySelectorAll = (selector) => parts[selector + '*'] || []
  return dialog
}

async function main() {
  // goferConfirm: accepted resolves true, closed otherwise resolves false.
  const parts = {
    '[data-app-confirm-title]': element(), '[data-app-confirm-message]': element(),
    '[data-app-confirm-accept]': element(), '[data-app-confirm-accept-destructive]': element(),
    '[data-app-confirm-cancel]': element(),
  }
  const confirm = dialogWith(parts)
  const opened = []
  const context = vm.createContext({
    goferT: (key) => key,
    setTimeout: (fn) => fn(),
    document: { getElementById: (id) => (id === 'app-confirm-dialog' ? confirm : null) },
    window: {
      templ: { dialog: { open(id) { opened.push(id) }, close(id) { if (id === 'app-confirm-dialog') confirm.fire('dialog-close') } } },
    },
  })
  vm.runInContext(slice(actions, '  function openAppDialog(', '  // goferPrompt asks for one text'), context)

  const yes = context.window.goferConfirm({ title: 'Delete "Lunch on Friday?"' })
  assert.deepEqual(opened, ['app-confirm-dialog'], 'the confirm dialog opens')
  assert.equal(parts['[data-app-confirm-title]'].textContent, 'Delete "Lunch on Friday?"')
  parts['[data-app-confirm-accept]'].onclick()
  assert.equal(await yes, true, 'confirming resolves true once the dialog has closed')

  const no = context.window.goferConfirm({})
  confirm.fire('dialog-close')
  assert.equal(await no, false, 'closing without confirming resolves false')

  // The sync progress dialog opens and closes through v2.
  const sync = element({ id: 'mail-sync-progress-dialog' })
  const calls = []
  const syncContext = vm.createContext({
    renderMailSyncProgressDialog() {},
    document: { getElementById: (id) => (id === 'mail-sync-progress-dialog' ? sync : null) },
    window: { templ: { dialog: { open(d) { calls.push(['open', d]) }, close(d) { calls.push(['close', d]) } } } },
  })
  vm.runInContext(slice(app, 'function openMailSyncProgressDialog()', 'function _mailSyncModeLabel('), syncContext)
  syncContext.openMailSyncProgressDialog()
  syncContext.closeMailSyncProgressDialog()
  assert.deepEqual(calls, [['open', sync], ['close', sync]], 'v2 opens and closes the sync dialog')

  console.log('App dialogs: confirm resolves on close, sync progress opens through v2 passed.')
}

main().catch((error) => { console.error(error); process.exit(1) })
