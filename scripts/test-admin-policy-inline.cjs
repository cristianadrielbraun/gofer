const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// A policy setting changed in its row is sent as soon as it changes, unless
// nothing changed or the change opens the setting's dialog first (admin.js).
const source = fs.readFileSync(path.join(__dirname, '../assets/js/admin.js'), 'utf8')
const start = source.indexOf('// A policy setting changed in its row')
const end = source.indexOf('\n})', start) + 3
assert(start > 0 && end > start, 'Missing the policy row hook')

const listeners = []
const visited = []
vm.runInNewContext(source.slice(start, end), {
  document: { addEventListener(name, callback) { if (name === 'change') listeners.push(callback) } },
  window: { location: { assign(url) { visited.push(url) } } },
  encodeURIComponent,
})
assert.equal(listeners.length, 1, 'The hook listens for changes')

function row({ current, confirm = '', path = '' }) {
  const hidden = { value: current }
  const form = {
    sent: 0,
    attributes: { 'data-admin-policy-current': current, 'data-admin-policy-confirm': confirm, 'data-admin-policy-confirm-path': path },
    getAttribute(name) { return this.attributes[name] || null },
    querySelector(selector) { assert.equal(selector, '[data-admin-policy-switch-value]'); return hidden },
    requestSubmit() { this.sent++ },
  }
  return { form, hidden }
}
function control(kind, form, fields) {
  return Object.assign({
    closest(selector) { assert.equal(selector, 'form[data-admin-policy-inline]'); return form },
    matches(selector) { return selector === '[data-admin-policy-' + kind + ']' },
  }, fields)
}

// A switch sends what it was turned to.
const exportRow = row({ current: 'true' })
listeners[0]({ target: control('switch', exportRow.form, { checked: false }) })
assert.equal(exportRow.form.sent, 1, 'Turning a switch off sends it')
assert.equal(exportRow.hidden.value, 'false', 'The switch sends false')

// A dropdown sends its choice, but not the one it already had.
const lengthRow = row({ current: '15' })
listeners[0]({ target: control('select', lengthRow.form, { value: '15' }) })
assert.equal(lengthRow.form.sent, 0, 'Picking the same length sends nothing')
listeners[0]({ target: control('select', lengthRow.form, { value: '20' }) })
assert.equal(lengthRow.form.sent, 1, 'Picking another length sends it')

// A change with consequences opens the dialog with that choice instead.
const proxiesRow = row({ current: 'true', confirm: 'false', path: '/admin/policies/default/settings/mail.own_proxies' })
listeners[0]({ target: control('switch', proxiesRow.form, { checked: false }) })
assert.equal(proxiesRow.form.sent, 0, 'Stopping own proxies is not sent from the row')
assert.deepEqual(visited, ['/admin/policies/default/settings/mail.own_proxies?value=false'])
listeners[0]({ target: control('switch', row({ current: 'false', confirm: 'false', path: '/x' }).form, { checked: true }) })
assert.equal(visited.length, 1, 'Allowing them again needs no dialog')

// Text is sent when its field is left with something else in it, without
// the spaces around it; leaving it as it was sends nothing.
const nameRow = row({ current: 'Example Co. mail' })
listeners[0]({ target: control('text', nameRow.form, { value: ' Example Co. mail ' }) })
assert.equal(nameRow.form.sent, 0, 'Leaving the name as it was sends nothing')
listeners[0]({ target: control('text', nameRow.form, { value: 'Example mail' }) })
assert.equal(nameRow.form.sent, 1, 'A new name is sent')
const emptied = row({ current: 'Lunch on Friday?' })
listeners[0]({ target: control('text', emptied.form, { value: '' }) })
assert.equal(emptied.form.sent, 1, 'Emptying the text sends it, taking the setting back to none')

// Other changes inside the form are left alone.
const other = row({ current: 'true' })
listeners[0]({ target: control('other', other.form, {}) })
assert.equal(other.form.sent, 0, 'Other inputs send nothing')

console.log('admin policy row tests passed')
