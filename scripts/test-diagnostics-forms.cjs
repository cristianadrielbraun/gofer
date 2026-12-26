const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// The diagnostics pages' buttons send their form's fields, so the console
// gets the CSRF token it asks for (diagnostics.js).
const source = fs.readFileSync(path.join(__dirname, '../assets/js/diagnostics.js'), 'utf8')
function functionSource(name) {
  const match = source.match(new RegExp(`\\n  function ${name}\\([\\s\\S]*?\\n  }`))
  assert(match, `${name} is missing`)
  return match[0]
}

const forms = {}
function form(selector, action, token) {
  forms[selector] = {
    action,
    fields: [['_csrf', token]],
    button: { disabled: false },
    addEventListener(name, callback) { assert.equal(name, 'submit'); this.submit = callback },
  }
}
form('[data-avatar-recheck-form]', '/admin/avatar-backfill/recheck', 'token-recheck')
form('[data-avatar-cancel-form]', '/admin/avatar-backfill/cancel', 'token-cancel')
form('[data-contact-backfill-form]', '/admin/contacts/backfill?user_id=alex', 'token-contacts')

const sent = []
const context = {
  document: { querySelector: selector => forms[selector] || null },
  qs: (selector, base) => { assert.equal(selector, 'button'); return base.button },
  scheduleStatusRefresh() {},
  refreshContactStatus() {},
  URLSearchParams,
  FormData: class { constructor(of) { return new Map(of.fields) } },
  fetch(url, options) { sent.push([options.method, url, String(options.body)]); return Promise.resolve({}) },
}
vm.runInNewContext(['postForm', 'bindForceRecheck', 'bindCancelBackfill', 'bindForceContactBackfill'].map(functionSource).join('\n') +
  '\nbindForceRecheck(); bindCancelBackfill(); bindForceContactBackfill()', context)

Object.values(forms).forEach(each => {
  let prevented = false
  each.submit({ preventDefault() { prevented = true } })
  assert(prevented, `${each.action} is sent without leaving the page`)
})
assert.deepEqual(sent, [
  ['POST', '/admin/avatar-backfill/recheck', '_csrf=token-recheck'],
  ['POST', '/admin/avatar-backfill/cancel', '_csrf=token-cancel'],
  ['POST', '/admin/contacts/backfill?user_id=alex', '_csrf=token-contacts'],
])
console.log('diagnostics form tests passed')
