const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')

function slice(start, end) {
  const from = source.indexOf(start)
  const to = source.indexOf(end, from)
  assert.ok(from >= 0 && to > from, `Cannot find ${start}`)
  return source.slice(from, to)
}

function compose(format) {
  const body = { name: 'body', value: '' }
  const html = { name: 'html_body', value: '' }
  const subject = { name: 'subject', value: '' }
  const draft = { name: 'draft_id', value: '' }
  const editor = { text: '' }
  const form = {
    id: 'compose-form',
    isConnected: true,
    dataset: {},
    querySelector(selector) {
      return {
        '[data-compose-editor]': editor,
        'textarea[name="body"]': body,
        'textarea[name="html_body"]': html,
        '[name="body"]': body,
        '[name="subject"]': subject,
        'input[name="draft_id"]': draft,
      }[selector] || null
    },
    querySelectorAll(selector) {
      if (selector === 'input, textarea') return [body, html, subject, draft]
      if (selector.startsWith('input[name="to"]')) return selector.includes('textarea') ? [subject, body] : [subject]
      return []
    },
  }
  const pending = new Map()
  const requests = []
  const counts = { bodyReads: 0, serializations: 0, closed: 0 }
  const settings = {}
  let timerId = 0
  let inputHandler
  function readBody() {
    counts.bodyReads++
    return editor.text
  }
  function syncComposeEditor() {
    counts.serializations++
    body.value = editor.text
    html.value = format === 'html' ? '<p>' + editor.text + '</p>' : ''
  }
  const context = vm.createContext({
    window: { GoferSettings: { get: name => settings[name] } },
    GoferSettings: { get: name => settings[name] },
    document: {
      getElementById: id => id === form.id ? form : null,
      addEventListener: (type, handler) => { if (type === 'input') inputHandler = handler },
    },
    URLSearchParams,
    _composeFormFrom: () => form,
    composeWritesText: () => format !== 'html',
    _composePlainBody: readBody,
    _composeEditorText: readBody,
    syncComposeEditor,
    _syncComposeChecklist() {},
    syncComposeRemoteImagesNotice() {},
    _composeDraftButton: () => null,
    _setComposeDraftButtonState() {},
    _composePendingUploads: () => 0,
    finalizeComposeRecipients() {},
    COMPOSE_MESSAGE_MAX_BYTES: 35 * 1024 * 1024,
    readComposeAttachments: () => [],
    readComposeInlineImages: () => [],
    _composeSkipsField: () => false,
    composeOneTimeAddressError: () => '',
    chooseComposeDialogCloseAction: async () => 'keep',
    resetComposeForm() { counts.closed++ },
    _updateComposeBtn() {},
    setTimeout(fn, delay) {
      assert.equal(delay, 5000)
      const id = ++timerId
      pending.set(id, fn)
      return id
    },
    clearTimeout: id => pending.delete(id),
    fetch(url, options) {
      assert.equal(url, '/compose/draft')
      assert.equal(options.method, 'POST')
      return new Promise(resolve => {
        requests.push({
          params: Object.fromEntries(new URLSearchParams(options.body)),
          finish() { resolve({ ok: true, json: async () => ({ draft_id: 'draft-1' }) }) },
        })
      })
    },
  })
  vm.runInContext([
    slice('function composeChanged(', 'function _setComposeEditorValue('),
    slice('function _composeHasDraftContent(', 'function _composeSendButton('),
    slice('function saveComposeDraft(', 'function saveActiveComposeDraft('),
    slice('function discardComposeDialog(', 'document.addEventListener('),
    slice('function estimateComposeEncodedSize(', 'function validateComposeUploadFile('),
    slice('document.addEventListener("input", function (event) {\n  var form = event.target', 'window.addEventListener("beforeunload"'),
  ].join('\n'), context)
  return {
    form, counts, pending, requests, settings,
    editBody(text) { editor.text = text; context.composeChanged(editor) },
    editSubject(text) {
      subject.value = text
      inputHandler({ target: { closest: () => form, matches: () => false } })
    },
    elapse() {
      for (const [id, fn] of [...pending]) {
        pending.delete(id)
        fn()
      }
    },
    save: () => context.saveComposeDraft(false, false),
    keepAndClose: () => context.discardComposeDialog(),
    replaceDraft() {
      context.resetComposeDraftSave(form)
      draft.value = 'draft-2'
      form.dataset.composeDirty = 'false'
    },
    draftId: () => draft.value,
  }
}

