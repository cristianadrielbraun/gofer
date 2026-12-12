document.addEventListener("DOMContentLoaded", function () {
  setupSettingsHistory()
  setupSettingsSidebar()
  setupModePickers()
  setupAccountColorPickers()
  setupAccountOrder()
  setupMailRuleForm()
  setupAccountSignaturesDialog(document)
  setupEmailLinkHandler()
})

function accountTestDialog(event) {
  var trigger = (event.detail && event.detail.elt) || event.currentTarget || event.target
  var dialogID = trigger && trigger.getAttribute && trigger.getAttribute("data-account-test-dialog")
  return dialogID ? document.getElementById(dialogID) : null
}

// setAccountTestService shows a service's state on its card. A warning, for a
// connection that works with a problem, goes in its own box under the card.
function setAccountTestService(section, state, status, detail, warning) {
  if (!section) return

  section.dataset.state = state
  var warningBox = section.nextElementSibling
  if (warningBox && warningBox.hasAttribute("data-account-test-service-warning")) {
    var warningText = warningBox.querySelector("[data-account-test-service-warning-text]")
    if (warningText) warningText.textContent = warning || ""
    warningBox.classList.toggle("hidden", !warning)
  }
  var statusEl = section.querySelector("[data-account-test-service-status]")
  var detailEl = section.querySelector("[data-account-test-service-detail]")
  if (statusEl) statusEl.textContent = status
  if (detailEl) {
    detailEl.textContent = detail || ""
    detailEl.classList.toggle("hidden", !detail)
  }
}

function accountTestRetryButtons(dialog) {
  return dialog ? dialog.querySelectorAll("[data-account-test-retry]") : []
}

function handleAccountTestStart(event) {
  var dialog = accountTestDialog(event)
	if (!dialog) return

	dialog.dataset.accountTestRun = String((Number(dialog.dataset.accountTestRun) || 0) + 1)
	dialog.querySelectorAll("[data-account-test-service]").forEach(function (section) {
    setAccountTestService(section, "testing", section.dataset.accountTestLoadingLabel || goferT("js.settings.account.testing"), "")
  })
  accountTestRetryButtons(dialog).forEach(function (button) { button.disabled = true })
}

function handleAccountTestResult(event) {
  var dialog = accountTestDialog(event)
  if (!dialog) return

  var xhr = event.detail && event.detail.xhr
  var results = null
  if (xhr && xhr.status === 200) {
    try {
      var payload = JSON.parse(xhr.responseText)
      if (Array.isArray(payload.results)) results = payload.results
    } catch (_) {}
  }

  var run = Number(dialog.dataset.accountTestRun) || 0
  var sections = Array.from(dialog.querySelectorAll("[data-account-test-service]"))
  var byService = {}
  if (results) {
    results.forEach(function (result) {
      byService[String(result.service || "").toLowerCase()] = result
    })
  }

  sections.forEach(function (section, index) {
    var result = byService[String(section.dataset.accountTestService || "").toLowerCase()]

    window.setTimeout(function () {
      if ((Number(dialog.dataset.accountTestRun) || 0) !== run) return
      if (!results) {
        setAccountTestService(section, "error", goferT("js.settings.account.test_incomplete"), goferT("js.settings.account.test_incomplete_detail"))
      } else if (!result) {
        setAccountTestService(section, "error", goferT("js.settings.account.test_no_result"), goferT("js.settings.account.test_no_result_detail"))
      } else if (result.success) {
        setAccountTestService(section, "success", result.message || goferT("js.settings.account.test_ok"), "", result.warning)
      } else {
        setAccountTestService(section, "error", result.error || goferT("js.settings.account.test_failed"), result.message || "")
      }
    }, index * 160)
  })

  var finishDelay = Math.max(0, (sections.length - 1) * 160) + 220
  window.setTimeout(function () {
    if ((Number(dialog.dataset.accountTestRun) || 0) !== run) return
    accountTestRetryButtons(dialog).forEach(function (button) { button.disabled = false })
  }, finishDelay)
}

function _settingsEventElement(event) {
  return (event && event.detail && event.detail.elt) || (event && event.currentTarget) || (event && event.target)
}

// The edit wizard saves mail changes from its test step (1.d). Saving shows
// progress there; a failure explains itself there and offers to save anyway or
// test again; success offers to close the window or continue to contacts.
function handleEditAccountSaveStart(event) {
  var form = _settingsEventElement(event)
  if (!form || form.id !== "edit-account-form") return
  if (typeof editAccountTest !== "undefined") editAccountTest.saving(goferT("js.settings.account.saving_changes"))
}

function handleEditAccountSaveResult(event) {
  var form = _settingsEventElement(event)
  if (!form || form.id !== "edit-account-form" || typeof editAccountTest === "undefined") return
  var xhr = event && event.detail && event.detail.xhr
  var status = document.getElementById("edit-account-save-status")
  var errorCard = status && status.querySelector("[data-account-form-error]")
  var ok = !!(event && event.detail && event.detail.successful) && !errorCard && (!xhr || xhr.getResponseHeader("X-Gofer-Status") !== "error")
  if (ok) {
    if (typeof editAccountMarkSaved === "function") editAccountMarkSaved()
    var unsaved = document.querySelector("#edit-account-dialog [data-edit-account-unsaved]")
    if (unsaved) unsaved.hidden = true
    editAccountTest.saved()
    return
  }
  var message = errorCard ? (errorCard.querySelector("p") || errorCard).textContent : (xhr && xhr.responseText ? xhr.responseText.trim() : "")
  if (status) status.textContent = ""
  editAccountTest.saveFailed(message || goferT("js.settings.account.save_failed"))
}

function _calendarDiscoveryForm(event) {
  var element = _settingsEventElement(event)
  return element && element.closest ? element.closest("[data-calendar-discovery-form]") : null
}

function toggleCalendarAuth(checkbox) {
  var form = checkbox && checkbox.closest ? checkbox.closest("form") : null
  if (!form) return
  var fields = form.querySelector("[data-calendar-credential-fields]")
  if (!fields) return
  fields.classList.toggle("opacity-50", checkbox.checked)
  fields.querySelectorAll('input[name="username"], input[name="password"]').forEach(function (input) {
    input.disabled = checkbox.checked
  })
}

document.addEventListener("click", function (event) {
  var button = event.target && event.target.closest ? event.target.closest("[data-calendar-autodiscover]") : null
  if (!button) return
  var form = button.closest("[data-calendar-discovery-form]")
  if (!form) return
  event.preventDefault()

  var flag = form.querySelector('input[name="autodiscover"]')
  if (!flag) {
    flag = document.createElement("input")
    flag.type = "hidden"
    flag.name = "autodiscover"
    form.appendChild(flag)
  }
  flag.value = "1"
  if (typeof form.requestSubmit === "function") {
    var submitter = form.querySelector("[data-calendar-discovery-submit]")
    if (submitter) form.requestSubmit(submitter)
    else form.requestSubmit()
  } else if (window.htmx) {
    window.htmx.trigger(form, "submit")
  }
})

function _setCalendarDiscoveryBusy(form, busy) {
  if (!form) return
  var autodiscover = form.querySelector('input[name="autodiscover"][value="1"]')
  var buttons = [
    form.querySelector("[data-calendar-discovery-submit]"),
    form.querySelector("[data-calendar-autodiscover]")
  ].filter(Boolean)
  var button = autodiscover ? form.querySelector("[data-calendar-autodiscover]") : form.querySelector("[data-calendar-discovery-submit]")
  if (!button) return

  var label = button.querySelector(autodiscover ? "[data-calendar-autodiscover-label]" : "[data-calendar-discovery-label]")
  if (busy) {
    var originalLabel = label ? label.textContent.trim() : ""
    button.dataset.calendarDiscoveryOriginalLabel = originalLabel
    if (label) label.textContent = autodiscover ? goferT("js.settings.calendar.searching") : button.hasAttribute("data-calendar-discovery-refresh") ? goferT("js.settings.calendar.refreshing") : goferT("js.settings.calendar.discovering")
  } else if (label && button.dataset.calendarDiscoveryOriginalLabel) {
    label.textContent = button.dataset.calendarDiscoveryOriginalLabel
    delete button.dataset.calendarDiscoveryOriginalLabel
  }

  buttons.forEach(function (item) { item.disabled = !!busy })
  button.setAttribute("aria-busy", busy ? "true" : "false")
  button.classList.toggle("cursor-wait", !!busy)
  var icon = button.querySelector("svg")
  if (icon) icon.classList.toggle("animate-spin", !!busy)
}

function handleCalendarDiscoveryStart(event) {
  var form = _calendarDiscoveryForm(event)
  if (!form) return
  _setCalendarDiscoveryBusy(form, true)
}

function handleCalendarDiscoveryResult(event) {
  var form = _calendarDiscoveryForm(event)
  if (!form) return
  var xhr = event && event.detail && event.detail.xhr
  var ok = !!(event && event.detail && event.detail.successful) && (!xhr || xhr.getResponseHeader("X-Gofer-Status") !== "error")
  if (ok) return

  _setCalendarDiscoveryBusy(form, false)
  var flag = form.querySelector('input[name="autodiscover"]')
  if (flag) flag.remove()
}

function _calendarCreateBusy(form, busy) {
  var button = form.querySelector("[data-calendar-create-submit]")
  if (!button) return
  var label = button.querySelector("[data-calendar-create-label]")
  if (label) label.textContent = busy ? goferT("js.settings.calendar.creating") : goferT("js.settings.calendar.create")
  button.disabled = !!busy
  button.setAttribute("aria-busy", busy ? "true" : "false")
}

function handleCalendarCreateStart(event) {
  var element = _settingsEventElement(event)
  var form = element && element.closest ? element.closest("[data-calendar-create-form]") : null
  if (form) _calendarCreateBusy(form, true)
}

// The answer swaps in the whole panel, so this only matters when there was
// none, such as when the request didn't reach Gofer.
function handleCalendarCreateResult(event) {
  var element = _settingsEventElement(event)
  var form = element && element.closest ? element.closest("[data-calendar-create-form]") : null
  if (form) _calendarCreateBusy(form, false)
}

function _calendarSourceForm(event) {
  var element = _settingsEventElement(event)
  return element && element.closest ? element.closest("[data-calendar-source-form]") : null
}

function _calendarSourceStatus(form, message, error) {
  if (!form) return
  var status = form.querySelector("[data-calendar-source-save-status]")
  if (!status) return
  status.textContent = ""
  var box = document.createElement("div")
  box.className = error
    ? "rounded-md border border-destructive/20 bg-destructive/10 px-3 py-2 text-xs text-destructive"
    : "rounded-md border border-border bg-background px-3 py-2 text-xs text-muted-foreground"
  if (error) {
    box.textContent = message
  } else {
    box.innerHTML = '<span class="inline-flex items-center gap-2"><span class="size-3.5 border-2 border-muted-foreground/30 border-t-muted-foreground rounded-full animate-spin"></span><span data-calendar-source-save-label></span></span>'
    box.querySelector("[data-calendar-source-save-label]").textContent = message
  }
  status.appendChild(box)
}

function handleCalendarSourceSaveStart(event) {
  var form = _calendarSourceForm(event)
  if (!form) return
  var root = form.closest ? form.closest("#add-account-dialog,#edit-account-dialog") : null
  if (root) form.dataset.calendarWizardRootId = root.id
  _calendarSourceStatus(form, goferT("js.settings.calendar.saving_selection"), false)
}

function handleCalendarSourceSaveResult(event) {
  var form = _calendarSourceForm(event)
  if (!form) return
  var xhr = event && event.detail && event.detail.xhr
  var ok = !!(event && event.detail && event.detail.successful) && (!xhr || xhr.getResponseHeader("X-Gofer-Status") !== "error")
  var root = form.closest ? form.closest("#add-account-dialog,#edit-account-dialog") : null
  if (!root && form.dataset.calendarWizardRootId) root = document.getElementById(form.dataset.calendarWizardRootId)
  var toggle = root && root.querySelector ? root.querySelector('[data-wizard-service-switch="calendar"]') : null
  if (ok) {
    if (toggle) {
      toggle.checked = true
      toggle.dataset.wizardServiceInitialEnabled = "true"
    }
    if (root && typeof wizardServiceAdvance === "function") wizardServiceAdvance(root, 5)
    return
  }

  if (toggle && toggle.dataset.wizardServiceInitialEnabled !== "true") toggle.checked = false
  var message = xhr && xhr.responseText ? xhr.responseText.trim() : ""
  _calendarSourceStatus(form, message || goferT("js.settings.calendar.save_selection_failed"), true)
}

// Sets every contact conflict in a profile import to the same choice. A
// contact that cannot take that choice keeps its own.
function setProfileConflictChoices(button, value) {
  var list = button && button.closest && button.closest("[data-profile-contact-conflicts]")
  if (!list) return
  list.querySelectorAll('[data-profile-conflict-choice="' + value + '"]').forEach(function (input) {
    if (!input.disabled) input.checked = true
  })
}

// A dialog whose work has started closes when the server says so, and the
// profile export dialog closes once its download begins.
document.addEventListener("gofer-close-dialog", function (event) {
  var id = event.detail && event.detail.value
  if (id && window.tui && window.tui.dialog) window.tui.dialog.close(id)
})

document.addEventListener("submit", function (event) {
  var form = event.target && event.target.closest && event.target.closest("[data-close-dialog-on-submit]")
  if (!form) return
  var id = form.getAttribute("data-close-dialog-on-submit")
  setTimeout(function () {
    if (window.tui && window.tui.dialog) window.tui.dialog.close(id)
  }, 100)
})

function confirmSignatureDelete(name) {
  return window.goferConfirm({
    title: goferT("js.settings.signature.delete_title", { name: name }),
    message: goferT("js.settings.signature.delete_message"),
    confirmLabel: goferT("js.settings.signature.delete"),
    destructive: true,
  })
}

// Mail import: choosing "New folder…" for a folder of messages asks for the
// new folder's name, and the upload says how far it has got.
document.addEventListener("change", function (event) {
  var select = event.target && event.target.closest && event.target.closest("[data-mail-import-target]")
  if (!select) return
  var row = select.closest("[data-mail-import-source], [data-mail-transfer-folder]")
  var name = row && row.querySelector("[data-mail-import-new-name]")
  if (!name) return
  var isNew = select.value === "new"
  name.classList.toggle("hidden", !isNew)
  name.required = isNew
  if (isNew) name.focus()
})

document.addEventListener("htmx:xhr:progress", function (event) {
  var form = event.target && event.target.closest && event.target.closest("[data-mail-import-upload]")
  var detail = event.detail
  if (!form || !detail || !detail.lengthComputable || !detail.total) return
  var status = form.querySelector("[data-mail-import-upload-status]")
  if (!status) return
  var percent = Math.floor((detail.loaded * 100) / detail.total)
  status.textContent = percent < 100 ? goferT("js.settings.import.uploading", { percent: percent }) : goferT("js.settings.import.reading")
})

// An identity's SMTP server fields show while "Another SMTP server" is chosen.
// They open and close smoothly, and the dialog grows and shrinks with them.
function toggleIdentitySMTP(input) {
  var fieldset = input && input.closest ? input.closest("[data-identity-send-through]") : null
  var fields = fieldset ? fieldset.querySelector("[data-identity-smtp-fields]") : null
  if (!fields) return
  var show = input.checked && input.value === "smtp"
  if (fields._sendThroughAnimation) {
    // A change of mind midway: the earlier animation no longer decides.
    var earlier = fields._sendThroughAnimation
    fields._sendThroughAnimation = null
    earlier.cancel()
    fields.style.overflow = ""
  }
  if (show === !fields.classList.contains("hidden")) return
  fields.classList.remove("hidden")
  if (!fields.animate || window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
    fields.classList.toggle("hidden", !show)
    return
  }
  var style = getComputedStyle(fields)
  var open = {
    height: fields.offsetHeight + "px", opacity: 1,
    marginTop: style.marginTop, paddingTop: style.paddingTop, paddingBottom: style.paddingBottom,
    borderTopWidth: style.borderTopWidth, borderBottomWidth: style.borderBottomWidth,
  }
  var closed = { height: "0px", opacity: 0, marginTop: "0px", paddingTop: "0px", paddingBottom: "0px", borderTopWidth: "0px", borderBottomWidth: "0px" }
  fields.style.overflow = "hidden"
  var animation = fields.animate(show ? [closed, open] : [open, closed], { duration: 220, easing: "ease" })
  fields._sendThroughAnimation = animation
  function settle() {
    if (fields._sendThroughAnimation !== animation) return
    fields._sendThroughAnimation = null
    fields.style.overflow = ""
    fields.classList.toggle("hidden", !show)
  }
  animation.onfinish = settle
  animation.oncancel = settle
}

function toggleUnencryptedTransportWarning(input) {
  if (!input || !input.closest) return
  var field = input.closest(".select-container")
  var warning = field && field.parentElement ? field.parentElement.querySelector("[data-unencrypted-transport-warning]") : null
  if (!warning) return
  var active = input.value === "plaintext"
  warning.classList.toggle("hidden", !active)
  warning.classList.toggle("inline-flex", active)
}

// While an account form is filled in, say whether Gofer will refuse the server:
// one on a private network, or an unencrypted connection, without a Mail
// security exception. The check runs once typing pauses, and only the answer
// for the fields' latest values is shown.
var accountServerCheckField = /^(imap|smtp)_(host|port|tls_mode)$/

// Calendar and contacts server addresses are checked the same way.
var accountServerCheckURLField = /^(base_url|caldav_url|addressbook_url)$/

function accountServerURLNote(input) {
  for (var node = input.parentElement, depth = 0; node && depth < 3; node = node.parentElement, depth++) {
    var note = node.querySelector(":scope > [data-server-check-url]")
    if (note) return note
  }
  return null
}

function scheduleAccountServerCheck(event) {
  var input = event.target
  if (input && input.name && input.type === "url" && accountServerCheckURLField.test(input.name)) {
    var note = accountServerURLNote(input)
    if (!note) return
    clearTimeout(note._serverCheckTimer)
    note._serverCheckTimer = setTimeout(function () {
      runAccountServerURLCheck(input, note)
    }, 600)
    return
  }
  if (!input || !input.name || !accountServerCheckField.test(input.name)) return
  var form = input.form || (input.closest && input.closest("form"))
  var protocol = input.name.split("_")[0]
  var target = form ? form.querySelector('[data-server-check="' + protocol + '"]') : null
  if (!target) return
  clearTimeout(target._serverCheckTimer)
  target._serverCheckTimer = setTimeout(function () {
    runAccountServerCheck(form, protocol, target)
  }, 600)
}

function runAccountServerURLCheck(input, target) {
  var address = String(input.value || "").trim()
  if (!/^https?:\/\/[^/]/i.test(address)) {
    target._serverCheckKey = ""
    renderAccountServerCheck(target, [])
    return
  }
  fetchAccountServerCheck(target, new URLSearchParams({ url: address }).toString())
}

