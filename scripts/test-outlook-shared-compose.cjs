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
    _markComposeDirty() {}, applyDefaultComposeSignature() {}, clearSharedComposeFrom() {},
  }
  vm.runInNewContext(app.match(/function selectComposeAccount\([\s\S]*?\n}/)[0], context)
  context.selectComposeAccount({dataset: {accountId: "work", accountEmail: "alex@example.com"}}, pane)
  assert.equal(fields[prefix + "from-changed"]?.value, "account")
}

// A change made while saving must remain dirty. Send waits for the server
// to assign a draft ID, even when the user clicks twice. A From chosen while
// saving goes out with the message.
async function testDeferredSave(pane, reset = false, fail = false) {
  const draft = {name: "draft_id", value: ""}
  const recipient = {name: "to", value: "lee@example.com"}
  const sender = {name: "identity_id", value: ""}
  const changed = {name: "from_changed", value: ""}
  const form = {
    id: pane ? "compose-pane-form" : "compose-form", isConnected: true, dataset: {},
    querySelectorAll: () => [draft, recipient, sender, changed],
    querySelector: key => key.includes("missing-from") ? null : [draft, recipient, sender, changed].find(input => key.includes('name="' + input.name + '"')),
  }
  let finish
  const sent = []
  const ctx = {
    document: {getElementById: () => form}, URLSearchParams,
    finalizeComposeRecipients: () => true, _composeHasDraftContent: () => true,
    validateComposeMessageSize: () => true, validateComposeOneTimeFrom: () => true, readyComposeMacros: () => true,
    _setComposeDraftButtonState() {}, _composeSkipsField() {}, composeOneTimeAddressError() {},
    _composeDraftButton() {}, scheduleComposeAutosave() {}, _composePendingUploads: () => 0,
    composeHasRecipients: () => true, clearTimeout() {},
    _syncComposeFormEditor() {}, showSendStatus() {}, goferT() {},
    _setComposeSending(f, value) { f.dataset.composeSending = String(value) },
    missingFolderFromResponse() {},
    fetch(path, request) {
      if (path === "/compose/draft") return new Promise(resolve => {finish = resolve})
      sent.push(new URLSearchParams(request.body))
      return new Promise(() => {})
    },
  }
  for (const name of ["_markComposeDirty", "cancelComposeAutosave", "resetComposeDraftSave", "saveComposeDraft", "sendCompose"]) {
    vm.runInNewContext(app.match(new RegExp("function " + name + "\\([\\s\\S]*?\\n}"))[0], ctx)
  }
  if (pane) form.dataset.composeOutgoingStatus = "Scheduled"
  const saving = ctx.saveComposeDraft(pane, true)
  sender.value = "sales"
  if (!fail) changed.value = "true"
  ctx._markComposeDirty(form)
  const sends = [ctx.sendCompose(pane), ctx.sendCompose(pane)]
  assert.equal(sent.length, 0)
  if (reset) ctx.resetComposeDraftSave(form)
  if (fail) finish({ok: false, json: () => Promise.resolve({error: "Couldn't save the draft."})})
  else finish({ok: true, json: () => ({draft_id: "persisted", draft_version: "saved"})})
  await saving
  await Promise.all(sends)
  if (fail) {
    // A failed save doesn't swallow the click: Send still goes ahead, once.
    assert.equal(sent.length, 1)
    return
  }
  if (reset) {
    assert.equal(sent.length, 0)
    assert.equal(draft.value, "")
    return
  }
  assert.equal(form.dataset.composeDirty, "true")
  assert.equal(sent.length, 1)
  assert.equal(sent[0].get("identity_id"), "sales")
  assert.equal(sent[0].get("from_changed"), "true")
  assert.equal(sent[0].get("draft_id"), "persisted")
  assert.equal(sent[0].get("draft_version"), "saved")
}
// While the form says its shared From is no longer offered, an autosave
// doesn't ask the server, which would refuse it with a pop-up each time. A
// manual save still does.
async function testMissingFromAutosave() {
  const warning = {classList: {contains: name => name !== "hidden"}}
  const form = {
    id: "compose-form", isConnected: true, dataset: {},
    querySelectorAll: () => [{name: "to", value: "lee@example.com"}],
    querySelector: key => key === "[data-compose-missing-from]" ? warning : null,
  }
  const requests = []
  const ctx = {
    document: {getElementById: () => form}, URLSearchParams,
    finalizeComposeRecipients: () => true, _composeHasDraftContent: () => true,
    validateComposeMessageSize: () => true, _setComposeDraftButtonState() {},
    _composeSkipsField() {}, composeOneTimeAddressError() {}, showSendStatus() {}, goferT() {},
    missingFolderFromResponse() {},
    fetch(path) {
      requests.push(path)
      return Promise.resolve({ok: false, json: () => Promise.resolve({error: "That From address is unavailable."})})
    },
  }
  vm.runInNewContext(app.match(/function saveComposeDraft\([\s\S]*?\n}/)[0], ctx)
  assert.equal(await ctx.saveComposeDraft(false, true), false)
  assert.equal(requests.length, 0)
  assert.equal(await ctx.saveComposeDraft(false, false), false)
  assert.equal(requests.length, 1)
}

