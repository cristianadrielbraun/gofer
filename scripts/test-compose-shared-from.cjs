// Exercise the same new-message entry point as the sidebar, phone and C shortcut.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')
const app = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
function slice(start, end) {
  const from = app.indexOf(start), to = app.indexOf(end, from)
  assert.ok(from >= 0 && to > from, start)
  return app.slice(from, to)
}

const mailbox = 'support@example.com'
const personal = {accountId: 'home', accountEmail: 'alex@example.com'}
const shared = {accountId: 'work', identityId: 'support', identityMailbox: mailbox, identityEmail: mailbox, identityName: 'Support'}
const other = {...shared, accountId: 'home', identityId: 'other'}
const manual = {...shared, identityId: 'alias', identityMailbox: ''}
const senders = [personal, other, {accountId: 'work', accountEmail: 'robin@example.org'}, manual, shared]
const missing = senders.filter(sender => sender !== shared)
const without = missing.filter(sender => sender !== manual)
const noop = () => {}

function fixture({view = 'dialog', folder = 'orders', options = senders, initial = false, pane = options, phone = false} = {}) {
  const requests = [], signatures = [], errors = [], keys = []
  const list = {dataset: {folderId: 'inbox'}, _virtualMailList: {folderID: folder}}
  const link = {dataset: {mailDropAccount: 'work'}, closest: () => ({dataset: {sidebarSharedMailbox: 'Support@Example.com'}})}
  const ids = {'mail-list-scroll': list, 'mail-list': {}, 'mail-view': {}, 'cc-field': {classList: {contains: () => true}}}
  ids['bcc-field'] = ids['cc-field']
  function makeForm(prefix, choices) {
    const fields = {}, editor = {}
    for (const name of ['account_id', 'identity_id', 'shared_from', 'from_changed', 'compose_mode', 'draft_id', 'to']) {
      fields[name] = ids[prefix + name.replace('_', '-')] = {name, value: name === 'account_id' ? 'home' : ''}
    }
    const display = ids[prefix + 'from-display'] = {
      textContent: personal.accountEmail,
      get innerHTML() { return this.textContent }, set innerHTML(value) { this.textContent = value },
    }
    const form = ids[prefix + 'form'] = {
      id: prefix + 'form', isConnected: true, dataset: {}, fields, display, editor,
      items: choices.map(dataset => ({dataset: {...dataset}})),
      querySelector(selector) {
        const name = selector.match(/^(?:input)?\[name="(\w+)"\]$/)
        if (name) return fields[name[1]]
        if (selector === '[data-compose-editor]') return editor
        if (selector === '.compose-from-menu') return {replaceChildren(items) { form.items = items }}
        if (selector.includes('from-display')) return display
        if (selector.includes('[data-account-email]')) return form.items.find(item => item.dataset.accountEmail)
        return null
      },
      querySelectorAll(selector) {
        if (selector === 'input, textarea') return Object.values(fields)
        if (selector.includes('[data-compose-account-item]')) return form.items
        return []
      },
    }
    return form
  }
  const dialog = makeForm('compose-', initial ? options : [personal])
  if (!initial) ids['compose-account-data'] = {content: {querySelector: () => ({
    dataset: {composeDefaultAccount: 'home', composeDefaultEmail: personal.accountEmail},
    querySelector: () => ({cloneNode: () => options.map(dataset => ({dataset: {...dataset}})), firstElementChild: null}),
  })}}
  const items = selector => (selector.includes('scope="pane"') ? ids['compose-pane-form'] : dialog).items
  const document = {
    body: {}, getElementById: id => ids[id],
    addEventListener(type, fn) { if (type === 'keydown') keys.push(fn) },
    querySelector(selector) {
      if (selector.includes('[data-mail-drop-folder="orders"]')) return link
      if (selector.includes('[data-identity-id=')) return items(selector).find(({dataset: d}) =>
        d.identityId && selector.includes('[data-account-id="' + d.accountId + '"]') && selector.includes('[data-identity-id="' + d.identityId + '"]'))
      return null
    },
    querySelectorAll: selector => selector.includes('one-time-item') ? [] : items(selector),
  }
  const GoferSettings = {get: () => view}
  let open = false
  const context = vm.createContext({
    document, GoferSettings, window: {GoferSettings, matchMedia: () => ({matches: phone}), templ: {dialog: {isOpen: () => open, close: noop}}},
    CSS: {escape: String}, URLSearchParams, _composeSignatureCache: {}, _composeActive: false,
    composeDefaultFormat: () => 'html', _composeKnownFormat: String, _composeRootForForm: noop, _composePendingUploads: () => 0,
    _composeHasDraftContent: form => !!form.fields.to.value, _composeSkipsField: () => false, _syncComposeFormEditor: noop, _setComposeEditorValue: noop, _setComposeOriginal: noop, _composeOriginalFromState: () => null,
    _applyComposeFormat: noop, resetComposeDraftSave: noop, cleanupComposeStagedUploads: noop, deactivateComposeOneTimeFrom: noop,
    hideComposeLinkToolbar: noop, hideComposeTableToolbar: noop, syncComposeInlineImageInputs: noop, syncComposeRemoteImagesNotice: noop,
    renderComposeAttachments: noop, renderComposeRecipientFields: noop, readComposeAttachments: noop, readComposeInlineImages: noop,
    _setComposeDraftButtonState: noop, updateComposeSendState: noop, _updateComposeBtn: noop, _showComposeOptionalFields: noop,
    _markComposeDirty(form) { form.dataset.composeDirty = 'true' }, _setComposeSending: noop,
    finalizeComposeRecipients: () => true, composeHasRecipients: () => true, validateComposeMessageSize: () => true, validateComposeOneTimeFrom: () => true, readyComposeMacros: () => true, refreshComposeMacros() {},
    composeOneTimeAddressError: () => '', syncComposeOneTimeFrom: noop, syncComposeEditor: noop,
    mailListOnlyReaderOpen: () => false, composeOpeningHTML: () => '', focusComposePrefill: noop, applyComposeFullWidthInstant: noop,
    requestAnimationFrame: fn => fn(), openComposeDialog() { open = true }, composeDialogOpen: () => open,
    showSendStatus: (state, error) => errors.push(state === 'sending' ? state : error),
    existingComposeSignature: editor => editor.signature,
    _rememberComposeQuoteStart: noop,
    insertComposeSignatureWithPlacement(form, sig) {
      signatures.push(sig.id)
      form.editor.signature = {
        innerHTML: sig.id, getAttribute: name => name === 'data-gofer-signature' ? 'auto' : sig.id,
        remove() { delete form.editor.signature },
      }
    },
    fetch(url, init) {
      if (url === '/compose/pane') {
        makeForm('compose-pane-', pane)
        return Promise.resolve({text: () => ''})
      }
      requests.push(init ? [url, init.body] : url)
      if (url === '/compose/draft') return Promise.resolve({ok: true, json: () => ({draft_id: 'd', draft_version: 'v'})})
      if (init) return new Promise(noop)
      const id = new URL(url, 'https://example.com').searchParams.get('identity')
      return Promise.resolve({ok: true, json: () => ({default_signature: id ? {id} : null})})
    },
  })
  loadI18n(context)
  vm.runInContext([
    slice('function setupMailKeyboardShortcuts(', 'function currentMailListController('),
    slice('function handleComposePaste(', 'document.addEventListener("selectionchange"'),
    slice('function selectComposeAccount(', '// _composeEaseHeight runs'),
    slice('function composeOneTimeRow(', 'function _composeOneTimeForm('),
    slice('function resetComposeForm(', '// composeSignatureHTML gives'),
    slice('function autoComposeSignatureWasEdited(', 'function autoComposeSignatureSpacerHTML('),
    slice('function composeSignaturePlacement(', '// The compose window'),
    slice('function finishComposeSendSuccess(', 'function saveActiveComposeDraft('),
    slice('function sendCompose(', 'function prepareComposeSchedule('),
    slice('function scheduleCompose(', 'function composeAddress('),
    slice('function _composeValsFromDraft(', 'function _showComposeOptionalFields('),
    slice('function composeViewPreference(', 'function continueEditingDraft('),
    slice('function setComposeAccount(', '// composeQuoteAttribution'),
    slice('function writeComposePrefill(', '// openComposePrefill resolves'),
    slice('function handleReply(', 'function composeOpeningHTML('),
    slice('function openComposeInMain(', 'var MAIL_READ_ICON'),
    slice('function mailActionCurrentFolderID(', '// What Delete says'),
    slice('function _readComposeFormValues(', 'function collapseToDialog('),
  ].join('\n'), context)
  context.setupMailKeyboardShortcuts()
  function key(key = 'c', form) {
    const event = {key, ctrlKey: !!form, preventDefault: noop, target: {closest: s => s.startsWith('#compose-form') && form}}
    keys.forEach(fn => fn(event))
  }
  return {context, dialog, list, requests, signatures, errors, ids, key, close() { open = false }}
}