function runAccountServerCheck(form, protocol, target) {
  function field(name) {
    var input = form.querySelector('[name="' + protocol + "_" + name + '"]')
    return input ? String(input.value || "").trim() : ""
  }
  var host = field("host")
  var port = field("port")
  if (!host || !port) {
    target._serverCheckKey = ""
    renderAccountServerCheck(target, [])
    return
  }
  fetchAccountServerCheck(target, new URLSearchParams({ protocol: protocol, host: host, port: port, tls_mode: field("tls_mode") }).toString())
}

function fetchAccountServerCheck(target, key) {
  if (target._serverCheckKey === key) return
  target._serverCheckKey = key
  if (target._serverCheckAbort) target._serverCheckAbort.abort()
  var controller = typeof AbortController === "function" ? new AbortController() : null
  target._serverCheckAbort = controller
  fetch("/api/accounts/server-check?" + key, { credentials: "same-origin", signal: controller ? controller.signal : undefined })
    .then(function (response) {
      return response.ok ? response.json() : { notes: [] }
    })
    .then(function (data) {
      if (target._serverCheckKey === key) renderAccountServerCheck(target, (data && data.notes) || [])
    })
    .catch(function () {})
}

function renderAccountServerCheck(target, notes) {
  target.replaceChildren()
  notes.forEach(function (note) {
    var line = document.createElement("p")
    line.className = note.level === "blocked"
      ? "text-xs leading-relaxed text-amber-800 dark:text-amber-200"
      : "text-xs leading-relaxed text-emerald-800 dark:text-emerald-200"
    line.textContent = note.text
    if (note.link) {
      var link = document.createElement("a")
      link.href = note.link
      link.target = "_blank"
      link.rel = "noopener"
      link.className = "font-semibold underline underline-offset-2"
      link.textContent = note.link_text || goferT("js.settings.identity.open_mail_security")
      line.appendChild(document.createTextNode(" "))
      line.appendChild(link)
    }
    target.appendChild(line)
  })
  target.classList.toggle("hidden", notes.length === 0)
}

// Forms opened with servers already filled in, such as editing an account,
// are checked straight away.
function checkAccountServers(root) {
  if (!root || !root.querySelectorAll) return
  root.querySelectorAll("[data-server-check]").forEach(function (target) {
    var form = target.closest("form")
    if (form) runAccountServerCheck(form, target.getAttribute("data-server-check"), target)
  })
  root.querySelectorAll("[data-server-check-url]").forEach(function (target) {
    var input = target.parentElement && target.parentElement.querySelector('input[type="url"]')
    if (input && accountServerCheckURLField.test(input.name)) runAccountServerURLCheck(input, target)
  })
}

document.addEventListener("input", scheduleAccountServerCheck)
document.addEventListener("change", scheduleAccountServerCheck)
document.addEventListener("DOMContentLoaded", function () {
  checkAccountServers(document)
})
document.body.addEventListener("htmx:afterSettle", function (e) {
  checkAccountServers(e.target)
})

