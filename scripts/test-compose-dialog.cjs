// Checks the compose window as a v2 dialog (app.js): where the cursor goes
// as it opens, when Esc asks to close it, and that Esc with a menu open in
// it closes only the menu.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => {
  const from = source.indexOf(start)
  assert.ok(from >= 0, `${start} is missing from app.js`)
  const to = source.indexOf(end, from)
  assert.ok(to > from, `${end} is missing after ${start}`)
  return source.slice(from, to)
}

async function main() {
  // Opening: the dialog picks its own first focus in a microtask and keeps
  // a cursor set inside it after that, so the compose code sets it then.
  {
    const steps = []
    const context = vm.createContext({
      Promise,
      document: {getElementById: id => ({id})},
      focusComposePrefill: (form, mode) => steps.push('cursor ' + mode),
    })
    context.window = {templ: {dialog: {open(id) {
      steps.push('open ' + id)
      queueMicrotask(() => steps.push('dialog picks its focus'))
    }}}}
    vm.runInContext(slice('function openComposeDialog(', 'function mailtoDecodedPath('), context)
    context.openComposeDialog('new')
    await Promise.resolve()
    await Promise.resolve()
    assert.deepEqual(steps, ['open compose-dialog', 'dialog picks its focus', 'cursor new'], 'the cursor is set once the dialog chose its focus')
  }

  // A last edit can come after the autosave. Send must still identify
  // the saved version this window saw, even when another tab saved later.
  {
    const draft = {name: 'draft_id', value: ''}
    const account = {name: 'account_id', value: 'primary'}
    const to = {name: 'to', value: 'alex@example.com'}
    const body = {name: 'body', value: 'Lunch?'}
    const form = {
      id: 'compose-form', isConnected: true, dataset: {},
      querySelectorAll: () => [account, draft, to, body],
      querySelector: selector => [account, draft, to, body].find(input => selector.includes(`name="${input.name}"`)),
    }
    let sent, scheduled
    const saves = []
    const context = vm.createContext({
      URLSearchParams, document: {getElementById: () => form},
      finalizeComposeRecipients: () => true, composeHasRecipients: () => true, _composeHasDraftContent: () => true,
      validateComposeMessageSize: () => true, _setComposeDraftButtonState() {},
      _composeSkipsField: () => false, composeOneTimeAddressError: () => '',
      _composePendingUploads: () => 0, validateComposeOneTimeFrom: () => true, readyComposeMacros: () => true,
      _syncComposeFormEditor() {}, showSendStatus() {}, goferT() {}, _setComposeSending() {},
      getGoferTimezone: () => 'UTC', closeComposeSchedulePopover() {},
      getComposeScheduleTimeInputs: () => ({hour: {value: '12'}, minute: {value: '00'}}),
      zonedDateTimeToDate: () => new Date(Date.now() + 3600000),
      fetch: async (url, options) => {
        if (url === '/compose/draft') saves.push(new URLSearchParams(options.body))
        if (url === '/compose/schedule') {
          scheduled = new URLSearchParams(options.body)
          return new Promise(() => {}) // Only inspect the request, not the dialog teardown.
        }
        if (url === '/compose') sent = new URLSearchParams(options.body)
        return {ok: true, json: async () => ({draft_id: 'friday', draft_version: 'first'})}
      },
    })
    vm.runInContext(slice('function handleComposeSendResult(', 'function saveActiveComposeDraft('), context)
    vm.runInContext(slice('function sendCompose(', 'function prepareComposeSchedule('), context)
    assert.equal(await context.saveComposeDraft(false, true), true)
    assert.equal(saves[0].has('draft_version'), false)
    body.value = 'Lunch at noon?'
    assert.equal(await context.saveComposeDraft(false, true), true)
    assert.equal(await context.saveComposeDraft(false, false), true)
    vm.runInContext(slice('function scheduleCompose(', 'function composeAddress('), context)
    context.scheduleCompose(false, {closest: () => ({querySelector: () => ({value: '2035-01-05'})})})
    assert.deepEqual([saves[1], saves[2], scheduled].map(p => p.get('draft_version')), ['first', 'first', 'first'])
    context.sendCompose(false)
    assert.equal(sent.get('draft_id'), 'friday')
    assert.equal(sent.get('draft_version'), 'first')
    assert.equal(sent.get('body'), 'Lunch at noon?')
  }

  // Esc asks to close the compose window only when it is open and on top
  // and nothing else took the key.
  {
    let composeOpen = true
    const compose = {id: 'compose-dialog', compareDocumentPosition: other => other.position}
    const others = []
    const context = vm.createContext({
      Node: {DOCUMENT_POSITION_FOLLOWING: 4},
      discardComposeDialog() {},
      document: {
        getElementById: id => (id === 'compose-dialog' ? compose : null),
        querySelectorAll: selector => (selector === '[data-slot="dialog-content"][data-open]' ? [compose, ...others] : []),
      },
    })
    context.window = {templ: {dialog: {isOpen: id => id === 'compose-dialog' && composeOpen}}, addEventListener() {}}
    vm.runInContext(slice('  function composeDialogOpen()', '  // After every other handler'), context)
    const asks = event => context.window.goferComposeEscapeAsks(Object.assign({key: 'Escape', defaultPrevented: false}, event))

    assert.equal(asks({}), true, 'Esc in the open compose window asks to close it')
    assert.equal(asks({key: 'Enter'}), false, 'other keys do not')
    assert.equal(asks({defaultPrevented: true}), false, 'a key already handled does not')
    assert.equal(asks({goferComposeMenuOpen: true}), false, 'Esc that closed a menu in it does not')
    others.push({position: 2})
    assert.equal(asks({}), true, 'a dialog opened before it is under it')
    others.push({position: 4})
    assert.equal(asks({}), false, 'a dialog opened over it takes Esc')
    others.length = 0
    composeOpen = false
    assert.equal(asks({}), false, 'a closed compose window does not ask')
  }

  // Esc with a menu open in the compose window closes the menu and marks the
  // key, so the window stays open.
  {
    const keydown = []
    const hidden = []
    const menu = {matches: () => false, hidePopover() { hidden.push('menu') }}
    const portal = {
      querySelector: selector => (selector.startsWith(':popover-open') ? menu : null),
      querySelectorAll: selector => (selector === ':popover-open' ? [menu] : []),
    }
    const compose = {parentElement: portal, hasAttribute: name => name === 'data-open'}
    const context = vm.createContext({
      window: {},
      document: {
        addEventListener(type, fn, capture) { if (type === 'keydown' && capture) keydown.push(fn) },
        getElementById: id => (id === 'compose-dialog' ? compose : null),
        querySelector: () => null,
        querySelectorAll: () => [],
      },
    })
    vm.runInContext(slice('function closeMenusIn(', '// Calendar drag and drop'), context)
    assert.equal(keydown.length, 1)
    const event = {key: 'Escape'}
    keydown[0](event)
    assert.deepEqual(hidden, ['menu'], 'the menu closes')
    assert.equal(event.goferComposeMenuOpen, true, 'and the key says a menu was open')

    portal.querySelector = () => null
    const plain = {key: 'Escape'}
    keydown[0](plain)
    assert.equal(plain.goferComposeMenuOpen, undefined, 'with no menu the key is left alone')
  }

  console.log('Compose dialog: cursor after opening, Esc asking to close and Esc closing a menu passed.')
}

main().catch(err => { console.error(err); process.exit(1) })