// Once a save has moved the draft to the chosen From's mailbox, later saves
// don't ask to move it again, and name the version it has there.
async function testFromChangedClears() {
  const changed = {name: "from_changed", value: "true"}
  const draft = {name: "draft_id", value: "<d@example.com>"}
  const form = {
    id: "compose-form", isConnected: true, dataset: {draftVersion: "opened"},
    querySelectorAll: () => [{name: "to", value: "lee@example.com"}, changed, draft],
    querySelector: key => [changed, draft].find(input => key.includes('name="' + input.name + '"')),
  }
  const ctx = {
    document: {getElementById: () => form}, URLSearchParams,
    finalizeComposeRecipients: () => true, _composeHasDraftContent: () => true,
    validateComposeMessageSize: () => true, _setComposeDraftButtonState() {},
    _composeSkipsField() {}, composeOneTimeAddressError() {}, showSendStatus() {}, goferT() {},
    fetch: () => Promise.resolve({ok: true, json: () => ({draft_id: "<d@example.com>", draft_version: "moved"})}),
  }
  vm.runInNewContext(app.match(/function saveComposeDraft\([\s\S]*?\n}/)[0], ctx)
  assert.equal(await ctx.saveComposeDraft(false, true), true)
  assert.equal(changed.value, "")
  assert.equal(form.dataset.draftVersion, "moved")
}

// Translated errors must not turn a blank custom address into a personal send.
async function testUncommittedSender(pane) {
  const changed = {name: "from_changed", value: "true"}
  const inputs = [changed, {name: "one_time_from", value: "1"}, {name: "account_id", value: "work"}]
  const form = {
    id: pane ? "compose-pane-form" : "compose-form", isConnected: true, dataset: {composeDirty: "true"},
    querySelectorAll: () => inputs,
    querySelector: key => inputs.find(input => key.includes('name="' + input.name + '"')),
  }
  let requests = 0
  let asked = 0
  const notes = []
  const states = []
  const ctx = {
    document: {getElementById: () => form}, URLSearchParams,
    finalizeComposeRecipients: () => true, _composeHasDraftContent: () => true,
    validateComposeMessageSize: () => true, _setComposeDraftButtonState(f, state) { states.push(state) },
    _composeSkipsField: () => false, composeOneTimeAddressError: () => "Adresse eingeben",
    validateComposeOneTimeFrom: () => { asked++; return false }, _composePendingUploads: () => 0,
    _renderComposeOneTimeNote: (f, show, text) => { notes.push(text) }, goferT: key => key,
    fetch() { requests++; throw new Error("unexpected request") },
  }
  for (const name of ["saveComposeDraft", "sendCompose", "scheduleCompose"]) {
    vm.runInNewContext(app.match(new RegExp("function " + name + "\\([\\s\\S]*?\\n}"))[0], ctx)
  }
  // An autosave says in the form that it waits for the address, and only a
  // manual save says so in a pop-up.
  assert.equal(await ctx.saveComposeDraft(pane, true), false)
  assert.deepEqual(notes, ["js.compose.from.not_saved"])
  assert.equal(asked, 0)
  assert.deepEqual(states, [])
  assert.equal(await ctx.saveComposeDraft(pane, false), false)
  assert.equal(asked, 1)
  assert.deepEqual(states, ["failed"])
  assert.equal(requests, 0)
  const {sendCompose, scheduleCompose} = ctx
  ctx.sendCompose = ctx.scheduleCompose = () => { throw new Error("retried after failed sender change") }
  for (const choice of ["true", "account"]) {
    changed.value = choice
    form._composeDraftSave = Promise.resolve(false)
    await Promise.all([sendCompose(pane), scheduleCompose(pane)])
  }
}

Promise.all([testUncommittedSender(false), testUncommittedSender(true), testFromChangedClears(), testDeferredSave(false), testDeferredSave(true), testDeferredSave(false, true), testDeferredSave(true, false, true), testMissingFromAutosave()]).catch(error => {
  console.error(error)
  process.exitCode = 1
})