function normalizeAccountColorInput(color) {
  color = (color || "").trim()
  if (/^[0-9a-f]{6}$/i.test(color)) color = "#" + color
  if (!/^#[0-9a-f]{6}$/i.test(color)) return ""
  return color.toLowerCase()
}

function setupAccountColorPickers() {
  if (setupAccountColorPickers.ready) return
  setupAccountColorPickers.ready = true

  document.addEventListener("click", function (e) {
    var swatch = e.target.closest && e.target.closest("[data-color-picker-option]")
    var picker = swatch && swatch.closest("[data-account-color-picker]")
    if (!picker) return
    e.preventDefault()
    saveAccountColor(picker, swatch.getAttribute("data-color-picker-option"), swatch)
  })

  document.addEventListener("change", function (e) {
    var input = e.target.closest && e.target.closest("[data-color-picker-custom]")
    if (!input) return
    var picker = input.closest("[data-account-color-picker]")
    if (!picker) return
    saveAccountColor(picker, input.value, input)
  })
}



function updateAccountColorUI(accountId, color) {
  document.querySelectorAll("[data-account-marker]").forEach(function (marker) {
    if (marker.getAttribute("data-account-marker") === accountId) marker.style.backgroundColor = color
  })
  document.querySelectorAll("[data-account-color-picker]").forEach(function (picker) {
    if (picker.getAttribute("data-account-id") !== accountId) return
    var input = picker.querySelector("[data-color-picker-custom]")
    if (input) input.value = color
    var code = picker.querySelector("[data-color-picker-code]")
    if (code) code.textContent = color
    picker.querySelectorAll("[data-color-picker-option]").forEach(function (swatch) {
      var active = normalizeAccountColorInput(swatch.getAttribute("data-color-picker-option")) === color
      swatch.setAttribute("data-account-color-active", active ? "true" : "false")
      swatch.setAttribute("aria-pressed", active ? "true" : "false")
    })
  })
}

function saveAccountColor(picker, rawColor, source) {
  var accountId = picker.getAttribute("data-account-id") || ""
  var color = normalizeAccountColorInput(rawColor)
  if (!accountId || !color) {
    setColorPickerStatus(picker, "error", goferT("js.settings.color.invalid"))
    return
  }

  // One change at a time; the picker looks the same meanwhile.
  if (picker._accountColorSaving) return
  picker._accountColorSaving = true
  setColorPickerStatus(picker, "saving", goferT("js.settings.status.saving_dots"))
  fetch("/api/accounts/" + encodeURIComponent(accountId) + "/color", {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json" },
    body: new URLSearchParams({ color: color }).toString()
  }).then(function (res) {
    return res.json().catch(function () { return {} }).then(function (data) {
      if (!res.ok) throw new Error(data.error || goferT("js.settings.color.failed"))
      return data
    })
  }).then(function (data) {
    var nextColor = normalizeAccountColorInput(data.color) || color
    updateAccountColorUI(accountId, nextColor)
    // The picker stays open to try other colors.
    setColorPickerStatus(picker, "saved", goferT("js.settings.status.saved"))
    var status = picker.querySelector("[data-color-picker-status]")
    setTimeout(function () {
      if (status && status.getAttribute("data-state") === "saved") setColorPickerStatus(picker, "")
    }, 1800)
  }).catch(function (err) {
    setColorPickerStatus(picker, "error", err && err.message ? err.message : goferT("js.settings.status.failed"))
  }).finally(function () {
    picker._accountColorSaving = false
  })
}

// Accounts on the Accounts page, rules on the Rules page, an account's
// folders and tags in its Folders dialog, and the unified folders and tags
// are put in order by dragging an item's handle, or with the arrow keys on a
// focused handle. Accounts also move with Move up and Move down in their
// menu; accounts being deleted keep their place and can't be moved. A
// folder moves among the folders next to it, with the folders inside it.
var accountOrder = {
  list: "[data-account-order-list]",
  item: "[data-settings-account-card], [data-settings-account-group]",
  handle: "[data-account-order-handle]",
  id: function (item) {
    if (item.hasAttribute("data-settings-account-group")) {
      return "group:" + item.getAttribute("data-group-id")
    }
    return "account:" + item.getAttribute("data-account-id")
  },
  movable: function (item) { return item.getAttribute("data-account-deleting") !== "true" },
  save: function (list, previous) { saveAccountOrder(list, previous) }
}

var mailRuleOrder = {
  list: "[data-mail-rule-order-list]",
  item: "[data-mail-rule-row]",
  handle: "[data-mail-rule-order-handle]",
  id: function (item) { return item.getAttribute("data-mail-rule-id") },
  movable: function () { return true },
  // Selected rules move together: dragging one of them takes the others
  // along, and the arrow keys move them all.
  selected: function (item) {
    var box = item.querySelector("[data-mail-rule-select]")
    return !!(box && box.checked)
  },
  save: function (list, previous) { saveMailRuleOrder(list, previous) }
}

var folderOrder = {
  list: "[data-folder-order-list]",
  item: "[data-folder-order-item]",
  handle: "[data-folder-order-handle]",
  id: function (item) { return item.getAttribute("data-folder-id") },
  movable: function () { return true },
  save: function (list, previous) { saveFolderPanelOrder(folderOrder, list, previous, "folders", "folder_id") }
}

var tagOrder = {
  list: "[data-tag-order-list]",
  item: "[data-tag-order-item]",
  handle: "[data-tag-order-handle]",
  id: function (item) { return item.getAttribute("data-tag-id") },
  movable: function () { return true },
  save: function (list, previous) { saveFolderPanelOrder(tagOrder, list, previous, "tags", "tag_id") }
}

var unifiedFolderOrder = {
  list: "[data-unified-order-list]",
  item: "[data-unified-order-item]",
  handle: "[data-unified-order-handle]",
  id: function (item) { return item.getAttribute("data-folder-id") },
  movable: function () { return true },
  save: function (list, previous) { saveOrderList(unifiedFolderOrder, list, previous, "/api/unified-folders/order", "virtual_folder_id", null) }
}

// The tags of all accounts, under the unified folders.
var unifiedTagOrder = {
  list: "[data-unified-tag-order-list]",
  item: "[data-unified-tag-order-item]",
  handle: "[data-unified-tag-order-handle]",
  id: function (item) { return item.getAttribute("data-tag-id") },
  movable: function () { return true },
  save: function (list, previous) { saveOrderList(unifiedTagOrder, list, previous, "/api/unified-tags/order", "tag_id", null) }
}

var orderKinds = [accountOrder, mailRuleOrder, folderOrder, tagOrder, unifiedFolderOrder, unifiedTagOrder]

function orderKindOf(el) {
  for (var i = 0; i < orderKinds.length; i++) {
    if (el.closest(orderKinds[i].list)) return orderKinds[i]
  }
  return null
}

function orderItems(kind, list) {
  return Array.prototype.filter.call(list.querySelectorAll(kind.item), function (item) {
    return item.parentNode === list && kind.movable(item)
  })
}

function orderIDs(kind, list) {
  return orderItems(kind, list).map(kind.id)
}

function accountOrderCards(list) {
  return orderItems(accountOrder, list)
}

function accountOrderIDs(list) {
  return orderIDs(accountOrder, list)
}

function syncAccountOrderControls() {
  document.querySelectorAll("[data-account-order-list]").forEach(function (list) {
    var cards = accountOrderCards(list)
    cards.forEach(function (card, i) {
      var menuKey = card.hasAttribute("data-settings-account-group")
        ? "group:" + card.getAttribute("data-group-id")
        : card.getAttribute("data-account-id")
      var up = document.querySelector('[data-account-actions-menu="' + cssEscapeSettings(menuKey) + '"] [data-account-move="up"]')
      var down = document.querySelector('[data-account-actions-menu="' + cssEscapeSettings(menuKey) + '"] [data-account-move="down"]')
      if (up) up.disabled = i === 0
      if (down) down.disabled = i === cards.length - 1
    })
  })
}

function cssEscapeSettings(value) {
  return window.CSS && CSS.escape ? CSS.escape(value) : String(value).replace(/["\\]/g, "\\$&")
}

// moveOrderItem puts item before ref (or last among the movable items when
// ref is null), sliding the items that make room from where they were.
function moveOrderItem(kind, list, item, ref) {
  var items = Array.prototype.filter.call(list.querySelectorAll(kind.item), function (c) {
    return c.parentNode === list
  })
  var before = items.map(function (c) { return c.getBoundingClientRect().top })
  if (ref) {
    list.insertBefore(item, ref)
  } else {
    var movable = orderItems(kind, list).filter(function (c) { return c !== item })
    var last = movable[movable.length - 1]
    list.insertBefore(item, last ? last.nextSibling : null)
  }
  items.forEach(function (c, i) {
    if (c === item && item.hasAttribute("data-order-dragging")) return
    var dy = before[i] - c.getBoundingClientRect().top
    if (!dy) return
    c.style.transition = "none"
    c.style.transform = "translateY(" + dy + "px)"
    c.getBoundingClientRect()
    c.style.transition = ""
    c.style.transform = ""
  })
}

function moveOrderItemBy(kind, item, step) {
  var list = item && item.closest(kind.list)
  if (!list) return
  var items = orderItems(kind, list)
  var at = items.indexOf(item)
  var to = at + step
  if (at < 0 || to < 0 || to >= items.length) return
  var previous = orderIDs(kind, list)
  moveOrderItem(kind, list, item, step < 0 ? items[to] : items[to + 1] || null)
  kind.save(list, previous)
}

function restoreOrder(kind, list, ids) {
  var items = orderItems(kind, list)
  ids.forEach(function (id) {
    var item = items.filter(function (c) { return kind.id(c) === id })[0]
    if (item) moveOrderItem(kind, list, item, null)
  })
}

// orderStepSelected moves each selected ID one place up (step -1) or down
// (step 1), past the unselected one beside it, keeping their order. Those
// already at that end of the list stay, and so do the ones right behind
// them.
function orderStepSelected(ids, selected, step) {
  var out = ids.slice()
  for (var i = step < 0 ? 0 : out.length - 1; i >= 0 && i < out.length; i -= step) {
    var j = i + step
    if (!selected[out[i]] || j < 0 || j >= out.length || selected[out[j]]) continue
    var moved = out[i]
    out[i] = out[j]
    out[j] = moved
  }
  return out
}

// moveOrderSelected moves the list's selected items one place, as
// orderStepSelected does, and saves the new order.
function moveOrderSelected(kind, list, step) {
  var previous = orderIDs(kind, list)
  var selected = {}
  orderItems(kind, list).forEach(function (item) {
    if (kind.selected(item)) selected[kind.id(item)] = true
  })
  var next = orderStepSelected(previous, selected, step)
  if (next.join("\n") === previous.join("\n")) return
  restoreOrder(kind, list, next)
  kind.save(list, previous)
}

// orderSelectedCount counts the list's selected items, for kinds that can
// select them.
function orderSelectedCount(kind, list) {
  return kind.selected ? orderItems(kind, list).filter(kind.selected).length : 0
}

function saveAccountOrder(list, previous) {
  var ids = accountOrderIDs(list)
  syncAccountOrderControls()
  if (ids.join("\n") === previous.join("\n")) return
  var body = new URLSearchParams()
  body.set("group_id", list.getAttribute("data-group-id") || "")
  ids.forEach(function (id) { body.append("item", id) })
  fetch("/api/accounts/order", {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: body.toString()
  }).then(function (res) {
    if (res.ok) return
    if (res.status === 409) {
      showGoferToast({ title: goferT("js.settings.order.accounts_changed"), description: goferT("js.settings.order.accounts_reloaded"), variant: "error", icon: "error", duration: 6000 })
      if (window.htmx) window.htmx.ajax("GET", "/settings/accounts", { target: "#settings-content", select: "#settings-content", swap: "outerHTML" })
      return
    }
    throw new Error("save account order: " + res.status)
  }).catch(function () {
    restoreOrder(accountOrder, list, previous)
    syncAccountOrderControls()
    showGoferToast({ title: goferT("js.settings.order.accounts_failed"), description: goferT("js.settings.check_connection"), variant: "error", icon: "error", duration: 6000 })
  })
}

function saveMailRuleOrder(list, previous) {
  var ids = orderIDs(mailRuleOrder, list)
  if (ids.join("\n") === previous.join("\n")) return
  var body = new URLSearchParams()
  ids.forEach(function (id) { body.append("rule_id", id) })
  fetch("/api/settings/rules/order", {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: body.toString()
  }).then(function (res) {
    if (res.ok) return
    if (res.status === 409) {
      showGoferToast({ title: goferT("js.settings.order.rules_changed"), description: goferT("js.settings.order.rules_reloaded"), variant: "error", icon: "error", duration: 6000 })
      if (window.htmx) window.htmx.ajax("GET", "/api/settings/rules/panel", { target: "#mail-rules-panel", swap: "outerHTML" })
      return
    }
    throw new Error("save rule order: " + res.status)
  }).catch(function () {
    restoreOrder(mailRuleOrder, list, previous)
    showGoferToast({ title: goferT("js.settings.order.rules_failed"), description: goferT("js.settings.check_connection"), variant: "error", icon: "error", duration: 6000 })
  })
}

// saveFolderPanelOrder saves the folders or labels of the Folders dialog in
// their new order. When they changed meanwhile, the dialog loads them again.
function saveFolderPanelOrder(kind, list, previous, what, field) {
  var accountID = list.getAttribute("data-account-id") || ""
  saveOrderList(kind, list, previous, "/api/accounts/" + encodeURIComponent(accountID) + "/" + what + "/order", field, function () {
    var panel = list.closest("[data-folders-panel]")
    if (panel && window.htmx) window.htmx.ajax("GET", panel.getAttribute("data-folders-panel"), { target: "#folders-panel", swap: "outerHTML" })
  })
}

// saveOrderList saves a folder list's new order. When the folders changed
// meanwhile, reloadPanel shows them again; without it, they go back to the
// order they had.
function saveOrderList(kind, list, previous, url, field, reloadPanel) {
  var ids = orderIDs(kind, list)
  if (ids.join("\n") === previous.join("\n")) return
  var body = new URLSearchParams()
  ids.forEach(function (id) { body.append(field, id) })
  fetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: body.toString()
  }).then(function (res) {
    if (res.ok) return
    if ((res.status === 409 || res.status === 404) && reloadPanel) {
      showGoferToast({ title: goferT("js.folders.order.changed"), description: goferT("js.folders.order.reloaded"), variant: "error", icon: "error", duration: 6000 })
      reloadPanel()
      return
    }
    throw new Error("save order: " + res.status)
  }).catch(function () {
    restoreOrder(kind, list, previous)
    showGoferToast({ title: goferT("js.folders.order.failed"), description: goferT("js.settings.check_connection"), variant: "error", icon: "error", duration: 6000 })
  })
}

function setupAccountOrder() {
  if (setupAccountOrder.ready) return
  setupAccountOrder.ready = true
  var drag = null

  document.addEventListener("click", function (e) {
    var item = e.target.closest && e.target.closest("[data-account-move]")
    if (!item || item.disabled) return
    var menu = item.closest("[data-account-actions-menu]")
    var id = menu && menu.getAttribute("data-account-actions-menu")
    var card = null
    if (id && id.indexOf("group:") === 0) {
      card = document.querySelector('[data-settings-account-group][data-group-id="' + cssEscapeSettings(id.slice(6)) + '"]')
    } else if (id) {
      card = document.querySelector('[data-settings-account-card][data-account-id="' + cssEscapeSettings(id) + '"]')
    }
    if (card) moveOrderItemBy(accountOrder, card, item.getAttribute("data-account-move") === "up" ? -1 : 1)
  })

  function orderHandle(target) {
    if (!target.closest) return null
    for (var i = 0; i < orderKinds.length; i++) {
      var handle = target.closest(orderKinds[i].handle)
      if (handle) return { kind: orderKinds[i], handle: handle }
    }
    return null
  }

  document.addEventListener("keydown", function (e) {
    var found = orderHandle(e.target)
    if (!found || (e.key !== "ArrowUp" && e.key !== "ArrowDown")) return
    e.preventDefault()
    var item = found.handle.closest(found.kind.item)
    var list = item && item.closest(found.kind.list)
    var step = e.key === "ArrowUp" ? -1 : 1
    if (list && found.kind.selected && found.kind.selected(item) && orderSelectedCount(found.kind, list) > 1) moveOrderSelected(found.kind, list, step)
    else moveOrderItemBy(found.kind, item, step)
    found.handle.focus()
  })

  document.addEventListener("pointerdown", function (e) {
    var found = orderHandle(e.target)
    if (!found || e.button !== 0) return
    var kind = found.kind
    var handle = found.handle
    var card = handle.closest(kind.item)
    var list = card && card.closest(kind.list)
    if (!list) return
    e.preventDefault()
    handle.setPointerCapture(e.pointerId)
    drag = { kind: kind, list: list, card: card, handle: handle, pointerId: e.pointerId, previous: orderIDs(kind, list), grabY: e.clientY - card.getBoundingClientRect().top, before: [], after: [] }
    // A selected item carries the other selected ones: they leave the list
    // while it moves, and it shows how many go, until they land beside it.
    if (kind.selected && kind.selected(card)) {
      var items = orderItems(kind, list)
      var at = items.indexOf(card)
      items.forEach(function (item, i) {
        if (item === card || !kind.selected(item)) return
        ;(i < at ? drag.before : drag.after).push(item)
      })
      var carried = drag.before.concat(drag.after)
      if (carried.length) {
        carried.forEach(function (item) { item.remove() })
        card.setAttribute("data-order-group", String(carried.length + 1))
      }
    }
    card.setAttribute("data-order-dragging", "")
    list.setAttribute("data-order-active", "")
    drag.placeholder = document.createElement("div")
    drag.placeholder.setAttribute("data-order-placeholder", "")
    drag.placeholder.setAttribute("aria-hidden", "true")
    followOrderDrag(e.clientY)
    list.appendChild(drag.placeholder)
  })

  // The grabbed item floats under the pointer, a little larger, while an
  // outline shows the place in the list where it would drop.
  function orderItemTop(list, item) {
    return item.offsetParent === list ? item.offsetTop : item.offsetTop - list.offsetTop
  }

  function followOrderDrag(clientY) {
    var y = clientY - drag.list.getBoundingClientRect().top - drag.grabY
    var top = orderItemTop(drag.list, drag.card)
    drag.card.style.transform = "translateY(" + (y - top) + "px) scale(1.01)"
    drag.placeholder.style.top = top + "px"
    drag.placeholder.style.height = drag.card.offsetHeight + "px"
  }

  document.addEventListener("pointermove", function (e) {
    if (!drag || e.pointerId !== drag.pointerId) return
    // Offsets ignore the slide of items making room, so the place under the
    // pointer doesn't shift while they move.
    var items = orderItems(drag.kind, drag.list)
    var others = items.filter(function (c) { return c !== drag.card })
    // An item makes way once the floating item's leading edge passes its middle.
    var at = items.indexOf(drag.card)
    var floatTop = e.clientY - drag.list.getBoundingClientRect().top - drag.grabY
    var floatBottom = floatTop + drag.card.offsetHeight
    var to = 0
    others.forEach(function (other, k) {
      var middle = orderItemTop(drag.list, other) + other.offsetHeight / 2
      if (k < at ? floatTop >= middle : floatBottom > middle) to++
    })
    if (to !== at) moveOrderItem(drag.kind, drag.list, drag.card, others[to] || null)
    followOrderDrag(e.clientY)
  })

  function endDrag(e) {
    if (!drag || e.pointerId !== drag.pointerId) return
    var done = drag
    drag = null
    // Back in the item's own transition, it settles into its place.
    done.card.removeAttribute("data-order-dragging")
    done.list.removeAttribute("data-order-active")
    done.placeholder.remove()
    done.card.style.transform = ""
    if (done.handle.hasPointerCapture(e.pointerId)) done.handle.releasePointerCapture(e.pointerId)
    // The ones it carried land around it, in the order they had.
    done.before.forEach(function (item) { done.list.insertBefore(item, done.card) })
    var next = done.card.nextSibling
    done.after.forEach(function (item) { done.list.insertBefore(item, next) })
    done.card.removeAttribute("data-order-group")
    done.kind.save(done.list, done.previous)
  }
  document.addEventListener("pointerup", endDrag)
  document.addEventListener("pointercancel", endDrag)

  syncAccountOrderControls()
  document.body.addEventListener("htmx:afterSettle", syncAccountOrderControls)
}

// Opens the rule dialog once it has been loaded. Changes made in it swap only
// its inside; saving or running a rule shows the list again and closes it.
document.addEventListener("htmx:afterSettle", function (e) {
  if (e.target && e.target.querySelector && e.target.querySelector("#mail-rule-dialog") && window.tui && window.tui.dialog) {
    setTimeout(function () { window.tui.dialog.open("mail-rule-dialog") }, 20)
  }
})

document.body.addEventListener("mail-rule-dialog-done", function () {
  if (window.tui && window.tui.dialog && document.getElementById("mail-rule-dialog")) window.tui.dialog.close("mail-rule-dialog")
})

// Conditions, groups and actions added to a rule's form grow and fade in;
// removed ones shrink and fade out before the form is shown again. Rules
// added to the list grow in, and a deleted rule shrinks away. Any other
// redraw of the form eases the dialog to its new height. The pace is the
// app's own for things opening and closing.
var mailRuleMotion = { duration: 220, easing: "ease" }

function mailRuleStill() {
  return !Element.prototype.animate || window.matchMedia("(prefers-reduced-motion: reduce)").matches
}

// mailRuleFold grows el in from nothing, or with out, shrinks it away.
function mailRuleFold(el, out) {
  if (!el || mailRuleStill()) return null
  var style = getComputedStyle(el)
  // A minimum height folds too: left alone, it would hold the element open
  // at that height while the rest folds.
  var open = {
    height: el.offsetHeight + "px", minHeight: style.minHeight, opacity: 1,
    marginTop: style.marginTop, marginBottom: style.marginBottom, paddingTop: style.paddingTop, paddingBottom: style.paddingBottom,
    borderTopWidth: style.borderTopWidth, borderBottomWidth: style.borderBottomWidth,
  }
  var closed = { height: "0px", minHeight: "0px", opacity: 0, marginTop: "0px", marginBottom: "0px", paddingTop: "0px", paddingBottom: "0px", borderTopWidth: "0px", borderBottomWidth: "0px" }
  var overflow = el.style.overflow
  el.style.overflow = "hidden"
  var animation = el.animate(out ? [open, closed] : [closed, open], { duration: mailRuleMotion.duration, easing: mailRuleMotion.easing, fill: out ? "forwards" : "none" })
  animation.onfinish = animation.oncancel = function () { if (!out) el.style.overflow = overflow }
  return animation
}

// mailRuleRemoved is what removing with button takes away: its row, or
// the whole group with the "or" beside it when the row is the group's last.
function mailRuleRemoved(button) {
  var row = button.closest("[data-mail-rule-condition], [data-mail-rule-action]")
  if (!row || !row.hasAttribute("data-mail-rule-condition")) return row ? [row] : []
  var group = row.closest("[data-mail-rule-condition-group]")
  if (!group || group.querySelectorAll("[data-mail-rule-condition]").length > 1) return [row]
  var badge = group.previousElementSibling || (group.nextElementSibling && group.nextElementSibling.hasAttribute("data-mail-rule-or") ? group.nextElementSibling : null)
  return badge && badge.hasAttribute("data-mail-rule-or") ? [group, badge] : [group]
}

var mailRuleSwap = null

document.addEventListener("htmx:beforeRequest", function (e) {
  var button = e.detail && e.detail.elt
  var op = button && button.getAttribute && button.getAttribute("data-mail-rule-row-op")
  if (op === "remove_condition" || op === "remove_action") mailRuleRemoved(button).forEach(function (el) { mailRuleFold(el, true) })
})

// A removal the server didn't take shows the row again.
document.addEventListener("htmx:afterRequest", function (e) {
  var button = e.detail && e.detail.elt
  var op = button && button.getAttribute && button.getAttribute("data-mail-rule-row-op")
  if ((op !== "remove_condition" && op !== "remove_action") || e.detail.successful) return
  mailRuleRemoved(button).forEach(function (el) {
    el.getAnimations().forEach(function (animation) { animation.cancel() })
    el.style.overflow = ""
  })
})

// Each request about rules carries the list's filters, so the list it
// draws again keeps them (handler mailRulesFilters). Before the list is
// first drawn, the folder comes from the address: a folder's menu in the
// sidebar opens /settings/rules?folder=<folder>.
document.body.addEventListener("htmx:configRequest", function (e) {
  var detail = e.detail
  if (!detail || String(detail.path || "").indexOf("/api/settings/rules") !== 0) return
  var panel = document.getElementById("mail-rules-panel")
  var state = panel && panel.querySelector("[data-mail-rules-filters]") ?
    mailRulesFilterState(panel) :
    { folder: new URLSearchParams(window.location.search).get("folder") || "", tags: [], accounts: [], status: "", actions: [] }
  var params = mailRulesFilterParams(state)
  Object.keys(params).forEach(function (name) {
    if (params[name]) detail.parameters[name] = params[name]
  })
})

// filterMailRules shows the rules the rules search finds, with the folder
// picker's search (mailRulesList), and of those, only the ones the list's
// filters let through: rules that move mail into its folder, and rules in
// any of its categories. While either hides rules, rules can't be dragged.
// The rules move to their new places from where they were (slideMailRules):
// where they are now, or before, the places of a list drawn again.
function filterMailRules(still, before) {
  var panel = document.getElementById("mail-rules-panel")
  if (!panel || !window.goferFolderPicker) return
  if (before === undefined) before = mailRulesPlaces(panel)
  var state = mailRulesFilterState(panel)
  Array.prototype.forEach.call(panel.querySelectorAll("[data-mail-rule-row]"), function (row) {
    row.toggleAttribute("data-folder-picker-out", !mailRulePassesFilters(row, state))
  })
  var typed = window.goferFolderPicker.filter(panel)
  var list = panel.querySelector("[data-mail-rule-order-list]")
  if (list) list.toggleAttribute("data-searching", typed !== "" || mailRulesFiltered(state))
  if (panel.querySelector("[data-mail-rules-filters]")) keepMailRulesFolderInAddress(state.folder)
  slideMailRules(panel, before)
  // Only rules in view stay selected, so nothing hidden is changed.
  Array.prototype.forEach.call(panel.querySelectorAll("[data-mail-rule-row]"), function (row) {
    var box = row.hidden && row.querySelector("[data-mail-rule-select]")
    if (box) box.checked = false
  })
  updateMailRuleSelection(still)
}

// Rules the search or the filters show or hide come and go as the mail
// list's cards do when it is filtered (virtual-scroll.js
// animateListTransition), more simply: rules that stay slide to their new
// places, rules that go fade out where they were, under the others, and
// rules that come fade in, dropping into place.

// mailRulesPlaces are where the rules shown are, from the top of the panel,
// which stays put as the strip of filters above the rules opens and
// closes, by rule ID, with each rule to copy should it go and whether its
// handle was hidden, as it is while some rules are. With no motion it is
// null; with no rule shown, empty, so those coming back still move in.
function mailRulesPlaces(panel) {
  if (!panel || mailRuleStill()) return null
  var places = new Map()
  var origin = panel.getBoundingClientRect().top
  var list = panel.querySelector("[data-mail-rule-order-list]")
  var handleHidden = !!(list && list.hasAttribute("data-searching"))
  mailRuleRowsShown(panel).forEach(function (row) {
    var rect = row.getBoundingClientRect()
    places.set(mailRuleOrder.id(row), { top: rect.top - origin, height: rect.height, row: row, handleHidden: handleHidden })
  })
  return places
}

// slideMailRules moves the rules shown from the places they had before. The
// copies of rules going are placed beside the list, in what holds it, which
// stays in view when the list hides for having no rule left to show.
function slideMailRules(panel, before) {
  var host = panel.querySelector("[data-mail-rules-list-host]")
  if (!before || !host || mailRuleStill()) return
  var origin = panel.getBoundingClientRect().top
  var hostTop = host.getBoundingClientRect().top - origin
  var staying = new Set()
  var moving = []
  var entering = []
  // Every rule is measured before any moves, so the page is laid out once.
  mailRuleRowsShown(panel).forEach(function (row) {
    var id = mailRuleOrder.id(row)
    var was = before.get(id)
    if (!was) {
      entering.push(row)
      return
    }
    staying.add(id)
    var dy = was.top - (row.getBoundingClientRect().top - origin)
    if (Math.abs(dy) >= 1) moving.push({ row: row, dy: dy })
  })
  var leaving = 0
  before.forEach(function (was, id) {
    if (staying.has(id) || !was.row) return
    var copy = mailRuleLeavingCopy(was.row, was.handleHidden)
    copy.style.cssText += ";position:absolute;left:0;right:0;margin:0;z-index:-1;pointer-events:none;top:" + (was.top - hostTop) + "px;height:" + was.height + "px"
    host.appendChild(copy)
    leaving++
    // Gone at once rather than fading slowly: it is mostly clear within the
    // first frames, shrinking a little as it goes.
    var fade = copy.animate([
      { opacity: 1, scale: "1", translate: "0 0" },
      { opacity: 0.15, offset: 0.5 },
      { opacity: 0, scale: "0.96", translate: "0 4px" },
    ], { duration: 100, easing: "ease-in", fill: "forwards" })
    var drop = function () { copy.remove() }
    fade.finished.then(drop, drop)
  })
  moving.forEach(function (move) {
    move.row.animate([{ translate: "0 " + move.dy + "px" }, { translate: "0 0" }], { duration: 200, easing: "cubic-bezier(0.2, 0, 0, 1)" })
  })
  // The rules coming in pop in, solid within their first frames, once those
  // going are mostly gone.
  entering.forEach(function (row) {
    row.animate([
      { opacity: 0, scale: "0.96", translate: "0 -4px" },
      { opacity: 1, offset: 0.4 },
      { opacity: 1, scale: "1", translate: "0 0" },
    ], { duration: 120, delay: leaving ? 40 : 0, easing: "ease-out", fill: "backwards" })
  })
}

// mailRuleLeavingCopy is a rule as it looked, to fade out where it was: a
// copy that nothing finds as a rule, picks, sends or reads aloud. Out of the
// list, its handle shows unless handleHidden says the list hid it.
function mailRuleLeavingCopy(row, handleHidden) {
  var copy = row.cloneNode(true)
  copy.hidden = false
  copy.inert = true
  copy.setAttribute("aria-hidden", "true")
  var handle = handleHidden && copy.querySelector("[data-mail-rule-order-handle]")
  if (handle) handle.style.visibility = "hidden"
  var kept = ["id", "name", "for", "data-mail-rule-row", "data-mail-rule-id", "data-folder-picker-row", "data-folder-picker-out", "data-mail-rule-select",
    "data-mail-rule-order-handle", "data-mail-rule-enabled", "data-mail-rule-delete", "data-mail-rule-category-filter"]
  ;[copy].concat(Array.prototype.slice.call(copy.querySelectorAll("*"))).forEach(function (el) {
    kept.forEach(function (name) { el.removeAttribute(name) })
    Array.prototype.slice.call(el.attributes).forEach(function (attr) {
      if (attr.name.indexOf("hx-") === 0) el.removeAttribute(attr.name)
    })
  })
  return copy
}

// mailRulesFilterState is the list's filters as it was drawn: the folder
// whose rules it shows, or "", the categories, accounts and kinds of action
// it shows rules of, and "on" or "off" to show only rules turned on, or off.
function mailRulesFilterState(panel) {
  var filters = panel && panel.querySelector("[data-mail-rules-filters]")
  return {
    folder: filters ? filters.getAttribute("data-filter-folder") || "" : "",
    tags: filters ? mailRuleRowList(filters, "data-filter-tags") : [],
    accounts: filters ? mailRuleRowList(filters, "data-filter-accounts") : [],
    status: filters ? filters.getAttribute("data-filter-status") || "" : "",
    actions: filters ? mailRuleRowList(filters, "data-filter-actions") : [],
  }
}

// mailRulesFiltered reports whether any of the filters is on.
function mailRulesFiltered(state) {
  return !!(state.folder || state.tags.length || state.accounts.length || state.status || state.actions.length)
}

// mailRulesFilterParams are the filters as requests send them, each list
// separated by commas, which none of its values holds.
function mailRulesFilterParams(state) {
  return {
    filter_folder: state.folder || "",
    filter_tag: (state.tags || []).join(","),
    filter_account: (state.accounts || []).join(","),
    filter_status: state.status || "",
    filter_action: (state.actions || []).join(","),
  }
}

// mailRulePassesFilters reports whether the filters show a rule: it moves
// mail into their folder, is in any of their categories, runs on any of
// their accounts (a rule for every account does), is turned on or off as
// they ask, and does any of their kinds of action. On or off is as the
// list was drawn, so a rule switched meanwhile stays in view.
function mailRulePassesFilters(row, state) {
  var anyOf = function (have, wanted, fold) {
    if (!wanted.length) return true
    var norm = function (value) { return fold ? String(value).toLowerCase() : String(value) }
    var want = wanted.map(norm)
    return have.some(function (value) { return want.indexOf(norm(value)) >= 0 })
  }
  var accounts = mailRuleRowList(row, "data-mail-rule-accounts")
  return (!state.folder || mailRuleFolders(row).indexOf(state.folder) >= 0) &&
    anyOf(mailRuleTags(row), state.tags, true) &&
    (accounts.indexOf("*") >= 0 || anyOf(accounts, state.accounts, false)) &&
    (!state.status || (row.getAttribute("data-mail-rule-on") === "true") === (state.status === "on")) &&
    anyOf(mailRuleRowList(row, "data-mail-rule-actions"), state.actions, false)
}

// The list's filters change in the page, as the contacts list's do: the
// rules hide or show, the pills under the search and the Filters button's
// count follow, and the Filters menu stays open. The list keeps them in its
// data-filter-* attributes, which requests send (htmx:configRequest above),
// so a list the server draws again for anything else keeps them. Each
// filter's field in the menu is a selectbox whose hidden input holds it.
var mailRulesFilterFields = {
  folder: { attribute: "data-filter-folder" },
  tags: { attribute: "data-filter-tags", input: "data-mail-rules-filter-tags", list: true },
  accounts: { attribute: "data-filter-accounts", input: "data-mail-rules-filter-accounts", list: true },
  status: { attribute: "data-filter-status", input: "data-mail-rules-filter-status" },
  actions: { attribute: "data-filter-actions", input: "data-mail-rules-filter-actions", list: true },
}

// Set while setMailRulesFilters fills the menu's fields, which would
// otherwise apply them again as they change.
var settingMailRulesFilters = false

// setMailRulesFilters changes the filters named in changes, { tags: [...] }
// and so on, in the list and in the menu's fields, and applies them.
function setMailRulesFilters(changes) {
  var panel = document.getElementById("mail-rules-panel")
  var filters = panel && panel.querySelector("[data-mail-rules-filters]")
  if (!filters) return
  settingMailRulesFilters = true
  try {
    Object.keys(changes).forEach(function (name) {
      var field = mailRulesFilterFields[name]
      if (!field) return
      var value = changes[name]
      filters.setAttribute(field.attribute, field.list ? JSON.stringify(value) : value)
      if (name === "folder" && !value) filters.setAttribute("data-filter-folder-pill", "")
      var input = field.input && filters.querySelector("[" + field.input + "]")
      if (!input) return
      var next = field.list ? value.join(",") : value || (name === "status" ? "any" : "")
      if (input.value === next) return
      input.value = next
      // The selectbox shows what its input holds once told.
      input.dispatchEvent(new Event("input", { bubbles: true }))
    })
  } finally {
    settingMailRulesFilters = false
  }
  filterMailRules()
  syncMailRulesFilterUI(panel)
}

// A pick in the Filters menu applies at once.
document.addEventListener("input", function (e) {
  var input = e.target
  if (settingMailRulesFilters || !input || !input.closest || !input.closest("[data-mail-rules-filter-form]")) return
  var changes = {}
  Object.keys(mailRulesFilterFields).forEach(function (name) {
    var field = mailRulesFilterFields[name]
    if (!field.input || !input.hasAttribute || !input.hasAttribute(field.input)) return
    var values = String(input.value || "").split(",").filter(Boolean)
    changes[name] = field.list ? values : (values[0] === "any" ? "" : values[0] || "")
  })
  if (Object.keys(changes).length) setMailRulesFilters(changes)
})

// syncMailRulesFilterUI shows the filters that are on: a pill for each
// under the search (syncFilterPills, app.js), the Filters button's count,
// and Clear in the menu. Each pill names what its filter shows, as the
// menu's fields name it.
function syncMailRulesFilterUI(panel) {
  var filters = panel && panel.querySelector("[data-mail-rules-filters]")
  if (!filters) return
  var state = mailRulesFilterState(panel)
  var pills = []
  var pill = function (name, text) {
    pills.push({ name: name, text: text, label: goferT("js.settings.rules.filter_remove", { filter: text }) })
  }
  var folderPill = filters.getAttribute("data-filter-folder-pill") || ""
  if (state.folder && folderPill) pill("folder", folderPill)
  if (state.tags.length) pill("tags", goferTn("js.settings.rules.filter_categories", state.tags.length, { categories: state.tags.join(", ") }))
  if (state.accounts.length) {
    var accounts = mailRulesFilterNames(filters, "data-mail-rules-filter-accounts", state.accounts)
    pill("accounts", goferTn("js.settings.rules.filter_accounts", accounts.length, { accounts: accounts.join(", ") }))
  }
  if (state.actions.length) {
    var actions = mailRulesFilterNames(filters, "data-mail-rules-filter-actions", state.actions)
    pill("actions", goferTn("js.settings.rules.filter_actions", actions.length, { actions: actions.join(", ") }))
  }
  if (state.status) pill("status", mailRulesFilterNames(filters, "data-mail-rules-filter-status", [state.status]).join(""))
  var count = pills.length
  var trigger = filters.querySelector("[data-mail-rules-filters-trigger]")
  if (trigger) trigger.setAttribute("data-active", count > 0 ? "true" : "false")
  var badge = filters.querySelector("[data-mail-rules-filter-count]")
  if (badge) {
    badge.textContent = String(count)
    badge.hidden = count === 0
  }
  var clear = filters.querySelector("[data-mail-rules-filters-clear]")
  if (clear) clear.disabled = count === 0
  if (window.goferSyncFilterPills) {
    window.goferSyncFilterPills(panel.querySelector("[data-mail-rules-active-filters]"), panel.querySelector("[data-mail-rules-filter-pill-template]"), pills, {
      remove: "data-mail-rules-filter-remove", key: "data-mail-rules-filter-key", tooltip: "data-mail-rules-filter-tooltip",
    })
  }
}

// mailRulesFilterNames names values of a filter as its field in the menu
// does, in the field's order; a value it doesn't list stays as it is.
function mailRulesFilterNames(filters, attribute, values) {
  var input = filters.querySelector("[" + attribute + "]")
  var container = input && input.closest(".select-container")
  var names = []
  var named = []
  Array.prototype.forEach.call(container ? container.querySelectorAll("[data-tui-selectbox-value]") : [], function (item) {
    var value = item.getAttribute("data-tui-selectbox-value")
    if (values.indexOf(value) < 0 || named.indexOf(value) >= 0) return
    var text = item.querySelector(".select-item-text") || item
    names.push(text.textContent.trim())
    named.push(value)
  })
  values.forEach(function (value) { if (named.indexOf(value) < 0) names.push(value) })
  return names
}

// mailRuleFolders are the folders a rule moves mail into.
function mailRuleFolders(row) {
  return mailRuleRowList(row, "data-mail-rule-folders")
}

// mailRuleTags are a rule's categories.
function mailRuleTags(row) {
  return mailRuleRowList(row, "data-mail-rule-tags")
}

// mailRuleRowList is a list a rule's row carries as JSON in attribute.
function mailRuleRowList(row, attribute) {
  try {
    var list = JSON.parse(row.getAttribute(attribute) || "[]")
    return Array.isArray(list) ? list : []
  } catch (err) {
    return []
  }
}

// keepMailRulesFolderInAddress puts the folder whose rules the list shows
// in the address, or takes it out, so reloading shows the same rules.
function keepMailRulesFolderInAddress(folder) {
  var params = new URLSearchParams(window.location.search)
  if ((params.get("folder") || "") === folder) return
  if (folder) params.set("folder", folder)
  else params.delete("folder")
  var query = params.toString()
  history.replaceState(history.state, "", window.location.pathname + (query ? "?" + query : "") + window.location.hash)
}

// mailRuleRowsShown are the rules the search shows.
function mailRuleRowsShown(panel) {
  return Array.prototype.filter.call(panel.querySelectorAll("[data-mail-rule-row]"), function (row) { return !row.hidden })
}

function mailRuleRowsSelected(panel) {
  return mailRuleRowsShown(panel).filter(function (row) { return mailRuleOrder.selected(row) })
}

// updateMailRuleSelection shows how many rules are selected, with the box
// that selects them all checked, partly checked or not, and offers what
// can be done to them. The bar opens with the first rule selected and
// closes with the last, unless still, as when the list is drawn again with
// rules already selected. Moving them is off while searching, since where
// they would go among the hidden rules can't be seen, and removing
// categories is off when none of them has one.
function updateMailRuleSelection(still) {
  var panel = document.getElementById("mail-rules-panel")
  var bar = panel && panel.querySelector("[data-mail-rules-selection]")
  if (!bar) return
  var shown = mailRuleRowsShown(panel)
  var chosen = shown.filter(function (row) { return mailRuleOrder.selected(row) })
  var selected = chosen.length
  var removeTags = document.querySelector('[data-mail-rules-selection-action="tags-remove"]')
  if (removeTags) removeTags.disabled = !chosen.some(function (row) { return mailRuleTags(row).length > 0 })
  var all = bar.querySelector("[data-mail-rules-select-all]")
  if (all) {
    all.checked = shown.length > 0 && selected === shown.length
    all.indeterminate = selected > 0 && selected < shown.length
  }
  var count = bar.querySelector("[data-mail-rules-selected-count]")
  if (count && selected) count.textContent = goferTn("js.settings.rules.selected", selected)
  showMailRuleSelection(bar, selected > 0, still)
  var list = panel.querySelector("[data-mail-rule-order-list]")
  var searching = !!(list && list.hasAttribute("data-searching"))
  Array.prototype.forEach.call(document.querySelectorAll('[data-mail-rules-selection-action="up"], [data-mail-rules-selection-action="down"]'), function (item) {
    item.disabled = searching
  })
}

document.addEventListener("change", function (e) {
  var box = e.target
  if (!box.matches) return
  if (box.matches("[data-mail-rules-select-all]")) {
    var panel = document.getElementById("mail-rules-panel")
    if (panel) mailRuleRowsShown(panel).forEach(function (row) {
      var each = row.querySelector("[data-mail-rule-select]")
      if (each) each.checked = box.checked
    })
    updateMailRuleSelection()
  } else if (box.matches("[data-mail-rule-select]")) {
    updateMailRuleSelection()
  }
})

document.addEventListener("click", function (e) {
  var target = e.target && e.target.closest ? e.target : null
  var panel = document.getElementById("mail-rules-panel")
  if (!target || !panel) return
  if (target.closest("[data-mail-rules-selection-clear]")) {
    Array.prototype.forEach.call(panel.querySelectorAll("[data-mail-rule-select]"), function (box) { box.checked = false })
    updateMailRuleSelection()
    return
  }
  // A filter's pill turns it off once its exit has played, as the contacts
  // list's do; Clear turns them all off; a rule's category shows the rules
  // in it too.
  var pill = target.closest("[data-mail-rules-filter-remove]")
  if (pill) {
    var removed = pill.getAttribute("data-mail-rules-filter-remove")
    var off = {}
    off[removed] = removed === "folder" || removed === "status" ? "" : []
    if (mailRuleStill()) {
      setMailRulesFilters(off)
      return
    }
    pill.classList.add("mail-active-filter-pill-exiting")
    setTimeout(function () { setMailRulesFilters(off) }, 140)
    return
  }
  if (target.closest("[data-mail-rules-filters-clear]")) {
    setMailRulesFilters({ folder: "", tags: [], accounts: [], status: "", actions: [] })
    return
  }
  var category = target.closest("[data-mail-rule-category-filter]")
  if (category) {
    var tags = mailRulesFilterState(panel).tags
    var tag = category.getAttribute("data-mail-rule-category-filter")
    if (tags.indexOf(tag) < 0) setMailRulesFilters({ tags: tags.concat([tag]) })
    return
  }
  var item = target.closest("[data-mail-rules-selection-action]")
  if (!item || item.disabled) return
  var rows = mailRuleRowsSelected(panel)
  if (!rows.length) return
  var action = item.getAttribute("data-mail-rules-selection-action")
  var list = panel.querySelector("[data-mail-rule-order-list]")
  if (action === "up" || action === "down") {
    if (list) moveOrderSelected(mailRuleOrder, list, action === "up" ? -1 : 1)
  } else if (action === "on" || action === "off") {
    changeSelectedMailRules("enabled", rows, { enabled: action === "on" ? "1" : "" })
  } else if (action === "delete") {
    deleteSelectedMailRules(rows)
  } else if (action === "tags-add" || action === "tags-remove") {
    openMailRuleTagChange(rows, action === "tags-remove")
  } else if (action === "export") {
    exportSelectedMailRules(rows)
  }
})

// exportSelectedMailRules downloads the selected rules as a rules file,
// leaving the page where it is.
function exportSelectedMailRules(rows) {
  var link = document.createElement("a")
  link.href = "/api/settings/rules/export?rule_ids=" + encodeURIComponent(rows.map(mailRuleOrder.id).join(","))
  link.download = ""
  link.hidden = true
  document.body.appendChild(link)
  link.click()
  link.remove()
}

// openMailRuleTagChange opens the dialog that adds categories to the
// selected rules, or with remove, takes some off them.
function openMailRuleTagChange(rows, remove) {
  if (!window.htmx) return
  var query = "rule_ids=" + encodeURIComponent(rows.map(mailRuleOrder.id).join(",")) + (remove ? "&remove=1" : "")
  window.htmx.ajax("GET", "/api/settings/rules/selected/tags?" + query, { target: "#mail-rule-dialog-container", swap: "innerHTML" })
}

// showMailRuleSelection opens or closes the selection bar, folding it as
// the list's rules fold in and out. Changing course midway goes straight
// to where it was headed.
function showMailRuleSelection(bar, open, still) {
  var closing = bar._mailRuleClosing
  if (open) {
    if (closing) {
      bar._mailRuleClosing = null
      closing.cancel()
      bar.style.overflow = ""
    }
    if (!bar.hidden) return
    bar.hidden = false
    if (!still) mailRuleFold(bar, false)
    return
  }
  if (bar.hidden || closing) return
  var fold = still ? null : mailRuleFold(bar, true)
  if (!fold) {
    bar.hidden = true
    return
  }
  bar._mailRuleClosing = fold
  fold.onfinish = function () {
    if (bar._mailRuleClosing !== fold) return
    bar._mailRuleClosing = null
    bar.hidden = true
    fold.cancel()
    bar.style.overflow = ""
  }
}

// changeSelectedMailRules sends a change to the selected rules, which
// shows the list again.
function changeSelectedMailRules(change, rows, values) {
  if (!window.htmx) return
  values = Object.assign({ rule_ids: rows.map(mailRuleOrder.id).join(",") }, values || {})
  window.htmx.ajax("POST", "/api/settings/rules/selected/" + change, { target: "#mail-rules-panel", swap: "outerHTML", values: values })
}

// deleteSelectedMailRules asks first, as deleting one rule does, naming it
// when only one is selected.
function deleteSelectedMailRules(rows) {
  if (typeof window.goferConfirm !== "function") return
  var one = rows.length === 1
  var name = one ? (rows[0].querySelector("[data-mail-rule-name]") || { getAttribute: function () { return "" } }).getAttribute("data-mail-rule-name") : ""
  window.goferConfirm({
    title: one ? goferT("js.settings.rules.delete_title") : goferTn("js.settings.rules.delete_selected_title", rows.length),
    message: one ? goferT("js.settings.rules.delete_message", { rule: name }) : goferT("js.settings.rules.delete_selected_message"),
    confirmLabel: one ? goferT("js.settings.rules.delete") : goferT("js.settings.rules.delete_selected"),
    destructive: true,
  }).then(function (accepted) {
    if (!accepted || !document.getElementById("mail-rules-panel")) return
    var send = function () { changeSelectedMailRules("delete", rows) }
    var folds = rows.map(function (row) { return mailRuleFold(row, true) }).filter(Boolean)
    if (folds.length) folds[folds.length - 1].onfinish = send
    else send()
  })
}

document.addEventListener("input", function (e) {
  if (e.target.matches && e.target.matches("[data-mail-rules-search]")) filterMailRules()
})

// The list drawn again keeps the search (hx-preserve) and its filters (sent
// with each request), and shows only what they let through, unless a rule
// was just added: the search is cleared, so the new rule shows even when it
// doesn't match, as the server clears filters that would hide it.
function searchMailRulesAgain(swap) {
  // The rules selected before stay selected, those still there.
  ;(swap.selected || []).forEach(function (id) {
    var box = document.querySelector('#mail-rules-panel [data-mail-rule-row][data-mail-rule-id="' + cssEscapeSettings(id) + '"] [data-mail-rule-select]')
    if (box) box.checked = true
  })
  var search = document.querySelector("#mail-rules-panel [data-mail-rules-search]")
  if (search && search.value && swap.loaded) {
    var added = Array.prototype.some.call(document.querySelectorAll("#mail-rules-panel [data-mail-rule-row]"), function (row) {
      return swap.rules.indexOf(row.getAttribute("data-mail-rule-id")) < 0
    })
    if (added) search.value = ""
  }
  // A list the server draws again keeps its rules where it draws them; the
  // filters move them only as they change in the page.
  filterMailRules(true, null)
}

document.body.addEventListener("htmx:beforeSwap", function (e) {
  var target = e.detail && e.detail.target
  if (!target || !e.detail.shouldSwap) return
  var elt = e.detail.requestConfig && e.detail.requestConfig.elt
  if (target.id === "mail-rule-dialog-panel") {
    var op = elt && elt.getAttribute && elt.getAttribute("data-mail-rule-row-op")
    var runView = target.querySelector("[data-mail-rule-run]")
    var content = target.closest("[data-tui-dialog-content]")
    mailRuleSwap = {
      panel: true,
      bounds: content ? content.getBoundingClientRect() : null,
      runState: runView ? runView.getAttribute("data-mail-rule-run-state") : "",
      condition: elt && elt.getAttribute && elt.getAttribute("data-mail-rule-add-condition"),
      action: op === "add_action",
      removed: op === "remove_condition" || op === "remove_action",
    }
  } else if (target.id === "mail-rules-panel") {
    var rows = Array.prototype.slice.call(target.querySelectorAll("[data-mail-rule-row]"))
    mailRuleSwap = {
      list: true, loaded: target.hasAttribute("data-mail-rules-panel"), height: target.offsetHeight,
      rules: rows.map(mailRuleOrder.id),
      selected: rows.filter(mailRuleOrder.selected).map(mailRuleOrder.id),
    }
  }
})

document.body.addEventListener("htmx:afterSwap", function () {
  var swap = mailRuleSwap
  mailRuleSwap = null
  if (swap && swap.list) searchMailRulesAgain(swap)
  if (!swap || mailRuleStill()) return
  if (swap.list) {
    // The first load eases from the loading shape to the list, which
    // fades in, as the app's panels do.
    if (!swap.loaded) {
      var list = document.getElementById("mail-rules-panel")
      if (!list) return
      var height = list.offsetHeight
      if (Math.abs(height - swap.height) > 1) {
        list.style.overflow = "hidden"
        var grow = list.animate([{ height: swap.height + "px" }, { height: height + "px" }], mailRuleMotion)
        grow.onfinish = grow.oncancel = function () { list.style.overflow = "" }
      }
      list.animate([{ opacity: 0, transform: "translateY(5px)" }, { opacity: 1, transform: "translateY(0)" }], { duration: 180, easing: "ease-out" })
      return
    }
    document.querySelectorAll("#mail-rules-panel [data-mail-rule-row]").forEach(function (row) {
      if (swap.rules.indexOf(row.getAttribute("data-mail-rule-id")) < 0) mailRuleFold(row, false)
    })
    return
  }
  var panel = document.getElementById("mail-rule-dialog-panel")
  if (!panel) return
  var added = null
  if (swap.condition === "-1") {
    var groups = panel.querySelectorAll("[data-mail-rule-condition-group]")
    added = groups[groups.length - 1]
    var badge = added && added.previousElementSibling
    if (badge && badge.hasAttribute("data-mail-rule-or")) mailRuleFold(badge, false)
  } else if (swap.condition !== null && swap.condition !== undefined) {
    var rows = panel.querySelectorAll('[data-mail-rule-condition-group="' + swap.condition + '"] [data-mail-rule-condition]')
    added = rows[rows.length - 1]
  } else if (swap.action) {
    var actions = panel.querySelectorAll("[data-mail-rule-action]")
    added = actions[actions.length - 1]
  }
  if (added) {
    mailRuleFold(added, false)
    return
  }
  // A removal has already shrunk away. Anything else that changes the
  // dialog's height eases the dialog to it; what is in it is left alone.
  var content = panel.closest("[data-tui-dialog-content]")
  if (!swap.removed && content && swap.bounds) {
    // A resize still running reports its own height; stop it first, so the
    // new one measures the real height and carries on from where the
    // dialog is.
    if (content._mailRuleResize) content._mailRuleResize.cancel()
    var height = content.offsetHeight
    if (Math.abs(height - swap.bounds.height) >= 1) {
      var resize = content.animate([{ height: swap.bounds.height + "px" }, { height: height + "px" }], mailRuleMotion)
      content._mailRuleResize = resize
      resize.onfinish = resize.oncancel = function () { if (content._mailRuleResize === resize) content._mailRuleResize = null }
    }
  }
  // A run that moved on shows its new state as the app's sections come in.
  // A new count fades its progress in by itself, once it takes a while.
  var runView = panel.querySelector("[data-mail-rule-run]")
  var runState = runView && runView.getAttribute("data-mail-rule-run-state")
  var status = runView && runView.querySelector("[data-mail-rule-run-status]")
  if (status && swap.runState && runState !== swap.runState && runState !== "counting") {
    status.animate([{ opacity: 0, transform: "translateY(5px)" }, { opacity: 1, transform: "translateY(0)" }], { duration: 180, easing: "ease-out" })
  }
})

// A rule run by hand counts, then changes mail, in the background. Its
// progress arrives as events: the open run dialog moves its bar and counts,
// and is drawn again when the run's state changes. A run that ends while
// its dialog is closed says so in a toast. The newest event of each run is
// kept, for a dialog drawn after it arrived.
var mailRuleRunLatest = {}

// mailRuleRunView is the open run dialog of a job; drawn says a dialog that
// was just drawn counts too, though it opens a moment later.
function mailRuleRunView(job, drawn) {
  var view = document.querySelector('#mail-rule-dialog-panel [data-mail-rule-run="' + cssEscapeSettings(job) + '"]')
  var dialog = view && view.closest("dialog")
  return view && dialog && (dialog.open || drawn) ? view : null
}

function showMailRuleRun(run, drawn) {
  var view = mailRuleRunView(run.job, drawn)
  if (!view) return false
  // The dialog may already show a newer state than this report.
  if (Number(run.seq) <= Number(view.getAttribute("data-mail-rule-run-seq"))) return true
  view.setAttribute("data-mail-rule-run-seq", String(run.seq))
  if (view.getAttribute("data-mail-rule-run-state") !== run.state) {
    if (window.htmx) window.htmx.ajax("GET", "/api/settings/rule-runs/" + encodeURIComponent(run.job), { target: "#mail-rule-dialog-panel", swap: "outerHTML" })
    return true
  }
  var bar = view.querySelector("[data-mail-rule-run-progress]")
  if (bar) {
    var value = run.state === "running" ? run.processed : run.scanned
    var max = run.state === "running" ? run.matches : run.total
    bar.setAttribute("aria-valuemax", String(Math.max(max, 1)))
    bar.setAttribute("aria-valuenow", String(value))
    var indicator = bar.querySelector("[data-tui-progress-indicator]")
    if (indicator) indicator.style.width = (max > 0 ? Math.min(100, value * 100 / max) : 0) + "%"
  }
  view.querySelectorAll("[data-mail-rule-run-field]").forEach(function (field) {
    var n = Number(run[field.getAttribute("data-mail-rule-run-field")]) || 0
    field.textContent = goferNumber(n)
  })
  return true
}

document.addEventListener("gofer:mail-rule-run", function (e) {
  var run = e.detail
  mailRuleRunLatest[run.job] = run
  if (showMailRuleRun(run)) return
  if (run.state === "done") {
    showGoferToast({ id: "mail-rule-run-" + run.job, title: goferT("js.settings.rules.run_finished", { rule: run.rule_name }), description: run.notice, variant: "success", icon: "success", position: "bottom-right", duration: 8000, dismissible: true })
  } else if (run.state === "error") {
    showGoferToast({ id: "mail-rule-run-" + run.job, title: goferT("js.settings.rules.run_stopped", { rule: run.rule_name }), description: run.error, variant: "error", icon: "error", position: "bottom-right", duration: 8000, dismissible: true })
  }
})

document.body.addEventListener("htmx:afterSettle", function () {
  var view = document.querySelector("#mail-rule-dialog-panel [data-mail-rule-run]")
  var run = view && mailRuleRunLatest[view.getAttribute("data-mail-rule-run")]
  if (run) showMailRuleRun(run, true)
})

// The rules' activity opens once loaded. Clearing it asks first.
document.addEventListener("htmx:afterSettle", function (e) {
  if (e.target && e.target.querySelector && e.target.querySelector("#mail-rule-activity-dialog") && window.tui && window.tui.dialog) {
    setTimeout(function () { window.tui.dialog.open("mail-rule-activity-dialog") }, 20)
  }
})

document.addEventListener("click", function (e) {
  var button = e.target.closest && e.target.closest("[data-mail-rule-activity-clear]")
  if (!button || typeof window.goferConfirm !== "function" || !window.htmx) return
  e.preventDefault()
  window.goferConfirm({
    title: goferT("js.settings.rules.clear_title"),
    message: goferT("js.settings.rules.clear_message"),
    confirmLabel: goferT("js.settings.rules.clear"),
    destructive: true,
  }).then(function (accepted) {
    if (!accepted || !document.getElementById("mail-rule-activity-list")) return
    window.htmx.ajax("POST", button.getAttribute("data-mail-rule-activity-clear"), { target: "#mail-rule-activity-list", swap: "outerHTML" })
  })
})

// Deleting a rule asks first.
document.addEventListener("click", function (e) {
  var button = e.target.closest && e.target.closest("[data-mail-rule-delete]")
  if (!button || typeof window.goferConfirm !== "function" || !window.htmx) return
  e.preventDefault()
  window.goferConfirm({
    title: goferT("js.settings.rules.delete_title"),
    message: goferT("js.settings.rules.delete_message", { rule: button.getAttribute("data-mail-rule-name") }),
    confirmLabel: goferT("js.settings.rules.delete"),
    destructive: true,
  }).then(function (accepted) {
    if (!accepted || !document.getElementById("mail-rules-panel")) return
    var row = button.closest("[data-mail-rule-row]")
    var fold = mailRuleFold(row, true)
    var remove = function () { window.htmx.ajax("DELETE", button.getAttribute("data-mail-rule-delete"), { target: "#mail-rules-panel", swap: "outerHTML" }) }
    if (fold) fold.onfinish = remove
    else remove()
  })
})

// A rule's form is shown again when a choice that others depend on changes,
// such as the account its folders come from.
function setupMailRuleForm() {
  if (setupMailRuleForm.ready) return
  setupMailRuleForm.ready = true
  // "All accounts" stands alone: choosing it clears the accounts chosen,
  // choosing an account clears it, and choosing none goes back to it.
  document.addEventListener("change", function (e) {
    var input = e.target
    if (!input.matches || !input.matches("[data-mail-rule-accounts]")) return
    var values = input.value.split(",").filter(Boolean)
    var before = (input._mailRuleAccounts != null ? input._mailRuleAccounts : input.getAttribute("value") || "").split(",")
    var next = values
    if (!values.length || (values.indexOf("all") >= 0 && before.indexOf("all") < 0)) next = ["all"]
    else if (values.indexOf("all") >= 0 && values.length > 1) next = values.filter(function (v) { return v !== "all" })
    input._mailRuleAccounts = next.join(",")
    if (input.value !== input._mailRuleAccounts) input.value = input._mailRuleAccounts
    input._mailRuleAccountsChanged = true
  })
  // The accounts a rule is for decide the folders its conditions can test,
  // so the form is drawn again once the accounts list closes after a
  // change. Drawing it at each pick would close the list while choosing.
  document.addEventListener("toggle", function (e) {
    if (e.newState !== "closed" || !e.target.matches || !e.target.matches("[data-tui-selectbox-content]") || !window.htmx) return
    var input = document.querySelector("[data-mail-rule-form-body] [data-mail-rule-accounts]")
    if (!input || !input._mailRuleAccountsChanged) return
    input._mailRuleAccountsChanged = false
    window.htmx.trigger(input.closest("[data-mail-rule-form-body]"), "mail-rule-rerender")
  }, true)
  document.addEventListener("change", function (e) {
    var input = e.target
    if (!input.matches || !input.matches("[data-mail-rule-rerender]") || !window.htmx) return
    var body = input.closest("[data-mail-rule-form-body]")
    if (body) window.htmx.trigger(body, "mail-rule-rerender")
  })
}

function sanitizeSignatureStyle(style) {
  style = style || ""
  if (/expression\s*\(|javascript\s*:|behavior\s*:|-moz-binding\s*:|url\s*\(/i.test(style)) return ""
  return style
}

function sanitizeSignatureHTML(raw) {
  var doc
  try {
    doc = new DOMParser().parseFromString(raw || "", "text/html")
  } catch (err) {
    doc = document.implementation.createHTMLDocument("")
    doc.body.innerHTML = raw || ""
  }

  var allowed = { A: true, B: true, BIG: true, BLOCKQUOTE: true, BR: true, CENTER: true, CODE: true, COL: true, COLGROUP: true, DIV: true, EM: true, FONT: true, H1: true, H2: true, H3: true, H4: true, H5: true, H6: true, HR: true, I: true, IMG: true, LI: true, OL: true, P: true, PRE: true, S: true, SMALL: true, SPAN: true, STRIKE: true, STRONG: true, SUB: true, SUP: true, TABLE: true, TBODY: true, TD: true, TFOOT: true, TH: true, THEAD: true, TR: true, U: true, UL: true }
  var blocked = doc.body.querySelectorAll("script, style, head, title, iframe, object, embed, form, meta, link")
  for (var b = 0; b < blocked.length; b++) blocked[b].remove()

  var walker = doc.createTreeWalker(doc.body, NodeFilter.SHOW_ELEMENT)
  var nodes = []
  while (walker.nextNode()) nodes.push(walker.currentNode)
  for (var n = nodes.length - 1; n >= 0; n--) {
    var node = nodes[n]
    var tag = node.tagName
    if (!allowed[tag]) {
      var parent = node.parentNode
      while (node.firstChild) parent.insertBefore(node.firstChild, node)
      parent.removeChild(node)
      continue
    }
    for (var a = node.attributes.length - 1; a >= 0; a--) {
      var attr = node.attributes[a]
      var name = attr.name.toLowerCase()
      if (name.indexOf("on") === 0 || name === "class") {
        node.removeAttribute(attr.name)
        continue
      }
      if (name === "style") {
        var safeStyle = sanitizeSignatureStyle(attr.value)
        if (safeStyle) node.setAttribute("style", safeStyle)
        else node.removeAttribute(attr.name)
        continue
      }
      var globalAllowed = { align: true, alt: true, bgcolor: true, border: true, cellpadding: true, cellspacing: true, colspan: true, dir: true, height: true, lang: true, role: true, rowspan: true, title: true, valign: true, width: true }
      if (tag === "A") {
        if (name !== "href" && name !== "target" && name !== "rel" && !globalAllowed[name]) node.removeAttribute(attr.name)
      } else if (tag === "IMG") {
        var imageAllowed = { src: true, alt: true, title: true, width: true, height: true, style: true, "data-remote-src": true }
        if (!imageAllowed[name]) node.removeAttribute(attr.name)
      } else if (!globalAllowed[name]) {
        node.removeAttribute(attr.name)
      }
    }
    if (tag === "A") {
      var href = _safeLinkHref(node.getAttribute("href"))
      if (href) node.setAttribute("href", href)
      else node.removeAttribute("href")
      node.setAttribute("rel", "noopener noreferrer")
      if (href && href.charAt(0) !== "#") node.setAttribute("target", "_blank")
    } else if (tag === "IMG") {
      var src = node.getAttribute("src") || node.getAttribute("data-remote-src") || ""
      if (!/^(cid:|https?:|\/api\/attachments\/|\/api\/inline-content\/|\/compose\/attachments\/|data:image\/(png|jpe?g|gif|webp|bmp|svg\+xml)[;,])/i.test(src)) {
        node.remove()
        continue
      }
      if (!node.getAttribute("src")) node.setAttribute("src", src)
    }
  }
  return doc.body.innerHTML
}

function setSignatureModeButtonState(form, mode) {
  var buttons = form.querySelectorAll("[data-signature-mode-button]")
  for (var i = 0; i < buttons.length; i++) {
    var active = buttons[i].getAttribute("data-signature-mode-button") === mode
    buttons[i].classList.toggle("text-foreground", active)
    buttons[i].classList.toggle("bg-card", active)
    buttons[i].classList.toggle("shadow-sm", active)
    buttons[i].classList.toggle("text-muted-foreground", !active)
  }
}

function applySignatureSource(form) {
  var editor = form && form.querySelector("[data-signature-editor]")
  var source = form && form.querySelector("[data-signature-source]")
  var html = form && form.querySelector("[data-signature-html]")
  if (!editor || !source) return ""
  var sanitized = sanitizeSignatureHTML(source.value || "")
  editor.innerHTML = sanitized
  source.value = sanitized
  if (html) html.value = sanitized
  return sanitized
}

// The Markdown tab writes the signature as text. Its own images, kept in
// the signature as data: addresses, show there as short references,
// ![logo](image-1), kept aside in form._signatureImages with their size and
// put back when the Markdown is turned into HTML or saved. An image with a
// size is kept in the Markdown as an <img> tag, as Markdown's own images
// have none and a signature's logo is most often shown smaller than it is.

// signatureImageName is a short reference for an image, the same one for
// the same image and size.
function signatureImageName(form, image) {
  var images = form._signatureImages || (form._signatureImages = {})
  for (var name in images) {
    if (images[name].src === image.src && images[name].width === image.width && images[name].height === image.height) return name
  }
  var next = "image-" + (Object.keys(images).length + 1)
  images[next] = image
  return next
}

function _signatureImageAttribute(tag, name) {
  var match = new RegExp("\\s" + name + "\\s*=\\s*(?:\"([^\"]*)\"|'([^']*)'|([^\\s>]+))", "i").exec(tag)
  if (!match) return ""
  var value = match[1] != null ? match[1] : match[2] != null ? match[2] : match[3]
  var decoder = document.createElement("textarea")
  decoder.innerHTML = value
  return decoder.value
}

// signatureImageMarkdown writes an image in Markdown: as Markdown's own
// image, or with a size as an <img> tag. alt is Markdown already.
function signatureImageMarkdown(alt, src, width, height) {
  if (!width && !height) return "![" + alt + "](" + _composeMarkdownURL(src) + ")"
  var attrs = ' src="' + _escapeComposeHTML(src) + '" alt="' + _escapeComposeHTML(alt.replace(/\\(.)/g, "$1")) + '"'
  if (width) attrs += ' width="' + _escapeComposeHTML(width) + '"'
  if (height) attrs += ' height="' + _escapeComposeHTML(height) + '"'
  return "<img" + attrs + ">"
}

// signatureMarkdownShort writes a signature's full Markdown with its images
// as short references.
function signatureMarkdownShort(form, markdown) {
  form._signatureImages = {}
  return String(markdown || "")
    .replace(/!\[((?:\\.|[^\]\\])*)\]\((data:image\/[^)\s]+)\)/g, function (match, alt, src) {
      // The address as written before _composeMarkdownURL wrote it.
      src = src.replace(/%20/g, " ").replace(/%28/g, "(").replace(/%29/g, ")")
      return "![" + alt + "](" + signatureImageName(form, { src: src, width: "", height: "" }) + ")"
    })
    .replace(/<img\b[^>]*>/gi, function (tag) {
      var src = _signatureImageAttribute(tag, "src")
      if (!/^data:image\//i.test(src)) return tag
      var name = signatureImageName(form, { src: src, width: _signatureImageAttribute(tag, "width"), height: _signatureImageAttribute(tag, "height") })
      return "![" + _composeMarkdownText(_signatureImageAttribute(tag, "alt")) + "](" + name + ")"
    })
}

// signatureMarkdownFull puts the images back in for their short references.
function signatureMarkdownFull(form, text) {
  var images = form._signatureImages || {}
  return String(text || "").replace(/!\[((?:\\.|[^\]\\])*)\]\((image-\d+)\)/g, function (match, alt, name) {
    var image = images[name]
    return image ? signatureImageMarkdown(alt, image.src, image.width, image.height) : match
  })
}

// signatureMarkdownFromHTML writes a signature's HTML as its full Markdown,
// its images with their sizes.
function signatureMarkdownFromHTML(html) {
  var template = document.createElement("template")
  template.innerHTML = html || ""
  var sizes = {}
  template.content.querySelectorAll("img").forEach(function (img) {
    var width = img.getAttribute("width") || (/^\s*(\d+)px\s*$/.exec(img.style.width || "") || [])[1] || ""
    var height = img.getAttribute("height") || (/^\s*(\d+)px\s*$/.exec(img.style.height || "") || [])[1] || ""
    sizes[img.getAttribute("src") || img.getAttribute("data-remote-src") || ""] = { width: width, height: height }
  })
  var sized = function (alt, src) {
    var size = sizes[src] || {}
    return signatureImageMarkdown(alt, src, size.width, size.height)
  }
  return _composeHTMLMarkdown(html)
    // The converter writes a data: image by the Content-ID compose sends it
    // under; a signature keeps the image itself.
    .replace(/!\[((?:\\.|[^\]\\])*)\]\(cid:([^)\s]+)\)/g, function (match, alt, cid) {
      var image = _composeMarkdownPendingImages[cid]
      return image ? sized(alt, image.src) : match
    })
    .replace(/!\[((?:\\.|[^\]\\])*)\]\((https?:[^)\s]+)\)/g, function (match, alt, src) {
      return sized(alt, src.replace(/%20/g, " ").replace(/%28/g, "(").replace(/%29/g, ")"))
    })
}

