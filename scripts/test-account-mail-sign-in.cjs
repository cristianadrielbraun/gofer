const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// Turning signing in with an account on or off closes its dialog, says which
// it was, and shows the accounts again so the cards and menus match.
const settings = fs.readFileSync(path.join(__dirname, '../assets/js/settings.js'), 'utf8')
const start = settings.indexOf('document.addEventListener("account-mail-sign-in-changed"')
assert(start >= 0, 'missing the listener')
const script = settings.slice(start, settings.indexOf('\n})\n', start) + 4)

function change(value, onSettings) {
  const seen = { closed: [], toasts: [], loads: [] }
  let handler
  vm.runInNewContext(script, {
    document: {
      addEventListener(type, fn) { handler = fn },
      getElementById: id => (onSettings && id === 'settings-content' ? {} : null),
    },
    window: {
      templ: { dialog: { close: id => seen.closed.push(id) } },
      htmx: { ajax: (method, url, options) => seen.loads.push([method, url, options.target]) },
    },
    goferT: key => key,
    showGoferToast: options => seen.toasts.push(options.title),
  })
  handler({ detail: { value } })
  return seen
}

assert.deepEqual(change('on', true), {
  closed: ['account-mail-sign-in-dialog'],
  toasts: ['js.settings.account.mail_sign_in_on'],
  loads: [['GET', '/settings/accounts', '#settings-content']],
})
assert.deepEqual(change('off', true).toasts, ['js.settings.account.mail_sign_in_off'])
assert.deepEqual(change('on', false).loads, [], 'loaded the accounts on another page')

console.log('account mail sign-in ok')
