const assert = require("node:assert/strict")
const fs = require("node:fs")
const vm = require("node:vm")

const app = fs.readFileSync("assets/js/app.js", "utf8")
const source = app.match(/function setComposeAccount\([\s\S]*?\n}/)[0]
for (const pane of [true, false]) {
  const fields = {}
  const prefix = pane ? "compose-pane-" : "compose-"
  const context = {
    CSS: { escape: value => value },
    syncComposeAccountItems() {},
    document: {
      querySelector() { return null },
      querySelectorAll() { return [{dataset: {accountId: "work", accountEmail: "alex@example.com"}}] },
      getElementById(id) { return fields[id] ||= {} },
    },
  }
  vm.runInNewContext(source, context)
  // The account was already open when another tab added the shared sender.
  context.setComposeAccount({id: prefix + "form"}, "work", "sales-id", "sales@example.com")
  assert.equal(fields[prefix + "identity-id"].value, "sales-id")
  assert.equal(fields[prefix + "shared-from"].value, "sales@example.com")
  assert.equal(fields[prefix + "from-display"].textContent, "sales@example.com")
  context.setComposeAccount({id: prefix + "form"}, "work", "", "")
  assert.equal(fields[prefix + "shared-from"].value, "")
}

const context = { URLSearchParams }
vm.runInNewContext(app.match(/function composeSourceURL\([\s\S]*?\n}/)[0], context)
assert.equal(context.composeSourceURL({
  dataset: {emailId: "42", accountId: "work", messageId: "<same@example.com>"},
}), "/api/compose/source?email_id=42")

for (const pane of [true, false]) {
  const prefix = pane ? "compose-pane-" : "compose-"
  const fields = {}
  const context = {
    document: { getElementById(id) { return fields[id] ||= {} } },
    deactivateComposeOneTimeFrom() {}, syncComposeAccountItems() {},
    _markComposeDirty() {}, applyDefaultComposeSignature() {},
  }
  vm.runInNewContext(app.match(/function selectComposeAccount\([\s\S]*?\n}/)[0], context)
  context.selectComposeAccount({dataset: {accountId: "work", accountEmail: "alex@example.com"}}, pane)
  assert.equal(fields[prefix + "from-changed"]?.value, "true")
}

// A change made while saving must remain dirty. Send waits for the server
// to assign a draft ID, even when the user clicks twice.
async function testDeferredSave(pane, reset = false) {
  const draft = {name: "draft_id", value: ""}
  const recipient = {name: "to", value: "lee@example.com"}
  const sender = {name: "identity_id", value: ""}
  const form = {
    id: pane ? "compose-pane-form" : "compose-form", dataset: {},
    querySelectorAll: () => [draft, recipient, sender],
    querySelector: key => key.includes("draft_id") ? draft : recipient,
  }
  let finish
  const sent = []
  const ctx = {
    document: {getElementById: () => form}, URLSearchParams,
    finalizeComposeRecipients: () => true, _composeHasDraftContent: () => true,
    validateComposeMessageSize: () => true, validateComposeOneTimeFrom: () => true,
    _setComposeDraftButtonState() {}, _composeSkipsField() {}, composeOneTimeFromError() {},
    _composeDraftButton() {}, scheduleComposeAutosave() {}, _composePendingUploads: () => 0,
    _syncComposeFormEditor() {}, showSendStatus() {}, goferT() {},
    _setComposeSending(f, value) { f.dataset.composeSending = String(value) },
    fetch(path, request) {
      if (path === "/compose/draft") return new Promise(resolve => {finish = resolve})
      sent.push(new URLSearchParams(request.body))
      return new Promise(() => {})
    },
  }
  for (const name of ["_markComposeDirty", "saveComposeDraft", "sendCompose"]) {
    vm.runInNewContext(app.match(new RegExp("function " + name + "\\([\\s\\S]*?\\n}"))[0], ctx)
  }
  if (pane) form.dataset.composeOutgoingStatus = "Scheduled"
  const saving = ctx.saveComposeDraft(pane, true)
  sender.value = "sales"
  ctx._markComposeDirty(form)
  const sends = [ctx.sendCompose(pane), ctx.sendCompose(pane)]
  assert.equal(sent.length, 0)
  if (reset) form._composeSession = 1
  finish({ok: true, json: () => ({draft_id: "persisted"})})
  await saving
  await Promise.all(sends)
  if (reset) {
    assert.equal(sent.length, 0)
    assert.equal(draft.value, "")
    return
  }
  assert.equal(form.dataset.composeDirty, "true")
  assert.equal(sent.length, 1)
  assert.equal(sent[0].get("identity_id"), "sales")
  assert.equal(sent[0].get("draft_id"), "persisted")
}
Promise.all([testDeferredSave(false), testDeferredSave(true), testDeferredSave(false, true)]).catch(error => {
  console.error(error)
  process.exitCode = 1
})