// signatureLosesMarkdownFormatting says whether Markdown would drop part of
// a signature's look: colors, text sizes, alignment, indents. Its images
// stay, with their sizes.
function signatureLosesMarkdownFormatting(html) {
  var template = document.createElement("template")
  template.innerHTML = html || ""
  var kept = /^(TABLE|TBODY|THEAD|TFOOT|TR|TD|TH|IMG)$/
  var styled = Array.prototype.some.call(template.content.querySelectorAll("[style],[align]"), function (el) {
    var checklist = el.tagName === "LI" && !el.hasAttribute("align") && /^\s*list-style-type\s*:\s*none\s*;?\s*$/i.test(el.getAttribute("style") || "")
    return !kept.test(el.tagName) && !checklist
  })
  return styled || !!template.content.querySelector("font,mark,sub,sup")
}

function signatureEditorMode(form) {
  var markdown = form.querySelector("[data-signature-markdown]")
  var source = form.querySelector("[data-signature-source]")
  if (markdown && !markdown.classList.contains("hidden")) return "markdown"
  if (source && !source.classList.contains("hidden")) return "source"
  return "visual"
}

// showSignatureMarkdown shows the Markdown tab with a signature's full
// Markdown.
function showSignatureMarkdown(form, markdown, noFocus) {
  var box = form.querySelector("[data-signature-markdown]")
  if (!box) return
  box.value = signatureMarkdownShort(form, markdown)
  form.querySelector("[data-signature-editor]").classList.add("hidden")
  form.querySelector("[data-signature-source]").classList.add("hidden")
  box.classList.remove("hidden")
  setSignatureModeButtonState(form, "markdown")
  if (!noFocus) box.focus()
}

