// Apply and archive in the Labels dialog archives only after every label is saved.
const test = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('var _labelsDialog = null')
const end = source.indexOf('function removeLabelMessage(', start)
assert.ok(start >= 0 && end > start)

function check(name) {
  const attrs = {'data-initial': 'none', 'data-state': 'none'}
  const row = {getAttribute: () => name}
  return {
    getAttribute: key => attrs[key],
    setAttribute(key, value) { attrs[key] = value },
    closest: selector => selector === '[data-mail-label-option]' ? row : null,
  }
}

// answers are what the server says to each label request, in order.
function setup({targets = 1, labels = ['Travel'], answers = []} = {}) {
  const events = []
  const requests = []
  const checks = labels.map(check)
  const buttons = [{disabled: true}, {disabled: true}]
  const root = {querySelectorAll: selector => selector === '[data-mail-labels-apply]' ? buttons : selector === '[data-mail-labels-check]' ? checks : []}
  const context = vm.createContext({
    document: {getElementById: () => root},
    window: {templ: {dialog: {close: () => events.push('closed')}}},
    goferT: key => key,
    mailActionPayload: body => body,
    showGoferToast: toast => events.push(toast.title),
    fetch(url, request) {
      requests.push({url, body: JSON.parse(request.body)})
      events.push(url)
      const answer = answers.shift() || {updated: 1, messages: 1}
      if (answer === 'offline') return Promise.reject(new TypeError('Offline'))
      if (answer === 'refused') return Promise.resolve({ok: false, status: 502, text: async () => 'Not saved'})
      return Promise.resolve({ok: true, json: async () => answer})
    },
  })
  vm.runInContext(source.slice(start, end), context)
  const state = {
    targets: Array.from({length: targets}, (_, i) => ({id: String(i + 1), thread: true})),
    folderID: 'inbox', searchScope: {kind: 'all'},
    done: () => events.push('refreshed'),
    archive(request) {
      events.push('archived')
      state.archived = request
      return Promise.resolve()
    },
  }
  context._labelsDialog = state
  const tick = () => checks.forEach(each => context.cycleLabelOption(each))
  const apply = async (...args) => {
    context.applyLabelsDialog(...args)
    await new Promise(resolve => setImmediate(resolve))
  }
  return {context, state, events, requests, buttons, tick, apply}
}

test('both buttons are grey until a label changes', () => {
  const {buttons, tick} = setup()
  assert.deepEqual(buttons.map(button => button.disabled), [true, true])
  tick()
  assert.deepEqual(buttons.map(button => button.disabled), [false, false])
  tick()
  assert.deepEqual(buttons.map(button => button.disabled), [true, true])
})

test('it saves every label, then archives what the dialog was opened for', async () => {
  const {state, events, requests, tick, apply} = setup({targets: 201, labels: ['Travel', 'Work']})
  tick()
  await apply(true)
  const label = '/api/messages/label'
  assert.deepEqual(events, ['closed', label, label, label, label, 'archived'])
  assert.deepEqual(requests.map(request => request.body.targets.length), [200, 1, 200, 1])
  assert.equal(state.archived.targets.length, 201)
  assert.equal(state.archived.folderID, 'inbox')
  assert.deepEqual(state.archived.searchScope, {kind: 'all'})
})

test('Apply never archives', async () => {
  const {events, tick, apply} = setup()
  tick()
  await apply()
  assert.deepEqual(events, ['closed', '/api/messages/label', 'refreshed'])
})

test('a label that was not saved keeps the emails where they are', async () => {
  for (const answers of [['refused'], ['offline'], [{updated: 1, messages: 1, failed: 1}], [null, 'refused']]) {
    const {events, tick, apply} = setup({labels: ['Travel', 'Work'], answers})
    tick()
    await apply(true)
    assert.deepEqual(events.slice(3), ['js.mail.labels.some_failed', 'refreshed'])
  }
})

test('a label still on its way to the mail server does not hold back the archive', async () => {
  const {events, tick, apply} = setup({answers: [{updated: 1, messages: 1, failed: 0, remote_failed: 1}]})
  tick()
  await apply(true)
  assert.equal(events.at(-1), 'archived')
})

test('the page is refreshed when archiving could not start', async () => {
  const {state, events, tick, apply} = setup()
  state.archive = () => {}
  tick()
  await apply(true)
  assert.equal(events.at(-1), 'refreshed')
})
