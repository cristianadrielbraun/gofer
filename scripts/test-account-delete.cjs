const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('  function setupAccountDeletionTracking(')
const end = source.indexOf('\n  }\n', start)
assert(start >= 0 && end > start, 'Missing the account deletion setup')

const listeners = {}, toasts = []
const context = vm.createContext({
  accountDeletionPolls: {},
  document: {
    body: { addEventListener(name, listener) { listeners[name] = listener } },
    querySelectorAll: () => [],
  },
  window: {},
  showGoferToast(toast) { toasts.push(toast) },
})
loadI18n(context)
vm.runInContext(source.slice(start, end + 4) + '\nsetupAccountDeletionTracking()', context)

function answer(status, responseText) {
  toasts.length = 0
  listeners['htmx:afterRequest']({ detail: {
    requestConfig: { verb: 'delete' }, pathInfo: { requestPath: '/api/accounts/work' }, xhr: { status, responseText },
  } })
  assert.equal(toasts.length, 1)
  return toasts[0].description
}

// A refusal says why the account stays; any other failure can be tried again.
assert.equal(answer(409, 'This account is your only way to sign in to Gofer.\n'), 'This account is your only way to sign in to Gofer.')
for (const [status, text] of [[409, ''], [503, 'upstream is down'], [0, '']]) {
  assert.match(answer(status, text), /try again/, String(status))
}
console.log('Account deletion feedback tests passed')