// addSignatureMarkdownImages puts images pasted or dropped in the Markdown
// tab in the signature, each as a line naming it, where the caret is. It
// says whether there were images to put in.
function addSignatureMarkdownImages(box, files) {
  var form = box.closest("[data-signature-form]")
  var images = Array.prototype.filter.call(files || [], function (file) { return /^image\/(png|jpe?g|gif|webp|bmp|svg\+xml)$/i.test(file.type) })
  if (!form || !images.length) return false
  images.forEach(function (file) {
    var reader = new FileReader()
    reader.onload = function () {
      var name = signatureImageName(form, { src: String(reader.result || ""), width: "", height: "" })
      box.focus()
      // Typed in, so undo takes it back and the signature saves.
      document.execCommand("insertText", false, "![" + _composeMarkdownText(file.name.replace(/\.[^.]*$/, "")) + "](" + name + ")")
    }
    reader.readAsDataURL(file)
  })
  return true
}

// hideSignatureMarkdown leaves the Markdown tab without turning its text
// into HTML, for another signature taking its place.
function hideSignatureMarkdown(form) {
  var box = form && form.querySelector("[data-signature-markdown]")
  if (!box) return
  box.value = ""
  box.classList.add("hidden")
  form._signatureImages = {}
}

// setSignatureEditorMode shows the rendered editor, the HTML source or the
// Markdown. Leaving Markdown, the server turns it into the HTML it is saved
// as; going to it from a signature with colors or sizes asks first. It
// moves focus to the one shown unless noFocus is set.
function setSignatureEditorMode(form, mode, noFocus) {
  var editor = form && form.querySelector("[data-signature-editor]")
  var source = form && form.querySelector("[data-signature-source]")
  var html = form && form.querySelector("[data-signature-html]")
  var markdown = form && form.querySelector("[data-signature-markdown]")
  if (!editor || !source) return
  var from = signatureEditorMode(form)
  if (form._signatureSwitching || (from === "markdown" && mode === "markdown")) return
  if (from === "markdown") {
    form._signatureSwitching = true
    _renderComposeMarkdown(signatureMarkdownFull(form, markdown.value)).then(function (rendered) {
      var clean = sanitizeSignatureHTML(rendered)
      editor.innerHTML = clean
      source.value = clean
      if (html) html.value = clean
      hideSignatureMarkdown(form)
      setSignatureEditorMode(form, mode, noFocus)
    }).catch(_showComposeMarkdownError).then(function () {
      form._signatureSwitching = false
    })
    return
  }
  if (mode === "markdown") {
    if (!markdown) return
    var current = from === "source" ? sanitizeSignatureHTML(source.value || "") : editor.innerHTML
    var go = function () { showSignatureMarkdown(form, signatureMarkdownFromHTML(current), noFocus) }
    if (!signatureLosesMarkdownFormatting(current)) {
      go()
      return
    }
    window.goferConfirm({
      title: goferT("js.compose.markdown.title"),
      message: goferT("js.settings.signature.markdown_message"),
      confirmLabel: goferT("js.compose.markdown.confirm"),
      cancelLabel: goferT("js.compose.markdown.cancel"),
    }).then(function (ok) {
      if (ok) go()
    })
    return
  }
  if (mode === "source") {
    syncSignatureEditor(editor)
    source.value = (html && html.value) || editor.innerHTML || ""
    editor.classList.add("hidden")
    source.classList.remove("hidden")
    setSignatureModeButtonState(form, "source")
    if (!noFocus) source.focus()
    return
  }
  applySignatureSource(form)
  source.classList.add("hidden")
  editor.classList.remove("hidden")
  setSignatureModeButtonState(form, "visual")
  if (!noFocus) editor.focus()
}

