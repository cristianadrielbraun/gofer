const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => source.slice(source.indexOf(start), source.indexOf(end))

// One recipient is enough to send a message, now or later, in To, Cc or Bcc.
let statuses = []
let requests = []
const form = {id: 'compose-form', dataset: {}, fields: {}}
form.querySelector = s => {
  const name = (/^input\[name="(\w+)"\]$/.exec(s) || [])[1]
  return name in form.fields ? {name, value: form.fields[name]} : null
}
form.querySelectorAll = () => Object.keys(form.fields).map(name => ({name, value: form.fields[name]}))
const context = vm.createContext({
  document: {getElementById: id => id === 'compose-form' ? form : null},
  URLSearchParams,
  fetch: (url, options) => { requests.push([url, options.body]); return new Promise(() => {}) },
  showSendStatus: (status, text) => statuses.push(status + ': ' + text),
  _composePendingUploads: () => 0,
  finalizeComposeRecipients: () => true,
  validateComposeOneTimeFrom: () => true,
  readyComposeMacros: () => true,
  _syncComposeFormEditor() {},
  validateComposeMessageSize: () => true,
  _composeSkipsField: () => false,
  _setComposeSending() {},
  getComposeScheduleTimeInputs: () => ({}),
})
loadI18n(context)
vm.runInContext(slice('// composeHasRecipients says', 'function _composeFormFrom(') + slice('function sendCompose(', 'function prepareComposeSchedule(') + slice('function scheduleCompose(', 'var scheduledAt = zonedDateTimeToDate(') + '}', context)

const run = (name, fields) => {
  form.fields = {to: '', cc: '', bcc: '', body: 'See you there', ...fields}
  statuses = []
  requests = []
  context[name](false)
}
const nobody = 'failed: Please enter at least one recipient.'

for (const field of ['to', 'cc', 'bcc']) {
  run('sendCompose', {[field]: 'sam@example.com'})
  assert.deepEqual(statuses, ['sending: Sending...'], `sending with only ${field}`)
  assert.equal(requests.length, 1)
  assert.equal(new URLSearchParams(requests[0][1]).get(field), 'sam@example.com')
  // Sending later goes on to ask when.
  run('scheduleCompose', {[field]: 'sam@example.com'})
  assert.equal(statuses.length, 1)
  assert.notEqual(statuses[0], nobody, `sending later with only ${field}`)
}
for (const name of ['sendCompose', 'scheduleCompose']) {
  run(name, {to: ' '})
  assert.deepEqual(statuses, [nobody])
  assert.equal(requests.length, 0)
}
