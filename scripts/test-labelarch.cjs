const assert = require("node:assert/strict")
const fs = require("node:fs")
const path = require("node:path")
const vm = require("node:vm")
const app = fs.readFileSync(path.join(__dirname, "../assets/js/app.js"), "utf8")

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
  const refreshes = []
  const selection = new Set(["42"])
  let sidebarUpdates = 0
  let tagUpdates = 0
  let resolveReader
  const frame = id => ({
    dataset: { mailViewEmail: id },
    querySelector: () => null,
    querySelectorAll: () => [{
      dataset: { mailViewLabels: "toolbar" },
      replaceWith: labels => readerEvents.push(["patch", id, labels]),
    }],
  })
  let readerFrame = frame("42")
  let labelCalls = 0
  let archiveCalls = 0
  let scope = { query: "original" }
  let blocked = false
  const rows = ["42", "99", "100"].map((id, index) => {
    const link = { id }
    return {
      dataset: { emailId: id, position: String(index), hasThread: String(!!options.thread) },
      style: {}, querySelector: () => link,
    }
  })
  const pickedRow = id => rows.find(row => row.dataset.emailId === id)
  const list = {
    folderID: "original-folder",
    selectedEmailId: "42",
    windowStart: 0,
    get effectiveCount() { return rows.length },
    get totalCount() { return rows.length },
    get indexById() { return new Map(rows.map((row, index) => [row.dataset.emailId, index])) },
    get cache() { return new Map(rows.map((row, index) => [index, row])) },
    withFilterParams: url => url + "?" + scope.query,
    async refreshCurrentFolder(opts) {
      refreshes.push([opts.afterRemoval, opts.noAnimation])
      if (options.removeRow && pickedRow("42")) rows.splice(rows.indexOf(pickedRow("42")), 1)
      if (options.pagination && this.selectedEmailId === "42") this.selectedEmailId = null
    },
  }
  const closeListeners = []
  const labelsPopup = {
    closest: () => null,
    addEventListener: (event, callback) => closeListeners.push(callback),
  }
  const row = { getAttribute: () => "Follow up", hasAttribute: () => !!options.createdLabel }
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
  const document = {
    body: {},
    querySelector: selector => selector === "[data-mail-view-email]" ? readerFrame
      : selector.includes("data-email-id") ? pickedRow("42") : { getAttribute: () => "original-folder" },
    getElementById: id => id === "mail-labels-dialog" && !dialogOpen ? (closing ? labelsPopup : null) : dialog,
  }
  let dialogOpen = true
  let closing = false
  document.activeElement = document.body
  function clearActiveMailSelection() {
    list.selectedEmailId = null
    readerFrame = null
  }
  const context = vm.createContext({
    document,
    window: {
      GoferMailSearch: {
        rowData: () => null,
        payload: body => Object.assign({ search_scope: scope }, body),
      },
      templ: { dialog: { open() { dialogOpen = true }, close() { dialogOpen = false; closing = !!options.closing } } },
    },
    DOMParser: class {
      parseFromString(html) {
        return { querySelector: () => ({ querySelector: () => html }) }
      }
    },
    mailViewRequestURL: id => "/email/" + id,
    refreshAfterLabelMutation: id => readerEvents.push(["labels", id]),
    selectedMailIds: selection,
    selectedMailThreads: new Map(),
    lastSelectedMailId: null,
    mailSelectAllMatching: null,
    syncMailSelectionControls() {},
    clearMailSelection: () => selection.clear(),
    currentMailListController: () => list,
    mailRemovalBlocked: () => blocked,
    refreshSidebarUnread: () => { sidebarUpdates++ },
    refreshMailSidebarBody: preserveScroll => { assert.equal(preserveScroll, true); tagUpdates++ },
    mailRowAccountID: id => options.accounts?.[id] || "account",
    cssEscape: id => id,
    sortedRenderedMailRows: () => rows,
    mailRowById: pickedRow,
    selectedMailIdForKeyboard: () => selection.values().next().value,
    clearKeyboardMailSelection() {
      selection.clear()
      clearActiveMailSelection()
    },
    selectKeyboardMailRow(row) {
      if (!row) return
      selection.add(row.dataset.emailId)
      document.activeElement = row.querySelector(":scope > a")
    },
    clearActiveMailSelection,
    setMailViewEmpty() { readerFrame = null },
    requestAnimationFrame() {},
    showMailActionSkippedToast(action, totals) {
      if (totals.missingFolder) toasts.push({ title: "missing folder", count: totals.no_archive })
    },
    missingFolderFromResponse: response => response.missing || null,
    showGoferToast: toast => toasts.push(toast),
    goferT: key => key,
    fetch(url, request) {
      if (url === "/email/42") {
        requests.push([url])
        const response = { ok: true, text: async () => "Follow up" }
        return options.delayedReader ? new Promise(resolve => { resolveReader = () => resolve(response) }) : Promise.resolve(response)
      }
      requests.push([url, JSON.parse(request.body)])
      if (url === "/mail/labels-dialog") return Promise.resolve({ ok: true, text: async () => "" })
      if (url === "/api/messages/label") return Promise.resolve(options.httpError
        ? { ok: false, status: 502, text: async () => "Provider failed" }
        : { ok: true, json: async () => options.two ? result[labelCalls++] : result })
      assert.equal(url, "/api/messages/archive")
      if (options.syncRemoval) rows.splice(rows.indexOf(pickedRow("42")), 1)
      const archived = options.archives ? options.archives[archiveCalls++] : { updated: options.alreadyArchived ? 0 : 1 }
      if (archived === "offline") return Promise.reject(new TypeError("offline"))
      if (archived === "httpError") return Promise.resolve({ ok: false })
      return Promise.resolve({ ok: !archived.httpError, missing: archived.no_archive ? {} : null, json: async () => archived })
    },
  })
  vm.runInContext(extract("var MAIL_BULK_CHUNK_SIZE", "    function applyOptimisticRemove") +
    extract("function mailActionPayload(", "function mailActionCurrentFolderID") +
    extract("function mailSelectAllKey(", "    // selectAllMatchingMail") +
    extract("function clearOptimisticRemove(", "    function pendingMailRemoval(") +
    extract("function beginMailRemovalSelection(", "    // anchor is where") +
    extract("function openLabelArchDialog(", "    // The account a list row belongs to") +
    extract("var _labelsDialog", "function removeLabelMessage"), context)
  context.mailActionCurrentFolderID = () => "original-folder"
  context.window.openLabelArchDialog = context.openLabelArchDialog
  return { context, requests, toasts, readerEvents, refreshes, selection, document,
    reader: () => readerFrame?.dataset.mailViewEmail,
    finishClose: () => { closing = false; closeListeners.splice(0).forEach(fn => fn()) },
    closeReader: () => { readerFrame = null; list.selectedEmailId = null },
    blockRemoval: () => { blocked = true },
    sidebarUpdates: () => [sidebarUpdates, tagUpdates],
    finishReader: () => resolveReader(),
    navigate: () => { scope = { query: "different" } },
    changeReader: () => {
      readerFrame = frame("99")
      list.selectedEmailId = "99"
    },
  }
}

