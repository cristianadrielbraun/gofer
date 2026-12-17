const assert = require("node:assert/strict")
const fs = require("node:fs")
const path = require("node:path")
const vm = require("node:vm")
const app = fs.readFileSync(path.join(__dirname, "../assets/js/app.js"), "utf8")
const english = JSON.parse(fs.readFileSync(path.join(__dirname, "../internal/i18n/locales/en.json"), "utf8"))
assert.equal(english["mail.actions.labelarch"], "LabelArch")
assert.match(app, /action === "labelarch"/)

function extract(from, to) {
  const start = app.indexOf(from)
  const end = app.indexOf(to, start)
  assert(start >= 0 && end > start)
  return app.slice(start, end)
}

function fixture(result, options = {}) {
  const requests = []
  const toasts = []
  const readerEvents = []
  let readerID = "42"
  let labelCalls = 0
  let scope = { query: "original" }
  const row = { getAttribute: () => "Follow up" }
  const change = {
    closest: selector => selector === "[data-mail-label-option]" ? row : null,
    getAttribute: key => key === "data-initial" ? "none" : options.noop ? "none" : "all",
  }
  const dialog = {
    querySelectorAll: selector => selector === "[data-mail-labels-check]"
      ? options.two ? [change, change] : [change]
      : [],
    querySelector: () => null,
  }
  const context = vm.createContext({
    document: {
      querySelector: selector => selector === "[data-mail-view-email]"
        ? { dataset: { mailViewEmail: readerID } }
        : { getAttribute: () => "original-folder" },
      getElementById: () => dialog,
    },
    window: {
      GoferMailSearch: {
        rowData: () => null,
        payload: body => Object.assign({ search_scope: scope }, body),
      },
      templ: { dialog: { open() {}, close() {} } },
    },
    refreshAfterLabelMutation: id => readerEvents.push(["refresh", id]),
    archivedFromReader: id => readerEvents.push(["archive", id]),
    showMailActionSkippedToast() {},
    missingFolderFromResponse: () => null,
    showGoferToast: toast => toasts.push(toast),
    goferT: key => key,
    fetch(url, request) {
      requests.push([url, JSON.parse(request.body)])
      if (url === "/mail/labels-dialog") return Promise.resolve({ ok: true, text: async () => "" })
      if (url === "/api/messages/label") return Promise.resolve(options.httpError
        ? { ok: false, status: 502, text: async () => "Provider failed" }
        : { ok: true, json: async () => options.two ? result[labelCalls++] : result })
      assert.equal(url, "/api/messages/archive")
      return Promise.resolve({ ok: true, json: async () => ({ updated: options.alreadyArchived ? 0 : 1 }) })
    },
  })
  vm.runInContext(extract("var MAIL_BULK_CHUNK_SIZE", "function mailActionCurrentFolderID") +
    extract("var _labelsDialog", "function removeLabelMessage"), context)
  context.mailActionCurrentFolderID = () => "original-folder"
  return { context, dialog, requests, toasts, readerEvents, navigate: () => { scope = { query: "different" } },
    changeReader: () => { readerID = "99" } }
}

const settle = () => new Promise(resolve => setImmediate(resolve))

;(async function () {
  const applied = fixture({ messages: 1 })
  applied.context.openMessageLabels("42", true, "source-folder", true)
  await settle()
  assert.deepEqual(applied.requests[0], ["/mail/labels-dialog", {
    search_scope: { query: "original" },
    targets: [{ id: "42", thread: true, folder_id: "source-folder" }],
    folder_id: "original-folder",
  }])
  applied.navigate()
  applied.context.applyLabelsDialog()
  await settle()
  assert.deepEqual(applied.requests[1], ["/api/messages/label", {
    ...applied.requests[0][1], label: "Follow up",
  }])
  assert.deepEqual(applied.requests[2], ["/api/messages/archive", applied.requests[0][1]])
  assert.deepEqual(applied.readerEvents, [["archive", "42"]])

  const reopened = fixture({ messages: 1 })
  reopened.context.openMessageLabels("42", false, "source-folder", true)
  await settle()
  reopened.changeReader()
  reopened.context.applyLabelsDialog()
  await settle()
  assert.deepEqual(reopened.readerEvents, [], "an unrelated reader stays open")

  const already = fixture({ messages: 1 }, { alreadyArchived: true })
  already.context.openMessageLabels("42", false, "source-folder", true)
  await settle()
  already.context.applyLabelsDialog()
  await settle()
  assert.deepEqual(already.readerEvents, [["refresh", "42"]])
  assert.deepEqual(already.toasts, [], "an Archive no-op is a valid response")

  for (const [result, options] of [
    [{ messages: 1, remote_failed: 1 }, {}],
    [{ messages: 1, failed: 1 }, {}],
    [{ messages: 0 }, {}],
    [[{ messages: 0 }, { messages: 1 }], { two: true }],
    [{ messages: 1 }, { httpError: true }],
    [{ messages: 1 }, { noop: true }],
  ]) {
    const declined = fixture(result, options)
    declined.context.openMessageLabels("42", false, "source-folder", true)
    await settle()
    declined.context.applyLabelsDialog()
    await settle()
    assert.ok(declined.requests.every(([url]) => url !== "/api/messages/archive"))
  }

  const cancelled = fixture({ messages: 1 })
  cancelled.context.openMessageLabels("42", false, "source-folder", true)
  await settle()
  assert.deepEqual(cancelled.requests.map(([url]) => url), ["/mail/labels-dialog"])

  const ordinary = fixture({ messages: 1, remote_failed: 1 })
  ordinary.context.openMessageLabels("42", false, "source-folder")
  await settle()
  ordinary.context.applyLabelsDialog()
  await settle()
  assert.deepEqual(ordinary.requests.map(([url]) => url), ["/mail/labels-dialog", "/api/messages/label"])
  assert.equal(ordinary.toasts.length, 0)
  console.log("LabelArch checks passed.")
})().catch(error => { console.error(error); process.exit(1) })