const tick = () => new Promise(resolve => setImmediate(resolve))
async function main() {
  for (const settings of [{}, {initial: true}, {view: 'pane'}, {view: 'full'}, {view: 'full', phone: true},
    {view: 'pane', options: missing, pane: senders}]) {
    const test = fixture(settings)
    if (settings.initial) test.key()
    else test.context.openNewCompose()
    await tick()
    const form = settings.view && !settings.phone ? test.ids['compose-pane-form'] : test.dialog
    assert.equal(form.display.textContent, 'Support <support@example.com>', 'Compose from the shared folder should use Support')
    assert.equal(form.fields.account_id.value, 'work')
    assert.equal(form.fields.identity_id.value, 'support')
    // It is where the message starts, not a reply's sender or a change of From.
    assert.equal(form.fields.shared_from.value + form.fields.from_changed.value, '')
    assert.equal(form.dataset.composeDirty, 'false')
    assert.deepEqual(test.requests, ['/api/accounts/work/signatures?mode=new&identity=support'])
    assert.deepEqual(test.signatures, ['support'])
    assert.equal(form.items.find(item => item.dataset.identityId === 'support').dataset.composeAccountSelected, 'true')
    test.context.selectComposeAccount(form.items[0], form !== test.dialog)
    test.context.refreshComposeAccountData()
    test.key()
    await tick()
    assert.equal(form.editor.signature, undefined, 'an unsigned account must not keep the shared signature')
    assert.equal(form.display.textContent, personal.accountEmail)
    assert.equal(form.fields.identity_id.value, '')
    assert.equal(form.fields.from_changed.value, 'account')
  }

  // Without an identity made for the mailbox, one the person added with its
  // address is used, as in a reply. The menu that opens decides, not an older one.
  for (const settings of [{options: missing}, {view: 'pane', options: missing}, {view: 'pane', options: [personal], pane: missing}]) {
    const test = fixture(settings)
    test.context.openNewCompose()
    await tick()
    const form = settings.view ? test.ids['compose-pane-form'] : test.dialog
    assert.equal(form.fields.account_id.value, 'work')
    assert.equal(form.fields.identity_id.value, 'alias', 'an identity with the mailbox address should be used')
  }

  // The identity made for the mailbox comes first, whatever its address is now.
  const renamed = fixture({options: [...missing, {...shared, identityEmail: 'help@example.com'}]})
  renamed.context.openNewCompose()
  assert.equal(renamed.dialog.fields.identity_id.value, 'support')

  // With neither, for example when that sender is turned off, the message
  // starts from the usual one and can be saved and sent right away. Another
  // account's identity for the same address is not this mailbox's.
  for (const settings of [{options: without}, {initial: true, options: without}, {view: 'pane', pane: without}]) {
    const test = fixture(settings)
    test.context.openNewCompose()
    await tick()
    const inPane = !!settings.view
    const form = inPane ? test.ids['compose-pane-form'] : test.dialog
    assert.equal(form.display.textContent, personal.accountEmail)
    assert.equal(form.fields.account_id.value, 'home')
    assert.equal(form.fields.identity_id.value, '')
    form.fields.to.value = 'sam@example.org'
    assert.equal(await test.context.saveComposeDraft(inPane, true), true)
    test.context.sendCompose(inPane)
    assert.deepEqual(test.errors, ['sending'])
    assert.deepEqual(test.requests.slice(-2).map(request => request[0]), ['/compose/draft', '/compose'])
    assert.equal(new URLSearchParams(test.requests.at(-1)[1]).get('account_id'), 'home')
  }

  for (const folder of ['inbox', 'personal']) {
    const test = fixture({initial: true})
    test.context.openNewCompose()
    test.list._virtualMailList.folderID = folder
    test.close()
    test.context.openNewCompose()
    assert.equal(test.dialog.display.textContent, personal.accountEmail)
    assert.equal(test.dialog.fields.identity_id.value, '')
  }
  const preferred = fixture({initial: true, folder: 'inbox', options: [{...personal, accountDefaultIdentity: 'preferred'},
    {accountId: 'home', identityId: 'preferred', identityEmail: 'alex.alias@example.com'}]})
  preferred.context.openNewCompose()
  assert.equal(preferred.dialog.fields.identity_id.value, 'preferred')

  const search = fixture()
  search.context.window.GoferMailSearch = {scope: () => ({kind: 'all'})}
  search.context.openNewCompose()
  assert.equal(search.dialog.display.textContent, personal.accountEmail)

  const edited = fixture()
  edited.context.openNewCompose()
  await tick()
  edited.dialog.editor.signature.innerHTML = 'Edited'
  edited.context.selectComposeAccount(edited.dialog.items[0], false)
  await tick()
  assert.equal(edited.dialog.editor.signature.innerHTML, 'Edited')

  const test = fixture()
  test.context.openNewCompose()
  test.context.selectComposeAccount(test.dialog.items[3], false)
  await tick()
  assert.deepEqual(test.signatures, ['alias'], 'a late shared signature must not replace a manual choice')
  const vals = test.context._readComposeFormValues(test.dialog)
  test.context._writeComposeFormValues(test.dialog, vals, 'compose-')
  assert.equal(test.dialog.fields.identity_id.value, 'alias')
  assert.equal(test.dialog.fields.from_changed.value, 'true', 'a change of From must survive a move between views')
  for (const mode of ['reply', 'reply-all', 'forward']) {
    test.context.writeComposePrefill(test.dialog, {account_id: 'home', identity_id: 'other'}, 'compose-', mode)
    assert.equal(test.dialog.fields.identity_id.value, 'other', mode)
  }
  const draft = test.context._composeValsFromDraft({draft_id: 'd', account_id: 'work', identity_id: 'alias'})
  test.context._writeComposeFormValues(test.dialog, draft, 'compose-')
  assert.equal(test.dialog.fields.identity_id.value, 'alias')
  console.log('Shared folder compose passed.')
}
main().catch(error => { console.error(error); process.exitCode = 1 })
