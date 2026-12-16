const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
function slice(start, end) {
  const from = source.indexOf(start)
  const to = source.indexOf(end, from)
  assert.ok(from >= 0 && to > from, 'found ' + start)
  return source.slice(from, to)
}

function element(attributes = {}) {
  const classes = new Set()
  return {
    classList: {
      add: value => classes.add(value),
      remove: value => classes.delete(value),
      contains: value => classes.has(value),
      toggle: (value, enabled) => enabled ? classes.add(value) : classes.delete(value),
    },
    getAttribute: key => attributes[key] ?? null,
    hasAttribute: key => Object.hasOwn(attributes, key),
    setAttribute: (key, value) => { attributes[key] = value },
  }
}

const requests = []
const refreshed = []
const scope = { value: 'account' }
const search = { value: 'Projects', focus() {} }
const create = element()
create.querySelector = () => ({})
const scopePicker = element()
const newRow = element()
const newCheck = element()
const badge = element()
badge.classList.add('hidden')
newRow.querySelector = selector => ({
  '[data-mail-labels-name]': {},
  '[data-mail-labels-check]': newCheck,
  '[data-mail-label-global-badge]': badge,
})[selector]
const rows = [element({
  'data-mail-labels-key': 'projects',
  'data-mail-label-global': '',
  'data-mail-label-id': 'global-projects',
})]
const rowList = { insertBefore: row => rows.unshift(row) }
const template = { content: { firstElementChild: { cloneNode: () => newRow } } }
const dialog = {
  querySelector: selector => ({
    '[data-mail-labels-search]': search,
    '[data-mail-labels-create]': create,
    '[data-mail-labels-create-scope]': scopePicker,
    '[data-mail-labels-scope]': scope,
    '[data-mail-labels-rows]': rowList,
    'template[data-mail-labels-row-template]': template,
  })[selector],
  querySelectorAll: () => rows,
}
const context = vm.createContext({
  document: {
    querySelector: selector => selector === '[data-mail-view-folder]' ? element({ 'data-mail-view-folder': 'reader-folder' }) : null,
    getElementById: () => null,
  },
  fetch: async (url, options) => {
    requests.push({ url, body: JSON.parse(options.body) })
    return { ok: true }
  },
  FormData: function (form) { return new Map(Object.entries(form.fields)) },
  goferT: key => key,
  labelsDialogRoot: () => dialog,
  mailActionPayload: body => body,
  refreshAfterLabelMutation: id => refreshed.push(id),
  syncLabelsDialogApply() {},
  window: { templ: { dialog: { close() {} } } },
})
vm.runInContext(
  slice('function filterLabelsDialog(', 'function applyLabelsDialog(') +
  slice('function postLabelChange(', 'function refreshAfterLabelMutation('),
  context,
)

context.filterLabelsDialog()
assert.equal(create.classList.contains('hidden'), false, 'a global name does not block account creation')
scope.value = 'global'
context.filterLabelsDialog()
assert.equal(create.classList.contains('hidden'), true, 'a global name blocks duplicate global creation')
scope.value = 'account'
rows[0] = element({ 'data-mail-labels-key': 'projects' })
context.filterLabelsDialog()
assert.equal(create.classList.contains('hidden'), true, 'an account name blocks duplicate account creation')
scope.value = 'global'
context.filterLabelsDialog()
assert.equal(create.classList.contains('hidden'), false, 'an account name does not block global creation')
context.createLabelFromSearch()
assert.equal(rows[0].getAttribute('data-mail-label-option'), 'Projects')
assert.equal(rows[0].hasAttribute('data-mail-label-create-global'), true)
assert.equal(newCheck.checked, true)
assert.equal(badge.classList.contains('hidden'), false)
assert.equal(scopePicker.classList.contains('hidden'), true)

const targets = [{ id: '42', thread: true }]
const searchScope = { scope: 'all' }

async function testRequests() {
  await context.postLabelChange('/api/messages/label', targets, 'Projects', 'inbox')
  await context.postLabelChange('/api/messages/label', targets, 'Projects', 'inbox', '', searchScope, { scope: 'global' })
  await context.postLabelChange('/api/messages/unlabel', targets, 'Projects', 'inbox', '', searchScope, { id: 'global-projects' })
  await context.removeLabelMessage('42', 'Projects', true, 'global-projects')

  const submit = {}
  const error = element()
  const form = element({ 'data-mail-label-id': 'global-projects', 'data-mail-label-scope': 'account' })
  form.querySelector = selector => selector === '[type="submit"]' ? submit : error
  const event = { preventDefault() {}, target: form }
  form.fields = {}
  await context.saveMailLabelScope(event)
  assert.equal(error.textContent, 'js.mail.labels.choose_account')
  assert.equal(requests.length, 4)
  form.fields.account_id = 'a1'
  await context.saveMailLabelScope(event)
  form.setAttribute('data-mail-label-scope', 'global')
  form.fields = { consolidate: '1' }
  await context.saveMailLabelScope(event)

  assert.deepEqual(requests, [
    { url: '/api/messages/label', body: { targets, label: 'Projects', folder_id: 'inbox' } },
    { url: '/api/messages/label', body: { targets, label: 'Projects', folder_id: 'inbox', search_scope: searchScope, label_scope: 'global' } },
    { url: '/api/messages/unlabel', body: { targets, label: 'Projects', folder_id: 'inbox', search_scope: searchScope, label_id: 'global-projects' } },
    { url: '/api/messages/42/unlabel', body: { label: 'Projects', label_id: 'global-projects', thread: true, folder_id: 'reader-folder' } },
    { url: '/api/labels/global-projects/scope', body: { scope: 'account', account_id: 'a1', consolidate: false } },
    { url: '/api/labels/global-projects/scope', body: { scope: 'global', consolidate: true } },
  ])
  assert.deepEqual(refreshed, ['42'])
}

testRequests().then(() => console.log('Mail label scope tests passed')).catch(error => {
  console.error(error)
  process.exitCode = 1
})