function resetSignatureEditorMode(form, noFocus) {
  var source = form && form.querySelector("[data-signature-source]")
  if (source) source.value = ""
  hideSignatureMarkdown(form)
  setSignatureEditorMode(form, "visual", noFocus)
}

function syncSignatureEditor(editor) {
  var form = editor && editor.closest ? editor.closest("[data-signature-form]") : null
  var html = form && form.querySelector("[data-signature-html]")
  var source = form && form.querySelector("[data-signature-source]")
  if (html) html.value = editor.innerHTML
  if (source && source.classList.contains("hidden")) source.value = editor.innerHTML
}

function setupAccountSignaturesDialog(root) {
  var managers = (root || document).querySelectorAll("[data-account-signatures-manager]")
  for (var m = 0; m < managers.length; m++) setupAccountSignaturesManager(managers[m])
}

// setupAccountSignaturesManager wires a signatures dialog. Everything saves
// by itself: the signature being edited a moment after typing stops, and an
// account's choices as soon as one changes. The footer's status line says
// "Changes save automatically" until a save succeeds or fails. A save takes
// a moment, so there's no "Saving…" to flicker before "Saved".
function setupAccountSignaturesManager(manager) {
  if (!manager || manager.dataset.signatureManagerReady === "1") return
  manager.dataset.signatureManagerReady = "1"

  var accountId = manager.getAttribute("data-account-id")
  var refreshURL = manager.getAttribute("data-refresh-url") || (accountId ? "/api/accounts/" + encodeURIComponent(accountId) + "/signatures/manage" : "/settings/compose-display")
  var refreshTarget = manager.getAttribute("data-refresh-target") || "#edit-account-container"
  var refreshSwap = manager.getAttribute("data-refresh-swap") || (refreshTarget === "#edit-account-container" ? "innerHTML" : "outerHTML")
  var form = manager.querySelector("[data-signature-form]")
  var editor = manager.querySelector("[data-signature-editor]")
  var deleteButton = manager.querySelector("[data-signature-delete-current]")
  var dialogStatus = manager.querySelector("[data-signatures-status]")
  var idleStatus = dialogStatus ? dialogStatus.textContent : ""
  var statusTimer = null

  // A signature saves this long after the last keystroke, so typing doesn't
  // send a request per key.
  var SAVE_DELAY_MS = 600
  // How long the status line's old text takes to slide out; matches the
  // transition in input.css.
  var STATUS_SWAP_MS = 150

  // Shows text in the footer's status line in place of the note. The old
  // text slides out and the new one in; a "success" tone colors it, and
  // settle brings the note back after a moment, sliding the same way.
  var swapTimer = null
  function showStatus(text, settle, tone) {
    if (!dialogStatus) return
    text = text || idleStatus
    tone = tone || ""
    if (statusTimer) clearTimeout(statusTimer)
    statusTimer = null
    if (swapTimer) clearTimeout(swapTimer)
    swapTimer = null
    var settleLater = function () {
      if (settle) statusTimer = setTimeout(function () { showStatus(idleStatus) }, 2000)
    }
    if (dialogStatus.textContent === text && (dialogStatus.getAttribute("data-status-tone") || "") === tone) {
      dialogStatus.removeAttribute("data-status-swap")
      settleLater()
      return
    }
    dialogStatus.setAttribute("data-status-swap", "out")
    swapTimer = setTimeout(function () {
      swapTimer = null
      dialogStatus.textContent = text
      if (tone) dialogStatus.setAttribute("data-status-tone", tone)
      else dialogStatus.removeAttribute("data-status-tone")
      // Starts below, then moves up into place.
      dialogStatus.setAttribute("data-status-swap", "in")
      void dialogStatus.offsetWidth
      dialogStatus.removeAttribute("data-status-swap")
      settleLater()
    }, STATUS_SWAP_MS)
  }

  function field(selector) {
    return form ? form.querySelector(selector) : null
  }

  function signatureRowByID(id) {
    var rows = manager.querySelectorAll("[data-signature-row]")
    for (var i = 0; i < rows.length; i++) {
      if (rows[i].getAttribute("data-signature-row") === id) return rows[i]
    }
    return null
  }

  // Marks the list row of the signature in the editor, or "New signature"
  // while it has no id yet, and lets Delete act only on a saved signature.
  function markCurrentSignature() {
    var items = manager.querySelectorAll("[data-signature-row], [data-signature-new]")
    for (var i = 0; i < items.length; i++) {
      var isCurrent = draft.id ? items[i].getAttribute("data-signature-row") === draft.id : items[i].hasAttribute("data-signature-new")
      items[i].setAttribute("aria-current", isCurrent ? "true" : "false")
    }
    if (deleteButton) deleteButton.disabled = !draft.id
  }

  // The signature in the editor. A new one has no id until its first save;
  // later saves of it use the id that save got, even if they were queued
  // before it came back.
  var draft = { id: "", name: "" }
  var saveTimer = null
  var signatureDirty = false
  var saveChain = Promise.resolve()

  function loadSignatureRow(row, focus) {
    if (!form || !row) return
    var nextHTML = row.getAttribute("data-signature-row-html") || ""
    draft = { id: row.getAttribute("data-signature-row") || "", name: row.getAttribute("data-signature-row-name") || "" }
    if (field("[data-signature-id]")) field("[data-signature-id]").value = draft.id
    if (field("[data-signature-name]")) field("[data-signature-name]").value = draft.name
    if (editor) editor.innerHTML = nextHTML
    if (field("[data-signature-html]")) field("[data-signature-html]").value = nextHTML
    if (field("[data-signature-source]")) field("[data-signature-source]").value = nextHTML
    hideSignatureMarkdown(form)
    setSignatureEditorMode(form, "visual", !focus)
    // A signature written in Markdown opens in Markdown.
    if (row.hasAttribute("data-signature-row-markdown")) showSignatureMarkdown(form, row.getAttribute("data-signature-row-markdown"), !focus)
    markCurrentSignature()
  }

  function resetSignatureForm(focus) {
    if (!form) return
    draft = { id: "", name: "" }
    if (field("[data-signature-id]")) field("[data-signature-id]").value = ""
    if (field("[data-signature-name]")) field("[data-signature-name]").value = ""
    if (field("[data-signature-html]")) field("[data-signature-html]").value = ""
    if (editor) editor.innerHTML = ""
    resetSignatureEditorMode(form, true)
    markCurrentSignature()
    if (focus && field("[data-signature-name]")) field("[data-signature-name]").focus()
  }

  // What the editor holds right now. HTML typed in the source view is
  // cleaned for sending without being written back, so the cursor stays put.
  // In Markdown, it is the Markdown, which the server makes the HTML of.
  function signaturePayload() {
    var source = field("[data-signature-source]")
    var markdown = field("[data-signature-markdown]")
    var name = field("[data-signature-name]")
    if (markdown && !markdown.classList.contains("hidden")) {
      return { draft: draft, name: name ? name.value : "", html: "", markdown: signatureMarkdownFull(form, markdown.value).trim() }
    }
    var html = ""
    if (source && !source.classList.contains("hidden")) html = sanitizeSignatureHTML(source.value || "")
    else if (editor) {
      syncSignatureEditor(editor)
      html = editor.innerHTML || ""
    }
    return { draft: draft, name: name ? name.value : "", html: html }
  }

  function signatureIsComplete(payload) {
    if (payload.markdown != null) return payload.name.trim() !== "" && payload.markdown !== ""
    var text = payload.html.replace(/<[^>]*>/g, "").replace(/&nbsp;/g, " ").trim()
    return payload.name.trim() !== "" && (text !== "" || /<img\b/i.test(payload.html))
  }

  function postForm(url, params, failText) {
    return fetch(url, {
      method: "POST",
      headers: { "Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json" },
      body: params.toString()
    }).then(function (r) {
      if (!r.ok) return r.json().catch(function () { return {} }).then(function (body) { throw new Error(body.error || failText) })
      return r.json()
    })
  }

  function sendSignature(payload) {
    var target = payload.draft
    var params = new URLSearchParams()
    params.set("id", target.id)
    params.set("name", payload.name)
    if (payload.markdown != null) {
      params.set("format", "markdown")
      params.set("text_body", payload.markdown)
    } else {
      params.set("html_body", payload.html)
    }
    return postForm("/api/signatures", params, goferT("js.settings.signature.save_failed")).then(function (saved) {
      saved = saved || {}
      var added = !target.id
      var renamed = !added && target.name !== saved.name
      target.id = saved.id || target.id
      target.name = saved.name || payload.name
      if (target === draft) {
        if (field("[data-signature-id]")) field("[data-signature-id]").value = target.id
        markCurrentSignature()
      }
      var row = signatureRowByID(target.id)
      if (row) {
        row.setAttribute("data-signature-row-name", target.name)
        row.setAttribute("data-signature-row-html", saved.html_body != null ? saved.html_body : payload.html)
        if (saved.format === "markdown") row.setAttribute("data-signature-row-markdown", saved.text_body || "")
        else row.removeAttribute("data-signature-row-markdown")
      }
      showStatus(goferT("js.settings.status.saved"), true, "success")
      if (added || renamed) return refreshRegions()
    }).catch(function (err) {
      showStatus(err && err.message ? err.message : goferT("js.settings.signature.save_failed"), false, "error")
    })
  }

  // Saves what's in the editor now, if it changed: right away when called,
  // after the delay when typing schedules it. Saves go out one at a time.
  function flushSignatureSave() {
    if (saveTimer) clearTimeout(saveTimer)
    saveTimer = null
    if (!signatureDirty) return saveChain
    signatureDirty = false
    var payload = signaturePayload()
    if (!signatureIsComplete(payload)) {
      showStatus(goferT("js.settings.signature.incomplete"))
      return saveChain
    }
    saveChain = saveChain.then(function () { return sendSignature(payload) })
    return saveChain
  }

  function scheduleSignatureSave() {
    signatureDirty = true
    if (saveTimer) clearTimeout(saveTimer)
    saveTimer = setTimeout(flushSignatureSave, SAVE_DELAY_MS)
  }

  // A signature added or renamed shows up in the list and in the accounts'
  // choices. Only those two parts are swapped for the server's, so the
  // editor being typed in is left alone and the Accounts tab stays on the
  // account it was showing.
  function refreshRegions() {
    var accountInput = manager.querySelector("input[data-signature-account-select]")
    var url = refreshURL + (refreshURL.indexOf("?") >= 0 ? "&" : "?") + "account=" + encodeURIComponent(accountInput ? accountInput.value : "")
    return fetch(url, { headers: { "Accept": "text/html" } }).then(function (r) {
      if (!r.ok) throw new Error(goferT("js.settings.signature.save_failed"))
      return r.text()
    }).then(function (html) {
      var doc = new DOMParser().parseFromString(html, "text/html")
      var regions = ["[data-signature-list-region]", "[data-signature-accounts-region]"]
      for (var i = 0; i < regions.length; i++) {
        var from = doc.querySelector(regions[i])
        var to = manager.querySelector(regions[i])
        if (from && to) to.innerHTML = from.innerHTML
      }
      markCurrentSignature()
      syncAccountSignaturePanels()
    })
  }

  function syncAccountSignaturePanels() {
    var accountSelect = manager.querySelector("input[data-signature-account-select]")
    var settingsForms = manager.querySelectorAll("[data-account-signature-settings]")
    if (!accountSelect) return
    var selected = accountSelect.value || (settingsForms[0] && settingsForms[0].getAttribute("data-account-id")) || ""
    var accountSelectRoot = accountSelect.closest ? accountSelect.closest(".select-container") : null
    var accountItems = accountSelectRoot ? accountSelectRoot.querySelectorAll("[data-tui-selectbox-value]") : []
    var selectedItem = null
    for (var itemIndex = 0; itemIndex < accountItems.length; itemIndex++) {
      if (accountItems[itemIndex].getAttribute("data-tui-selectbox-value") === selected) {
        selectedItem = accountItems[itemIndex]
        break
      }
    }
    var marker = manager.querySelector("[data-signature-account-marker]")
    var markerSource = selectedItem && selectedItem.querySelector("[data-signature-account-marker-source]")
    if (marker && markerSource) marker.setAttribute("style", markerSource.getAttribute("style") || "")
    for (var i = 0; i < settingsForms.length; i++) {
      var isActive = settingsForms[i].getAttribute("data-account-id") === selected
      settingsForms[i].classList.toggle("invisible", !isActive)
      settingsForms[i].classList.toggle("pointer-events-none", !isActive)
      settingsForms[i].setAttribute("aria-hidden", isActive ? "false" : "true")
      if (isActive) settingsForms[i].removeAttribute("inert")
      else settingsForms[i].setAttribute("inert", "")
    }
  }

  // An account's choices save as soon as one changes. The place for replies
  // and forwards shows only while a signature is picked.
  function saveAccountChoices(settingsForm) {
    var rows = settingsForm.querySelectorAll("[data-signature-assignment]")
    for (var i = 0; i < rows.length; i++) {
      var choice = rows[i].querySelector("input[data-signature-assignment-select]")
      var placement = rows[i].querySelector("[data-signature-placement]")
      if (placement) placement.classList.toggle("hidden", !(choice && choice.value))
    }
    var formAccountId = settingsForm.getAttribute("data-account-id") || accountId
    postForm("/api/accounts/" + encodeURIComponent(formAccountId) + "/signature-settings", new URLSearchParams(new FormData(settingsForm)), goferT("js.settings.signature.assign_failed"))
      .then(function () { showStatus(goferT("js.settings.status.saved"), true, "success") })
      .catch(function (err) { showStatus(err && err.message ? err.message : goferT("js.settings.signature.assign_failed"), false, "error") })
  }

  manager.addEventListener("change", function (e) {
    if (e.target.matches && e.target.matches("input[data-signature-account-select]")) {
      syncAccountSignaturePanels()
      return
    }
    var settingsForm = e.target.closest && e.target.closest("[data-account-signature-settings]")
    if (settingsForm) saveAccountChoices(settingsForm)
  })

  manager.addEventListener("submit", function (e) { e.preventDefault() })

  function reloadDialog() {
    if (typeof htmx !== "undefined") {
      window.__goferReopenSignaturesDialog = manager.closest("#account-signatures-dialog") ? "account-signatures-dialog" : "compose-signatures-dialog"
      htmx.ajax("GET", refreshURL, { target: refreshTarget, swap: refreshSwap })
    }
  }

  manager.addEventListener("click", function (e) {
    var modeBtn = e.target.closest("[data-signature-mode-button]")
    if (modeBtn) {
      var editorForm = modeBtn.closest("[data-signature-form]")
      if (editorForm) setSignatureEditorMode(editorForm, modeBtn.getAttribute("data-signature-mode-button"))
      return
    }

    // Moving to another signature first saves the one being left.
    if (e.target.closest("[data-signature-new]")) {
      flushSignatureSave()
      resetSignatureForm(true)
      return
    }

    var row = e.target.closest("[data-signature-row]")
    if (row) {
      flushSignatureSave()
      loadSignatureRow(row, true)
      return
    }

    if (!e.target.closest("[data-signature-delete-current]")) return
    var signatureID = draft.id
    if (!signatureID) {
      showStatus(goferT("js.settings.signature.choose"))
      return
    }
    var name = field("[data-signature-name]")
    var signatureName = (name && name.value) || goferT("js.settings.signature.this")
    confirmSignatureDelete(signatureName).then(function (confirmed) {
      if (!confirmed) return
      if (saveTimer) clearTimeout(saveTimer)
      saveTimer = null
      signatureDirty = false
      saveChain.then(function () {
        return fetch("/api/signatures/" + encodeURIComponent(signatureID), { method: "DELETE" })
      }).then(function (r) { if (!r.ok) throw new Error(goferT("js.settings.signature.delete_failed")) })
        .then(reloadDialog)
        .catch(function (err) {
          showStatus(err && err.message ? err.message : goferT("js.settings.signature.delete_failed"), false, "error")
        })
    })
  })

  if (form) {
    form.addEventListener("input", scheduleSignatureSave)
    // Leaving the editor (for the Close button, another tab or anywhere
    // else) saves without waiting.
    form.addEventListener("focusout", function () { flushSignatureSave() })
    // An image pasted or dropped in the Markdown tab joins the signature,
    // as in the rendered editor.
    var markdownBox = field("[data-signature-markdown]")
    if (markdownBox) {
      markdownBox.addEventListener("paste", function (e) {
        if (addSignatureMarkdownImages(markdownBox, e.clipboardData && e.clipboardData.files)) e.preventDefault()
      })
      markdownBox.addEventListener("drop", function (e) {
        if (addSignatureMarkdownImages(markdownBox, e.dataTransfer && e.dataTransfer.files)) e.preventDefault()
      })
    }

    var openRow = manager.querySelector("[data-signature-row]")
    if (openRow) loadSignatureRow(openRow, false)
    else resetSignatureForm(false)
  }

  syncAccountSignaturePanels()

  if (manager.closest("#account-signatures-dialog") && window.tui && window.tui.dialog) {
    setTimeout(function () { window.tui.dialog.open("account-signatures-dialog") }, 20)
  }
}