const settle = () => new Promise(resolve => setImmediate(resolve))

;(async function () {
  const applied = fixture({ messages: 1 }, { removeRow: true, closing: true })
  applied.context.openMessageLabels("42", true, "source-folder", true)
  await settle()
  assert.deepEqual(applied.requests[0], ["/mail/labels-dialog", {
    search_scope: { query: "original" },
    targets: [{ id: "42", thread: true, folder_id: "source-folder" }],
    folder_id: "original-folder",
  }])
  applied.context.applyLabelsDialog()
  await settle()
  assert.deepEqual(applied.requests[1], ["/api/messages/label", {
    ...applied.requests[0][1], label: "Follow up",
  }])
  assert.deepEqual(applied.requests[2], ["/api/messages/archive", applied.requests[0][1]])
  assert.deepEqual(applied.refreshes, [[true, false]], "one animated refresh keeps the list in place")
  assert.deepEqual(applied.sidebarUpdates(), [1, 0])
  assert.equal(applied.reader(), "42", "the open dialog gets to restore focus first")
  applied.finishClose()
  assert.equal(applied.reader(), undefined)
  assert.deepEqual([...applied.selection], ["99"])
  assert.equal(applied.document.activeElement.id, "99", "the adjacent row receives focus")

  const created = fixture({ messages: 1 }, { createdLabel: true })
  created.context.openMessageLabels("42", false, "source-folder", true)
  await settle()
  created.context.applyLabelsDialog()
  await settle()
  assert.deepEqual(created.sidebarUpdates(), [1, 1])

  const navigated = fixture({ messages: 1 })
  navigated.context.openMessageLabels("42", true, "source-folder", true)
  await settle()
  navigated.navigate()
  navigated.context.applyLabelsDialog()
  await settle()
  assert.deepEqual(navigated.requests[2], ["/api/messages/archive", navigated.requests[0][1]])
  assert.deepEqual(navigated.refreshes, [], "another search should not move or refresh")
  assert.deepEqual(navigated.readerEvents, [])

  const reopened = fixture({ messages: 1 }, { removeRow: true })
  reopened.context.openMessageLabels("42", false, "source-folder", true)
  await settle()
  reopened.changeReader()
  reopened.context.applyLabelsDialog()
  await settle()
  assert.equal(reopened.reader(), "99", "an unrelated reader stays open")
  assert.deepEqual([...reopened.selection], [], "the removed row is no longer selected")
  assert.deepEqual(reopened.refreshes, [[true, false]])

  const noReader = fixture({ messages: 1 }, { removeRow: true })
  noReader.closeReader()
  noReader.context.openLabelArchDialog([{ id: "42", thread: true }], true)
  await settle()
  noReader.context.applyLabelsDialog()
  await settle()
  assert.deepEqual([...noReader.selection], ["99"], "the list advances with no reader")
  assert.equal(noReader.document.activeElement.id, "99")

  const concurrent = fixture({ messages: 1 })
  concurrent.context.openMessageLabels("42", false, "source-folder", true)
  await settle()
  concurrent.blockRemoval()
  concurrent.context.applyLabelsDialog()
  await settle()
  assert.ok(concurrent.requests.every(([url]) => url !== "/api/messages/archive"))
  assert.ok(concurrent.toasts.some(toast => toast.title === "js.mail.archive.failed"))

  const bulk = fixture({ messages: 2 }, {
    accounts: { "42": "personal", "99": "work" },
    archives: [{ updated: 1, no_archive: 1 }],
  })
  bulk.selection.add("99")
  bulk.context.openLabelArchDialog([{ id: "42", thread: true }, { id: "99", thread: true }], true)
  await settle()
  bulk.context.applyLabelsDialog()
  await settle()
  assert.deepEqual(bulk.refreshes, [[true, false]])
  assert.deepEqual(bulk.toasts, [{ title: "missing folder", count: 1 }])
  assert.equal(bulk.reader(), "42", "a matched reader stays open when its row remains")
  assert.deepEqual(bulk.readerEvents, [["patch", "42", "Follow up"]])
  assert.deepEqual(bulk.sidebarUpdates(), [1, 1])

  const staleReader = fixture({ messages: 1 }, { delayedReader: true })
  staleReader.context.openMessageLabels("42", false, "source-folder", true)
  await settle()
  staleReader.context.applyLabelsDialog()
  await settle()
  assert.deepEqual(staleReader.requests.at(-1), ["/email/42"])
  staleReader.changeReader()
  staleReader.finishReader()
  await settle()
  assert.equal(staleReader.reader(), "99")
  assert.deepEqual(staleReader.readerEvents, [])

  const paged = fixture({ messages: 2 }, { removeRow: true, pagination: true })
  paged.selection.add("99")
  paged.context.openLabelArchDialog([{ id: "42", thread: true }, { id: "99", thread: true }], true)
  await settle()
  paged.context.applyLabelsDialog()
  await settle()
  assert.equal(paged.reader(), undefined, "a removed reader closes even when pagination clears its ID")

  for (const removal of [{}, { removeRow: true }, { syncRemoval: true }]) {
    const changed = fixture({ messages: 2 }, removal)
    changed.selection.add("99")
    changed.context.openLabelArchDialog([{ id: "42", thread: true }, { id: "99", thread: true }], true)
    await settle()
    changed.selection.delete("99")
    changed.selection.add("100")
    changed.context.applyLabelsDialog()
    await settle()
    assert.deepEqual([...changed.selection], removal.removeRow || removal.syncRemoval ? ["100"] : ["42", "100"])
  }

  for (const failure of ["offline", "httpError", {}, { httpError: true, no_archive: 1 }, { no_archive: 1 }]) {
    const partial = fixture({ messages: 1 }, { archives: [{ updated: 1 }, failure] })
    const targets = Array.from({ length: 201 }, (_, index) => ({ id: String(index + 42), thread: true }))
    partial.context.openLabelArchDialog(targets, true)
    await settle()
    partial.context.applyLabelsDialog()
    await settle()
    assert.deepEqual(partial.refreshes, [[true, false]], "an earlier saved chunk is reflected in place")
    assert.ok(partial.toasts.some(toast => toast.title === "js.mail.archive.failed"), "a failed archive chunk is reported")
    if (failure.no_archive) assert.ok(partial.toasts.some(toast => toast.title === "missing folder"))
  }

  const already = fixture({ messages: 1 }, { alreadyArchived: true })
  already.context.openMessageLabels("42", false, "source-folder", true)
  await settle()
  already.context.applyLabelsDialog()
  await settle()
  assert.deepEqual(already.readerEvents, [["patch", "42", "Follow up"]])
  assert.deepEqual(already.refreshes, [[true, true]])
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
    if (options.noop) {
      assert.deepEqual(declined.refreshes, [])
      assert.deepEqual(declined.readerEvents, [])
    }
  }

  const cancelled = fixture({ messages: 1 })
  cancelled.context.openMessageLabels("42", false, "source-folder", true)
  await settle()
  assert.deepEqual(cancelled.requests.map(([url]) => url), ["/mail/labels-dialog"])
  assert.deepEqual(cancelled.refreshes, [])

  const ordinary = fixture({ messages: 1, remote_failed: 1 })
  ordinary.context.openMessageLabels("42", false, "source-folder")
  await settle()
  ordinary.context.applyLabelsDialog()
  await settle()
  assert.deepEqual(ordinary.requests.map(([url]) => url), ["/mail/labels-dialog", "/api/messages/label"])
  assert.equal(ordinary.toasts.length, 0)
  assert.deepEqual(ordinary.readerEvents, [["labels", "42"]])
  console.log("LabelArch checks passed.")
})().catch(error => { console.error(error); process.exit(1) })