async function main() {
  for (const format of ['html', 'plain', 'markdown']) {
    const c = compose(format)
    for (let i = 1; i <= 35; i++) c.editBody('x'.repeat(i))
    c.editSubject('Hello')
    assert.deepEqual(c.counts, { bodyReads: 0, serializations: 0, closed: 0 }, format + ' typing defers reading or serializing the body')
    assert.equal(c.pending.size, 1)
    assert.equal(c.requests.length, 0)
    c.elapse()
    assert.equal(c.counts.serializations, 1)
    assert.equal(c.requests.length, 1)
    assert.equal(c.requests[0].params.body, 'x'.repeat(35))
    assert.equal(c.requests[0].params.subject, 'Hello')
    assert.equal(c.requests[0].params.html_body, format === 'html' ? '<p>' + 'x'.repeat(35) + '</p>' : '')
    c.requests[0].finish()
  }

  const c = compose('html')
  c.editBody('x'.repeat(35))
  c.editBody('short')
  c.elapse()
  assert.equal(c.requests.length, 0, 'a deletion below the threshold prevents a pending autosave')
  c.editBody('x'.repeat(35))
  c.elapse()
  c.editBody('y'.repeat(35))
  c.elapse()
  assert.equal(c.requests.length, 1, 'another save waits for the in-flight save')
  c.requests[0].finish()
  await new Promise(setImmediate)
  assert.equal(c.form.dataset.composeDirty, 'true', 'a completed save cannot clear newer edits')
  assert.equal(c.requests.length, 2)
  assert.equal(c.requests[1].params.draft_id, 'draft-1')
  assert.equal(c.requests[1].params.body, 'y'.repeat(35))
  c.requests[1].finish()
  await new Promise(setImmediate)
  assert.equal(c.form.dataset.composeDirty, 'false')

  const manual = compose('plain')
  manual.settings.compose_autosave_enabled = 'false'
  manual.editBody('short')
  assert.equal(manual.pending.size, 0)
  const saved = manual.save()
  assert.equal(manual.requests[0].params.body, 'short', 'manual save includes the latest body without waiting')
  manual.requests[0].finish()
  assert.equal(await saved, true)

  const again = compose('plain')
  again.settings.compose_autosave_enabled = 'false'
  again.editBody('first')
  again.save()
  again.editBody('first second')
  const second = again.save()
  again.editBody('first second third')
  assert.equal(again.requests.length, 1, 'a second manual save waits for the running one')
  again.requests[0].finish()
  await new Promise(setImmediate)
  assert.equal(again.requests.length, 2, 'typing on does not drop the waiting manual save')
  assert.equal(again.requests[1].params.draft_id, 'draft-1', 'the waiting save updates the same draft')
  assert.equal(again.requests[1].params.body, 'first second third', 'the waiting save has the latest text')
  again.requests[1].finish()
  assert.equal(await second, true)
  assert.equal(again.form.dataset.composeDirty, 'false')

  for (const typing of [false, true]) {
    const kept = compose('plain')
    kept.editBody('first')
    kept.keepAndClose()
    await new Promise(setImmediate)
    if (typing) kept.editBody('first second')
    kept.requests[0].finish()
    await new Promise(setImmediate)
    assert.equal(kept.counts.closed, typing ? 0 : 1, 'keeping the draft closes the window only once all its text is saved')
  }

  const moved = compose('plain')
  moved.editBody('an old draft')
  moved.save()
  const dropped = moved.save()
  moved.replaceDraft()
  moved.editBody('a new draft')
  moved.requests[0].finish()
  assert.equal(await dropped, false, 'a waiting save is dropped when the window holds another message')
  assert.equal(moved.requests.length, 1)

  const replaced = compose('html')
  replaced.editBody('x'.repeat(35))
  replaced.elapse()
  replaced.replaceDraft()
  replaced.editBody('a new draft')
  replaced.requests[0].finish()
  await new Promise(setImmediate)
  assert.equal(replaced.draftId(), 'draft-2', 'a response cannot replace the currently open draft ID')
  assert.equal(replaced.form.dataset.composeDirty, 'true', 'a response cannot clear edits to a different draft')
}

main().catch(error => { console.error(error); process.exitCode = 1 })