window.syncSignatureEditor = syncSignatureEditor

function getActiveThemeMode() {
  if (typeof GoferSettings !== "undefined" && GoferSettings.get) {
    return GoferSettings.effectiveTheme()
  }
  return document.documentElement.classList.contains("dark") ? "dark" : "light"
}

function modeButtonClasses(isActive) {
  var base = "inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md text-xs font-medium transition-all duration-200"
  return isActive ? base + " text-foreground" : base + " text-muted-foreground hover:text-foreground"
}

function setupModePickers() {
  document.querySelectorAll("[data-mode-picker]").forEach(function (picker) {
    if (picker.dataset.modePickerReady === "1") return
    picker.dataset.modePickerReady = "1"

    if (getComputedStyle(picker).position === "static") {
      picker.style.position = "relative"
    }

    var indicator = document.createElement("div")
    indicator.setAttribute("data-mode-picker-indicator", "true")
    indicator.style.position = "absolute"
    indicator.style.left = "0"
    indicator.style.top = "0"
    indicator.style.borderRadius = "calc(var(--radius) - 2px)"
    indicator.style.background = "var(--card)"
    indicator.style.border = "1px solid var(--border)"
    indicator.style.boxShadow = "var(--shadow-card)"
    indicator.style.transition = "transform 220ms ease, width 220ms ease, height 220ms ease"
    indicator.style.willChange = "transform, width, height"
    indicator.style.pointerEvents = "none"
    indicator.style.zIndex = "0"
    picker.prepend(indicator)

    var buttons = Array.prototype.slice.call(picker.querySelectorAll("[data-mode]"))
    buttons.forEach(function (btn) {
      btn.style.position = "relative"
      btn.style.zIndex = "1"
      btn.style.background = "transparent"
      btn.style.boxShadow = "none"
      btn.style.borderColor = "transparent"
    })

    function sync(animate) {
      var activeMode = getActiveThemeMode()
      var activeButton = picker.querySelector('[data-mode="' + activeMode + '"]') || buttons[0]
      if (!activeButton) return

      var style = document.documentElement.getAttribute("data-theme")
      var express = style === "express"
      // The Custom theme has its own mode.
      var custom = style === "custom"
      buttons.forEach(function (btn) {
        var isActive = btn === activeButton
        btn.className = modeButtonClasses(isActive)
        btn.setAttribute("aria-pressed", isActive ? "true" : "false")
        btn.disabled = picker.hasAttribute("data-mode-locked") || custom || (btn.dataset.mode === "dark" && express)
      })
      var customNote = picker.querySelector("[data-mode-custom-note]")
      if (customNote) customNote.classList.toggle("hidden", !custom)

      var pickerRect = picker.getBoundingClientRect()
      var buttonRect = activeButton.getBoundingClientRect()
      var left = buttonRect.left - pickerRect.left
      var top = buttonRect.top - pickerRect.top

      if (!animate) {
        var previousTransition = indicator.style.transition
        indicator.style.transition = "none"
        indicator.style.width = buttonRect.width + "px"
        indicator.style.height = buttonRect.height + "px"
        indicator.style.transform = "translate(" + left + "px, " + top + "px)"
        void indicator.offsetHeight
        indicator.style.transition = previousTransition
        return
      }

      indicator.style.width = buttonRect.width + "px"
      indicator.style.height = buttonRect.height + "px"
      indicator.style.transform = "translate(" + left + "px, " + top + "px)"
    }

    picker.__syncModePicker = sync
    requestAnimationFrame(function () { sync(false) })
  })
}

function refreshModePickers(animate) {
  document.querySelectorAll("[data-mode-picker]").forEach(function (picker) {
    if (typeof picker.__syncModePicker === "function") {
      picker.__syncModePicker(animate !== false)
    }
  })
}

if (typeof MutationObserver !== "undefined" && document.documentElement) {
  var themeObserver = new MutationObserver(function (mutations) {
    for (var i = 0; i < mutations.length; i++) {
      if (mutations[i].type === "attributes") {
        refreshModePickers(true)
        break
      }
    }
  })

  themeObserver.observe(document.documentElement, {
    attributes: true,
    attributeFilter: ["class", "data-theme"],
  })

  document.fonts.ready.then(function () {
    refreshModePickers(false)
  })
}

var settingsTabs = [
  "accounts",
  "sync",
  "rules",
  "operations",
  "contacts",
  "appearance",
  "regional",
  "compose-display",
  "security",
  "advanced",
  "export-import",
  "about",
  "diagnostics",
]

function normalizeSettingsTab(tab) {
  return settingsTabs.indexOf(tab) !== -1 ? tab : "accounts"
}

function setupSettingsHistory() {
  if (!window.location.pathname.startsWith("/settings")) return
  var parts = window.location.pathname.replace(/\/+$/, "").split("/")
  var tab = normalizeSettingsTab(parts[2] || "accounts")
  history.replaceState({ settingsTab: tab }, "", window.location.pathname)
}

function setupSettingsSidebar() {
  if (setupSettingsSidebar.ready) return
  setupSettingsSidebar.ready = true

  document.addEventListener("click", function (e) {
    var link = e.target.closest && e.target.closest("[data-settings-sidebar-link]")
    if (!link) return
    setSettingsSidebarActive(link.getAttribute("data-settings-sidebar-value"))
  })

  window.addEventListener("popstate", function () {
    setSettingsSidebarActive(settingsTabFromLocation())
  })
}

function refreshEmailLinkHandler() {
  var button = document.querySelector("[data-mailto-handler-button]")
  var testButton = document.querySelector("[data-mailto-handler-test-button]")
  var status = document.querySelector("[data-mailto-handler-status]")
  if (!button || !status) return

  if (!window.isSecureContext) {
    button.disabled = true
    if (testButton) testButton.disabled = true
    status.textContent = goferT("js.settings.mailto.needs_https")
    return
  }
  if (!navigator.registerProtocolHandler) {
    button.disabled = true
    if (testButton) testButton.disabled = true
    status.textContent = goferT("js.settings.mailto.unsupported")
    return
  }

  button.disabled = false
  if (testButton) testButton.disabled = false
  var state = readEmailLinkHandlerState()
  if (state === "confirmed") {
    status.textContent = goferT("js.settings.mailto.confirmed")
  } else if (state === "requested") {
    status.textContent = goferT("js.settings.mailto.requested")
  } else {
    status.textContent = goferT("js.settings.mailto.ask")
  }
}

function readEmailLinkHandlerState() {
  try {
    var stored = JSON.parse(window.localStorage.getItem("gofer_mailto_handler_state") || "null")
    return stored && (stored.status === "requested" || stored.status === "confirmed") ? stored.status : ""
  } catch (_) {
    return ""
  }
}

function writeEmailLinkHandlerState(status) {
  try {
    var current = readEmailLinkHandlerState()
    if (current === "confirmed" && status === "requested") return
    window.localStorage.setItem("gofer_mailto_handler_state", JSON.stringify({ status: status, updated_at: Date.now() }))
  } catch (_) {}
}

function setupEmailLinkHandler() {
  refreshEmailLinkHandler()
  if (setupEmailLinkHandler.ready) return
  setupEmailLinkHandler.ready = true

  document.addEventListener("click", function (event) {
    var testButton = event.target.closest && event.target.closest("[data-mailto-handler-test-button]")
    if (testButton && !testButton.disabled) {
      event.preventDefault()
      var token = ""
      try {
        token = window.crypto && window.crypto.randomUUID ? window.crypto.randomUUID() : String(Date.now()) + "-" + Math.random().toString(36).slice(2)
        window.localStorage.setItem("gofer_mailto_handler_test_token", token)
      } catch (_) {}
      window.location.href = "mailto:?x-gofer-handler-test=" + encodeURIComponent(token)
      return
    }

    var button = event.target.closest && event.target.closest("[data-mailto-handler-button]")
    if (!button || button.disabled) return
    event.preventDefault()

    var status = document.querySelector("[data-mailto-handler-status]")
    try {
      navigator.registerProtocolHandler("mailto", window.location.origin + "/?mailto=%s")
      writeEmailLinkHandlerState("requested")
      refreshEmailLinkHandler()
      if (typeof showGoferToast === "function") {
        showGoferToast({
          id: "mailto-handler-registration",
          title: goferT("js.settings.mailto.requested_title"),
          description: goferT("js.settings.mailto.requested_detail"),
          variant: "success",
          icon: "success",
          position: "bottom-right",
          duration: 6000,
          dismissible: true,
        })
      }
    } catch (error) {
      if (status) status.textContent = goferT("js.settings.mailto.request_failed")
      if (typeof showGoferToast === "function") {
        showGoferToast({
          id: "mailto-handler-registration",
          title: goferT("js.settings.mailto.failed_title"),
          description: error && error.message ? error.message : goferT("js.settings.mailto.failed_detail"),
          variant: "error",
          icon: "error",
          position: "bottom-right",
          duration: 8000,
          dismissible: true,
        })
      }
    }
  })
}

function settingsTabFromLocation() {
  var parts = window.location.pathname.replace(/\/+$/, "").split("/")
  return normalizeSettingsTab(parts[2] || "accounts")
}

function setSettingsSidebarActive(value) {
  if (!value) return
  document.querySelectorAll("[data-settings-sidebar-link]").forEach(function (link) {
    var active = link.getAttribute("data-settings-sidebar-value") === value
    link.classList.toggle("bg-sidebar-accent", active)
    link.classList.toggle("text-sidebar-primary", active)
    link.classList.toggle("font-medium", active)
    link.classList.toggle("text-sidebar-foreground", !active)
    link.classList.toggle("hover:bg-sidebar-accent/60", !active)
    link.classList.toggle("hover:text-sidebar-accent-foreground", !active)
    if (active) link.setAttribute("aria-current", "true")
    else link.removeAttribute("aria-current")
  })
}

document.body.addEventListener("htmx:afterSwap", function (event) {
  var section = event.target
  var request = event.detail && event.detail.requestConfig
  if (!section || section.id !== "settings-content" || !request || request.verb !== "get") return
  // A page the client mounted from its template already faded in; the real
  // content replaces it in place instead of fading in a second time.
  if (event.detail.xhr && event.detail.xhr.goferClientNavigation) return
  animateSectionContent(section)
})

document.body.addEventListener("htmx:afterSettle", function (e) {
  if (!e.target || !e.target.querySelector) return
  var signaturesTarget = e.target.matches && e.target.matches("[data-account-signatures-manager]")
  if (signaturesTarget || e.target.querySelector("[data-account-signatures-manager]")) {
    setupAccountSignaturesDialog(signaturesTarget ? e.target.parentNode || e.target : e.target)
    if (window.__goferReopenSignaturesDialog && window.tui && window.tui.dialog) {
      var dialogID = window.__goferReopenSignaturesDialog
      window.__goferReopenSignaturesDialog = ""
      setTimeout(function () { window.tui.dialog.open(dialogID) }, 20)
    }
  }
  var settingsContentTarget = e.target.id === "settings-content"
  if (!settingsContentTarget && !e.target.querySelector("[data-settings-page]") && !e.target.querySelector("[data-mode-picker]")) return
  setupSettingsHistory()
  setSettingsSidebarActive(settingsTabFromLocation())
  setupModePickers()
  setupEmailLinkHandler()
  requestAnimationFrame(function () {
    refreshModePickers(false)
  })
})

document.addEventListener("click", function (e) {
  var trigger = e.target.closest('[data-tui-tabs-trigger]')
  if (!trigger) return
  var value = trigger.getAttribute('data-tui-tabs-value')
  if (value === 'appearance') {
    requestAnimationFrame(function () {
      if (typeof refreshModePickers === 'function') refreshModePickers(false)
    })
  }
})

// Opens the edit account dialog at its first step once it has been loaded.
function setupEditAccountDialog() {
  var dlg = document.querySelector("#edit-account-dialog dialog[data-tui-dialog-content]")
  if (!dlg) return

  if (window.tui && window.tui.dialog) {
    window.tui.dialog.open("edit-account-dialog")
  }

  requestAnimationFrame(function () {
    var track = document.getElementById("edit-wizard-track")
    if (!track || !dlg.open) return

    track.style.transform = "translateX(0)"
    if (typeof _editWizStep !== "undefined") _editWizStep = 0

    document.querySelectorAll("#edit-account-dialog [data-account-wizard-step]").forEach(function (item) {
      item.dataset.active = String(+item.dataset.accountWizardStep === 0)
    })
  })
}

document.addEventListener("htmx:afterSettle", function (e) {
  if (e.target && e.target.querySelector && e.target.querySelector("#edit-account-dialog")) {
    setTimeout(setupEditAccountDialog, 20)
  }
})

// Opens an account's identities dialog once it has been loaded. Changes made
// in it swap only its panel, so it stays open.
document.addEventListener("htmx:afterSettle", function (e) {
  if (e.target && e.target.querySelector && e.target.querySelector("#account-identities-dialog") && window.tui && window.tui.dialog) {
    setTimeout(function () { window.tui.dialog.open("account-identities-dialog") }, 20)
  }
})

// Opens an account's shared mailboxes dialog once it has been loaded. Its
// list swaps itself after each change, so the dialog stays open.
document.addEventListener("htmx:afterSettle", function (e) {
  if (e.target && e.target.querySelector && e.target.querySelector("#shared-mailboxes-dialog") && window.tui && window.tui.dialog) {
    setTimeout(function () { window.tui.dialog.open("shared-mailboxes-dialog") }, 20)
  }
})

// Opens an account's folders dialog once it has been loaded. Its list loads
// again after each change made from it, or from the sidebar while it's open.
document.addEventListener("htmx:afterSettle", function (e) {
  if (e.target && e.target.querySelector && e.target.querySelector("#folders-dialog") && window.tui && window.tui.dialog) {
    setTimeout(function () { window.tui.dialog.open("folders-dialog") }, 20)
  }
})

document.addEventListener("gofer:folders-changed", function (e) {
  var panel = document.getElementById("folders-panel")
  if (!panel || !window.htmx) return
  if (e.detail && e.detail.accountID && e.detail.accountID !== panel.getAttribute("data-account-id")) return
  htmx.ajax("GET", panel.getAttribute("data-folders-panel"), { target: "#folders-panel", swap: "outerHTML" })
})

// Opens an account's proxy dialog once it has been loaded. Saving swaps only
// its panel, so it stays open.
document.addEventListener("htmx:afterSettle", function (e) {
  if (e.target && e.target.querySelector && e.target.querySelector("#account-proxy-dialog") && window.tui && window.tui.dialog) {
    setTimeout(function () { window.tui.dialog.open("account-proxy-dialog") }, 20)
  }
})

// The Proxy row of an account's wizard: the switch connects through the
// default proxy, or directly when off; the gear opens the Proxy dialog. A
// saved account saves each change; one being added keeps the choice in a
// hidden field of the wizard's form.
;(function () {
  var activeRow = null

  function proxyRow(element) {
    return element && element.closest ? element.closest("[data-account-proxy-row]") : null
  }

  function rowChoice(row) {
    var value = row.querySelector("[data-account-proxy-value]")
    return value ? value.value : ""
  }

  function addAccountGroupParam() {
    var gid = window.__goferAddAccountGroupID || ""
    return gid ? "&group=" + encodeURIComponent(gid) : ""
  }

  function reloadProxyRow(row, choice) {
    if (!row || !window.htmx) return
    var id = row.getAttribute("data-account-id") || ""
    var url = "/api/accounts/proxy-choice?sidebar=1&account=" + encodeURIComponent(id) +
      "&form=" + encodeURIComponent(row.getAttribute("data-account-proxy-form") || "")
    if (!id) url += "&choice=" + encodeURIComponent(choice === undefined ? rowChoice(row) : choice) + addAccountGroupParam()
    htmx.ajax("GET", url, { target: row, swap: "outerHTML" })
  }

  function setProxyChoice(row, choice) {
    var id = row.getAttribute("data-account-id") || ""
    if (!id) {
      reloadProxyRow(row, choice)
      return
    }
    // The row reloads when the save answers (see below).
    htmx.ajax("POST", "/api/accounts/" + encodeURIComponent(id) + "/proxy", {
      values: { proxy: choice, inline: "1" },
      swap: "none",
    })
  }

  function openProxyDialog(row) {
    if (!row || !window.htmx) return
    activeRow = row
    var id = row.getAttribute("data-account-id") || ""
    var url = id
      ? "/api/accounts/" + encodeURIComponent(id) + "/proxy/manage"
      : "/api/accounts/proxy-dialog?choice=" + encodeURIComponent(rowChoice(row)) + addAccountGroupParam()
    htmx.ajax("GET", url, { target: "#account-proxy-dialog-container", swap: "innerHTML" })
  }

  document.addEventListener("change", function (e) {
    var toggle = e.target
    if (!toggle || !toggle.matches || !toggle.matches("[data-account-proxy-switch]")) return
    var row = proxyRow(toggle)
    if (!row) return
    if (!toggle.checked) {
      setProxyChoice(row, "direct")
    } else if (row.getAttribute("data-default-name")) {
      setProxyChoice(row, "")
    } else {
      // No default to turn on: pick one first.
      toggle.checked = false
      openProxyDialog(row)
    }
  })

  document.addEventListener("click", function (e) {
    var settings = e.target.closest && e.target.closest("[data-account-proxy-settings]")
    if (settings) {
      e.preventDefault()
      openProxyDialog(proxyRow(settings))
      return
    }
    var apply = e.target.closest && e.target.closest("[data-account-proxy-apply]")
    if (apply) {
      e.preventDefault()
      var panel = apply.closest("#account-proxy-panel")
      var input = panel ? panel.querySelector('input[name="proxy"]') : null
      if (activeRow && input) reloadProxyRow(activeRow, input.value)
      if (window.tui && window.tui.dialog) window.tui.dialog.close("account-proxy-dialog")
    }
  })

  // A saved account's choice changed, from the row or the dialog: show it.
  document.body.addEventListener("htmx:afterRequest", function (e) {
    var path = e.detail.pathInfo && e.detail.pathInfo.requestPath
    var match = path && path.match(/^\/api\/accounts\/([^/?]+)\/proxy$/)
    if (!match || !e.detail.successful) return
    var id = decodeURIComponent(match[1])
    document.querySelectorAll("[data-account-proxy-row]").forEach(function (row) {
      if (row.getAttribute("data-account-id") === id) reloadProxyRow(row)
    })
  })
})()

function syncGroupAccountPicker(picker) {
  if (!picker) return
  picker.querySelectorAll("[data-group-picker-branch]").forEach(function (branch) {
    var groupBox = branch.querySelector("[data-group-picker-group]")
    if (!groupBox || groupBox.disabled) return
    var leaves = branch.querySelectorAll("[data-group-picker-account]:not(:disabled)")
    var checked = 0
    leaves.forEach(function (leaf) {
      if (leaf.checked) checked++
    })
    var allChecked = leaves.length > 0 && checked === leaves.length
    groupBox.checked = allChecked
    groupBox.indeterminate = !allChecked && checked > 0
  })
  var allLeaves = picker.querySelectorAll("[data-group-picker-account]:not(:disabled)")
  var totalChecked = 0
  allLeaves.forEach(function (leaf) {
    if (leaf.checked) totalChecked++
  })
  var allBox = picker.querySelector("[data-group-picker-all]")
  if (allBox && !allBox.disabled) {
    var everyChecked = allLeaves.length > 0 && totalChecked === allLeaves.length
    allBox.checked = everyChecked
    allBox.indeterminate = !everyChecked && totalChecked > 0
  }
  var countEl = picker.querySelector("[data-group-picker-count]")
  if (countEl && allLeaves.length > 0) {
    countEl.textContent = totalChecked > 0 ? goferTn("js.account_group.selected", totalChecked) : (countEl.getAttribute("data-empty-label") || "")
  }
  var submitBtn = picker.querySelector("[data-group-picker-submit]")
  if (submitBtn) {
    submitBtn.disabled = totalChecked === 0
  }
}

// Opens an IMAP account's folder roles dialog once it has been loaded. Saving
// swaps only its panel, so it stays open.
document.addEventListener("htmx:afterSettle", function (e) {
  if (!e.target || !e.target.querySelector || !window.tui || !window.tui.dialog) return
  if (e.target.querySelector("#folder-roles-dialog")) {
    setTimeout(function () {
      window.tui.dialog.open("folder-roles-dialog")
      focusFolderRolesMailbox(e.target)
    }, 20)
  }
  if (e.target.querySelector("#account-group-dialog")) {
    setTimeout(function () { window.tui.dialog.open("account-group-dialog") }, 20)
  }
  if (e.target.querySelector("#move-account-group-dialog")) {
    setTimeout(function () { window.tui.dialog.open("move-account-group-dialog") }, 20)
  }
  if (e.target.querySelector("#add-group-accounts-dialog")) {
    setTimeout(function () { window.tui.dialog.open("add-group-accounts-dialog") }, 20)
  }
  var picker = e.target.matches && e.target.matches("[data-account-group-picker]") ? e.target : e.target.querySelector("[data-account-group-picker]")
  if (picker) syncGroupAccountPicker(picker)
})

document.body.addEventListener("accountGroupSaved", function () {
  var groupDialogWasOpen = !!(window.tui && window.tui.dialog && window.tui.dialog.isOpen && window.tui.dialog.isOpen("account-group-dialog"))
  var moveDialogWasOpen = !!(window.tui && window.tui.dialog && window.tui.dialog.isOpen && window.tui.dialog.isOpen("move-account-group-dialog"))
  var addAccountsDialogWasOpen = !!(window.tui && window.tui.dialog && window.tui.dialog.isOpen && window.tui.dialog.isOpen("add-group-accounts-dialog"))
  if (window.tui && window.tui.dialog) {
    if (groupDialogWasOpen) {
      window.tui.dialog.close("account-group-dialog")
    }
    if (moveDialogWasOpen) {
      window.tui.dialog.close("move-account-group-dialog")
    }
    if (addAccountsDialogWasOpen) {
      window.tui.dialog.close("add-group-accounts-dialog")
    }
  }
  var section = document.querySelector("#settings-content #settings-accounts-section")
  if (window.htmx && section && !groupDialogWasOpen && !moveDialogWasOpen && !addAccountsDialogWasOpen) {
    // Refresh account and group cards when an inline setting was saved inside an open dialog.
    if (window.tui && window.tui.dialog && window.tui.dialog.isOpen && (window.tui.dialog.isOpen("account-proxy-dialog") || window.tui.dialog.isOpen("edit-account-dialog") || window.tui.dialog.isOpen("edit-dav-account-dialog"))) {
      htmx.ajax("GET", "/settings/accounts", { target: section, select: "#settings-accounts-section", swap: "outerHTML" })
    }
  }
})

document.addEventListener("click", function (e) {
  var toggleBtn = e.target.closest && e.target.closest("[data-group-picker-toggle]")
  if (!toggleBtn) return
  var branch = toggleBtn.closest("[data-group-picker-branch]")
  if (!branch) return
  var children = null
  for (var i = 0; i < branch.children.length; i++) {
    if (branch.children[i].hasAttribute("data-group-picker-children")) {
      children = branch.children[i]
      break
    }
  }
  if (!children) return
  var collapsed = !children.classList.contains("hidden")
  children.classList.toggle("hidden", collapsed)
  toggleBtn.setAttribute("aria-expanded", collapsed ? "false" : "true")
  branch.setAttribute("aria-expanded", collapsed ? "false" : "true")
  var chevron = toggleBtn.querySelector(".group-picker-chevron")
  if (chevron) {
    chevron.classList.toggle("-rotate-90", collapsed)
  }
})

document.addEventListener("change", function (e) {
  var input = e.target
  if (!input || !input.closest) return
  var picker = input.closest("[data-account-group-picker]")
  if (!picker) return
  if (input.hasAttribute("data-group-picker-all")) {
    var checkAll = !!input.checked
    picker.querySelectorAll("[data-group-picker-account]:not(:disabled)").forEach(function (leaf) {
      leaf.checked = checkAll
    })
    syncGroupAccountPicker(picker)
    return
  }
  if (input.hasAttribute("data-group-picker-group")) {
    var branch = input.closest("[data-group-picker-branch]")
    if (branch) {
      var checkBranch = !!input.checked
      branch.querySelectorAll("[data-group-picker-account]:not(:disabled)").forEach(function (leaf) {
        leaf.checked = checkBranch
      })
    }
    syncGroupAccountPicker(picker)
    return
  }
  if (input.hasAttribute("data-group-picker-account")) {
    syncGroupAccountPicker(picker)
  }
})

document.addEventListener("click", function (e) {
  var addBtn = e.target.closest && e.target.closest("[data-add-account-group]")
  if (!addBtn) return
  var gid = addBtn.getAttribute("data-add-account-group") || ""
  window.__goferAddAccountGroupID = gid
  document.querySelectorAll("[data-add-account-bg-sync]").forEach(function (sw) {
    sw.checked = true
  })
  document.querySelectorAll("[data-add-account-group-input]").forEach(function (input) {
    input.value = gid
    var dialogRoot = input.closest && input.closest("[data-tui-dialog]")
    var loader = dialogRoot && dialogRoot.querySelector("[data-account-proxy-choice-loader]")
    if (loader && !loader.closest("#add-account-proxy-row") && window.htmx && !dialogRoot.getAttribute("data-account-id")) {
      var url = "/api/accounts/proxy-choice?account=" + (gid ? "&group=" + encodeURIComponent(gid) : "")
      var fresh = loader.cloneNode(false)
      fresh.removeAttribute("hx-get")
      fresh.removeAttribute("hx-trigger")
      loader.replaceWith(fresh)
      htmx.ajax("GET", url, { target: fresh, swap: "innerHTML" })
    }
  })
  if (gid && !addBtn.closest("[data-settings-add-account]") && window.tui && window.tui.dialog) {
    window.tui.dialog.open("choose-account-type-dialog")
  }
})

document.addEventListener("change", function (e) {
  var parentInput = e.target
  if (!parentInput || parentInput.name !== "parent_id") return
  var panel = parentInput.closest && parentInput.closest("#account-group-dialog-panel")
  if (!panel || !window.htmx) return
  var proxySlot = panel.querySelector("[data-account-group-proxy-slot]")
  if (!proxySlot) return
  var choiceInput = panel.querySelector('input[name="proxy"]')
  var choice = choiceInput ? choiceInput.value : ""
  htmx.ajax("GET", "/api/accounts/proxy-choice?for_group=1&group=" + encodeURIComponent(parentInput.value || "") + "&choice=" + encodeURIComponent(choice), {
    target: proxySlot,
    swap: "innerHTML",
  })
})

// focusFolderRolesMailbox brings the shared mailbox the folder roles dialog
// was opened for into view, as from its row in the shared mailboxes dialog,
// and moves focus to its first role.
function focusFolderRolesMailbox(root) {
  var panel = root.querySelector("[data-folder-roles-focus]")
  if (!panel) return
  var mailbox = panel.getAttribute("data-folder-roles-focus")
  var section = null
  panel.querySelectorAll("[data-folder-roles-mailbox]").forEach(function (candidate) {
    if (!section && candidate.getAttribute("data-folder-roles-mailbox") === mailbox) section = candidate
  })
  if (!section) return
  section.scrollIntoView({ block: "start" })
  var first = section.querySelector("button, [tabindex]")
  if (first) first.focus({ preventScroll: true })
}

// The Mail operations list reloads when the person's background mail work
// changes: app.js passes on the server's mail-operations-changed event as
// gofer:mail-operations-changed, and again after the event stream
// reconnects, since changes may have been missed meanwhile. A change while a
// reload is running reloads once more after it; one while the tab is hidden
// reloads when it's shown. A reload that fails leaves the list as it was and
// says so; the next change, or Refresh, tries again.
function mailOperationsLiveState() {
  if (!mailOperationsLiveState.state) mailOperationsLiveState.state = { loading: false, again: false }
  return mailOperationsLiveState.state
}

function reloadMailOperationsList() {
  var content = document.getElementById("mail-operations-content")
  if (!content || !window.htmx) return
  var state = mailOperationsLiveState()
  if (document.hidden || state.loading) {
    state.again = true
    return
  }
  state.again = false
  htmx.trigger(content, "mail-operations-refresh")
}

// mailOperationsListLoaded runs once a reload of the list has finished, with
// whether it worked.
function mailOperationsListLoaded(content, successful) {
  var state = mailOperationsLiveState()
  state.loading = false
  if (!successful && content && content.isConnected) {
    var label = content.querySelector("[data-mail-operations-status]")
    if (label) label.textContent = goferT("js.settings.operations.refresh_failed")
  }
  if (state.again) reloadMailOperationsList()
}

document.addEventListener("gofer:mail-operations-changed", reloadMailOperationsList)
document.addEventListener("visibilitychange", function () {
  if (!document.hidden && mailOperationsLiveState().again) reloadMailOperationsList()
})
document.addEventListener("htmx:beforeRequest", function (event) {
  var detail = event.detail || {}
  if (!detail.target || detail.target.id !== "mail-operations-content") return
  mailOperationsLiveState().loading = true
  var label = detail.target.querySelector("[data-mail-operations-status]")
  if (label) label.textContent = goferT("js.settings.calendar.refreshing")
})
document.addEventListener("htmx:afterRequest", function (event) {
  var detail = event.detail || {}
  if (!detail.target || detail.target.id !== "mail-operations-content") return
  // A list that worked is finished once it is swapped in, below.
  if (!detail.successful) mailOperationsListLoaded(detail.target, false)
})

// Details and groups opened in the Mail operations list stay open when the
// list reloads itself: the open ones are noted before the swap and reopened in
// the new list before it is drawn. Each reload also names the open groups, so
// they come back with their messages already listed.
var openMailOperationDetails = []
var openMailOperationGroups = []
document.addEventListener("htmx:beforeSwap", function (event) {
  var target = event.detail && event.detail.target
  if (!target || target.id !== "mail-operations-content") return
  openMailOperationDetails = openMailOperationIDs(target, "data-mail-operation-details")
  openMailOperationGroups = openMailOperationIDs(target, "data-mail-operation-group")
})
document.addEventListener("htmx:configRequest", function (event) {
  var detail = event.detail || {}
  if (!detail.target || detail.target.id !== "mail-operations-content") return
  if (String(detail.path || "").indexOf("/settings/operations/content") !== 0) return
  detail.parameters.open = openMailOperationIDs(detail.target, "data-mail-operation-group")
})
goferOnContent("#mail-operations-content", function (content) {
  reopenMailOperations(content, "data-mail-operation-details", openMailOperationDetails)
  reopenMailOperations(content, "data-mail-operation-group", openMailOperationGroups)
  mailOperationsListLoaded(content, true)
})

// A group's messages load the first time it is opened, by mouse or keyboard.
// The collapsible has toggled by the time this runs.
function loadOpenedMailOperationGroup(event) {
  if (event.type === "keydown" && event.key !== "Enter" && event.key !== " ") return
  var trigger = event.target && event.target.closest ? event.target.closest('[data-tui-collapsible="trigger"]') : null
  var button = trigger ? trigger.querySelector("[data-mail-operation-group-load]") : null
  if (!button) return
  setTimeout(function () {
    var root = trigger.closest("[data-mail-operation-group]")
    if (!root || root.getAttribute("data-tui-collapsible-state") !== "open") return
    if (button.getAttribute("data-mail-operation-group-load") === "done") return
    button.setAttribute("data-mail-operation-group-load", "done")
    if (window.htmx) htmx.trigger(button, "mail-operation-group-open")
  }, 0)
}
document.addEventListener("click", loadOpenedMailOperationGroup)
document.addEventListener("keydown", loadOpenedMailOperationGroup)

function openMailOperationIDs(list, attribute) {
  var ids = []
  list.querySelectorAll("[" + attribute + '][data-tui-collapsible-state="open"]').forEach(function (root) {
    ids.push(root.getAttribute(attribute))
  })
  return ids
}

function reopenMailOperations(list, attribute, ids) {
  list.querySelectorAll("[" + attribute + "]").forEach(function (root) {
    if (ids.indexOf(root.getAttribute(attribute)) < 0) return
    root.setAttribute("data-tui-collapsible-state", "open")
    var trigger = root.querySelector('[data-tui-collapsible="trigger"]')
    if (trigger) trigger.setAttribute("aria-expanded", "true")
    var content = root.querySelector('[data-tui-collapsible="content"]')
    if (content) content.classList.add("tui-collapsible-open")
  })
}

// /settings/accounts?folder_roles=<account> opens that account's folder roles,
// as a delete refused for want of a Trash folder offers; with
// folder_roles_mailbox, at that shared mailbox's roles.
goferOnContent("#edit-account-container", function () {
  var params = new URLSearchParams(window.location.search)
  var accountID = params.get("folder_roles")
  if (!accountID || !window.htmx) return
  var mailbox = params.get("folder_roles_mailbox") || ""
  params.delete("folder_roles")
  params.delete("folder_roles_mailbox")
  var query = params.toString()
  history.replaceState(history.state, "", window.location.pathname + (query ? "?" + query : "") + window.location.hash)
  var url = "/api/accounts/" + encodeURIComponent(accountID) + "/folder-roles/manage"
  if (mailbox) url += "?mailbox=" + encodeURIComponent(mailbox)
  htmx.ajax("GET", url, { target: "#edit-account-container", swap: "innerHTML" })
})

// /settings/accounts?edit=<account> opens that account's settings, as the
// contacts sidebar's menu offers.
goferOnContent("#edit-account-container", function () {
  var params = new URLSearchParams(window.location.search)
  var accountID = params.get("edit")
  if (!accountID || !window.htmx) return
  params.delete("edit")
  var query = params.toString()
  history.replaceState(history.state, "", window.location.pathname + (query ? "?" + query : "") + window.location.hash)
  htmx.ajax("GET", "/api/accounts/" + encodeURIComponent(accountID) + "/edit", { target: "#edit-account-container", swap: "innerHTML" })
})

// Switching the identities dialog between its list and its form resizes the
// dialog smoothly, as the calendar's dialog does, rather than jumping.
document.body.addEventListener("htmx:beforeSwap", function (e) {
  var target = e.detail && e.detail.target
  var xhr = e.detail && e.detail.xhr
  if (!xhr || !target || target.id !== "account-identities-panel" || !e.detail.shouldSwap) return
  var content = target.closest("[data-tui-dialog-content]")
  if (content) xhr.goferIdentitiesBounds = content.getBoundingClientRect()
})

document.body.addEventListener("htmx:afterSwap", function (e) {
  var xhr = e.detail && e.detail.xhr
  if (!xhr || !xhr.goferIdentitiesBounds || typeof flipDialogResize !== "function") return
  var from = xhr.goferIdentitiesBounds
  xhr.goferIdentitiesBounds = null
  var content = document.querySelector("#account-identities-dialog [data-tui-dialog-content]")
  if (!content) return
  // Measure the new size without templUI's transition-all in flight.
  var transition = content.style.transitionProperty
  content.style.transitionProperty = "none"
  var to = content.getBoundingClientRect()
  content.style.transitionProperty = transition
  flipDialogResize(content, from, to, function () {
    var field = content.querySelector("[data-account-identity-form] input:not([type=hidden]):not([readonly]), [data-account-sender-name-form] input:not([type=hidden])")
    if (field) field.focus({ preventScroll: true })
  })
})

// htmx leaves the page as it was when a request fails, so the About page's
// update check says so itself.
function showAboutUpdateCheckFailure(e) {
  var check = e.target && e.target.closest && e.target.closest("#about-update-check")
  var status = check && check.querySelector("[data-about-update-status]")
  if (!status) return
  var message = document.createElement("p")
  message.className = "text-destructive"
  var xhr = e.detail && e.detail.xhr
  message.textContent = xhr && xhr.status
    ? goferT("js.settings.about.update_failed_status", { status: xhr.status })
    : goferT("js.settings.about.update_unreachable")
  status.replaceChildren(message)
}
document.addEventListener("htmx:responseError", showAboutUpdateCheckFailure)
document.addEventListener("htmx:sendError", showAboutUpdateCheckFailure)

// AI access comes back from each change as a new panel, with the dialog
// that makes a token open again when it needs fixing, or the new token's
// dialog. templui opens dialogs rendered open only at page load, so they're
// opened here once the panel is in place.
document.body.addEventListener("htmx:afterSettle", function () {
  if (!window.tui || !window.tui.dialog) return
  document.querySelectorAll("#mcp-settings-panel [data-tui-dialog]").forEach(function (root) {
    var content = root.querySelector("[data-tui-dialog-content]")
    if (content && content.getAttribute("data-tui-dialog-initial-open") === "true" && !content.open) window.tui.dialog.open(root)
  })
})
