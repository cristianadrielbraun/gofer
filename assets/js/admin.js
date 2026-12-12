(function () {
  "use strict"

  function bindTOTPVerification(form) {
    if (form.dataset.adminSecurityTotpBound === "true") return
    form.dataset.adminSecurityTotpBound = "true"

    var status = form.querySelector("[data-admin-security-totp-status]")
    var submit = form.querySelector("button[type='submit']")
    form.addEventListener("submit", function (event) {
      event.preventDefault()
      if (submit) submit.disabled = true
      if (status) {
        status.classList.remove("text-destructive")
        status.textContent = goferT("js.admin.verify.verifying")
      }

      fetch(form.action, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Accept": "application/json" },
        body: new URLSearchParams(new FormData(form)),
      }).then(function (response) {
        return response.json().catch(function () { return {} }).then(function (result) {
          if (!response.ok) throw new Error(result.error || goferT("js.admin.verify.failed"))
          // A change waiting for this verification is sent instead.
          if (!form.dispatchEvent(new CustomEvent("gofer:verified", { bubbles: true, cancelable: true }))) return
          window.location.assign(result.redirect || form.dataset.successRedirect || window.location.href)
        })
      }).catch(function (error) {
        if (status) {
          status.classList.add("text-destructive")
          status.textContent = error && error.message ? error.message : goferT("js.admin.verify.failed")
        }
        if (submit) submit.disabled = false
      })
    })
  }

  // Non-modal verification lets password-manager menus outside the dialog receive clicks.
  // Native non-modal dialogs do not handle Escape, so retain the expected dismissal here.
  document.addEventListener("keydown", function (event) {
    if (event.key !== "Escape" || event.defaultPrevented) return
    var root = document.getElementById("admin-security-verification-dialog")
    var panel = root && root.querySelector("dialog[open]")
    if (!panel) return
    window.tui.dialog.close(root)
    var trigger = document.querySelector('[data-tui-dialog-target="admin-security-verification-dialog"] button')
    if (trigger) trigger.focus()
  })

  function bind(root) {
    ;(root || document).querySelectorAll("[data-admin-security-totp]").forEach(bindTOTPVerification)
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", function () { bind(document) })
  } else {
    bind(document)
  }
  document.addEventListener("htmx:afterSwap", function (event) { bind(event.target) })
})();

(function () {
  "use strict"

  // Changes that need a recently verified session carry data-step-up. When
  // the page has the verification dialog, the session must verify again:
  // sending such a change opens verification first, and the change goes out
  // once it succeeds, with nothing typed into it lost. The server still
  // checks, so a page that missed the session going stale is refused there.
  var waiting = null

  function verificationDialog() {
    return document.getElementById("admin-security-verification-dialog")
  }

  document.addEventListener("submit", function (event) {
    var form = event.target
    if (!form || !form.matches || !form.matches("form[data-step-up]")) return
    var verification = verificationDialog()
    if (!verification || !window.tui || !window.tui.dialog) return
    event.preventDefault()
    var holder = form.closest("[data-tui-dialog]")
    if (holder === verification) holder = null
    waiting = { form: form, submitter: event.submitter && event.submitter.form === form ? event.submitter : null, holder: holder }
    // Verification can't be used under another modal dialog.
    if (holder) window.tui.dialog.close(holder)
    window.tui.dialog.open(verification)
  })

  // The verification forms announce success before leaving the page. The
  // change is sent as it was, without its submit handlers running again: a
  // form that asked a question first (data-confirm) doesn't ask twice.
  document.addEventListener("gofer:verified", function (event) {
    if (!waiting) return
    event.preventDefault()
    var change = waiting
    waiting = null
    if (change.submitter && change.submitter.name) {
      var pressed = document.createElement("input")
      pressed.type = "hidden"
      pressed.name = change.submitter.name
      pressed.value = change.submitter.value
      change.form.appendChild(pressed)
    }
    HTMLFormElement.prototype.submit.call(change.form)
  })

  // Closing verification without verifying returns to the change.
  document.addEventListener("close", function (event) {
    var verification = verificationDialog()
    if (!waiting || !verification || !verification.contains(event.target)) return
    var change = waiting
    waiting = null
    if (change.holder && window.tui && window.tui.dialog) window.tui.dialog.open(change.holder)
    // A setting changed in its row shows its value again as it still is.
    if (change.form.hasAttribute("data-admin-policy-inline")) window.location.reload()
  }, true)

  // A person's row actions fetch their dialog with htmx. It arrives rendered
  // open, but templui's dialog script opens such dialogs only at page load.
  document.addEventListener("htmx:afterSwap", function (event) {
    var target = (event.detail && event.detail.target) || event.target
    if (!target || !target.querySelectorAll || !window.tui || !window.tui.dialog) return
    target.querySelectorAll("[data-tui-dialog]").forEach(function (root) {
      var content = root.querySelector("[data-tui-dialog-content]")
      if (content && content.getAttribute("data-tui-dialog-initial-open") === "true") window.tui.dialog.open(root)
    })
  })

  // A dialog opened at an address of its own leaves that address in the
  // bar, so a reload would open it again. Once it closes, the page behind
  // it gets its own address back, without loading it again. "close" doesn't
  // bubble, so it's caught on its way down.
  document.addEventListener("close", function (event) {
    if (!event.target || event.target.tagName !== "DIALOG") return
    var main = document.querySelector("[data-admin-dialog-return]")
    if (!main) return
    var address = main.getAttribute("data-admin-dialog-return")
    main.removeAttribute("data-admin-dialog-return")
    if (!address || address.charAt(0) !== "/" || address.charAt(1) === "/") return
    if (window.location.pathname + window.location.search === address) return
    window.history.replaceState(window.history.state, "", address)
  }, true)
})();

(function () {
  "use strict"

  function clearNavigationLoading() {
    var main = document.getElementById("main-content")
    if (main) main.removeAttribute("aria-busy")
    var indicator = document.querySelector("[data-admin-navigation-loading]")
    if (indicator) {
      indicator.classList.add("hidden")
      indicator.classList.remove("flex")
      indicator.setAttribute("aria-hidden", "true")
    }
    document.querySelectorAll("[data-admin-navigation-link][aria-busy='true']").forEach(function (link) {
      link.removeAttribute("aria-busy")
    })
  }

  document.addEventListener("click", function (event) {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    var target = event.target
    var link = target && target.closest ? target.closest("[data-admin-navigation-link]") : null
    if (!link || (link.target && link.target !== "_self") || link.hasAttribute("download")) return

    var destination
    try {
      destination = new URL(link.href, window.location.href)
    } catch (_) {
      return
    }
    if (destination.origin !== window.location.origin) return
    var main = document.getElementById("main-content")
    var indicator = document.querySelector("[data-admin-navigation-loading]")
    if (!main || !indicator) return

    var label = indicator.querySelector("[data-admin-navigation-loading-label]")
    if (label) {
      var section = link.getAttribute("data-admin-navigation-label")
      label.textContent = section ? goferT("js.admin.loading_section", { section: section }) : goferT("js.admin.loading")
    }
    main.setAttribute("aria-busy", "true")
    link.setAttribute("aria-busy", "true")
    indicator.classList.remove("hidden")
    indicator.classList.add("flex")
    indicator.setAttribute("aria-hidden", "false")
  })

  window.addEventListener("pageshow", clearNavigationLoading)
})();

(function () {
  "use strict"

  function bindWebmailScope(root) {
    ;(root || document).querySelectorAll("[data-admin-webmail-scope-form]").forEach(function (form) {
      if (form.dataset.adminWebmailScopeBound === "true") return
      form.dataset.adminWebmailScopeBound = "true"
      var input = form.querySelector("[data-admin-webmail-scope]")
      if (!input) return
      input.addEventListener("change", function () {
        var destination = new URL(form.action, window.location.href)
        var userID = String(input.value || "").trim()
        if (userID) destination.searchParams.set("user_id", userID)
        else destination.searchParams.delete("user_id")
        window.location.assign(destination.toString())
      })
    })
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", function () { bindWebmailScope(document) })
  } else {
    bindWebmailScope(document)
  }
  document.addEventListener("htmx:afterSwap", function (event) { bindWebmailScope(event.target) })
})();

(function () {
  "use strict"

  // The Users page's selection: the people checked on the page or, once the
  // whole page is checked and the administrator asks for it, everyone the
  // list matches. The bar above the list says how many and offers the
  // changes; a change's dialog reads the selection from the list's inputs.
  function barOf(root) {
    return root ? root.querySelector("[data-admin-users-bulk]") : null
  }

  function show(element, shown) {
    if (element) element.hidden = !shown
  }

  function update(root) {
    var bar = barOf(root)
    if (!bar) return
    var boxes = Array.prototype.slice.call(root.querySelectorAll("[data-admin-users-select]"))
    var checked = boxes.filter(function (box) { return box.checked }).length
    var whole = boxes.length > 0 && checked === boxes.length
    var all = whole && bar.getAttribute("data-admin-users-bulk-all-selected") === "true"
    if (!all) bar.removeAttribute("data-admin-users-bulk-all-selected")
    bar.hidden = checked === 0
    var count = bar.querySelector("[data-admin-users-bulk-count]")
    if (count) count.textContent = goferTn("js.admin.users.selected", all ? parseInt(bar.getAttribute("data-matching"), 10) || checked : checked)
    show(bar.querySelector("[data-admin-users-bulk-select-matching]"), whole && !all)
    show(bar.querySelector("[data-admin-users-bulk-all-note]"), all)
    bar.querySelectorAll("[data-admin-users-bulk-all] input").forEach(function (input) { input.disabled = !all })
  }

  document.addEventListener("change", function (event) {
    var box = event.target
    if (!box || !box.matches || !box.matches("[data-admin-users-select], [data-admin-users-select-page]")) return
    var root = box.closest("[data-admin-users-results]")
    // templui's checkbox script checks the rest of the page on this same
    // event; count once it has.
    setTimeout(function () { update(root) }, 0)
  })

  document.addEventListener("click", function (event) {
    var target = event.target && event.target.closest ? event.target : null
    var root = target ? target.closest("[data-admin-users-results]") : null
    if (!root) return
    if (target.closest("[data-admin-users-bulk-select-matching]")) {
      barOf(root).setAttribute("data-admin-users-bulk-all-selected", "true")
      update(root)
    } else if (target.closest("[data-admin-users-bulk-clear]")) {
      root.querySelectorAll("[data-admin-users-select], [data-admin-users-select-page]").forEach(function (box) {
        box.checked = false
        box.indeterminate = false
      })
      barOf(root).removeAttribute("data-admin-users-bulk-all-selected")
      update(root)
    }
  })

  // What a change to many people did shows over the list it was made from.
  // The address goes back to that list, so reloading shows the list rather
  // than sending the change again.
  function showList() {
    var result = document.querySelector("[data-admin-users-bulk-result]")
    var list = result ? result.getAttribute("data-admin-users-list") : ""
    if (list && list.charAt(0) === "/" && window.location.pathname.indexOf("/admin/users/bulk/") === 0) {
      window.history.replaceState(null, "", list)
    }
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", showList)
  } else {
    showList()
  }
})();

// The two-factor requirement dialogs' preview follows the chosen second
// step, so the administrator sees what each sign-in needs: each line shows
// for the choice it names, and a preview that names its choices
// (data-admin-mfa-for) shows only for those.
document.addEventListener('change', function(event) {
  var choice = event.target
  if (!choice || !choice.matches || !choice.matches('[data-admin-mfa-choice] input[type="radio"]')) return
  var form = choice.closest('form')
  if (!form) return
  form.querySelectorAll('[data-admin-mfa-when]').forEach(function(line) {
    line.hidden = line.getAttribute('data-admin-mfa-when') !== choice.value
  })
  form.querySelectorAll('[data-admin-mfa-for]').forEach(function(preview) {
    preview.hidden = preview.getAttribute('data-admin-mfa-for').split(' ').indexOf(choice.value) < 0
  })
})

// An administrator's role fields offer groups only for a role that can be
// limited to some: the others always cover everyone.
document.addEventListener('change', function(event) {
  var choice = event.target
  if (!choice || !choice.matches || !choice.matches('[data-admin-role-choice] input[type="radio"]')) return
  var form = choice.closest('form')
  var groups = form && form.querySelector('[data-admin-role-groups]')
  if (groups) groups.hidden = choice.getAttribute('data-admin-role-scopable') !== 'true'
})

// A named policy's setting chosen with checkboxes, such as the ways to
// sign in: checking or unchecking an option chooses "Only these", so the
// change isn't lost under "Not set".
document.addEventListener('change', function(event) {
  var box = event.target
  if (!box || !box.matches || !box.matches('[data-admin-policy-only] [data-admin-policy-options] input[type="checkbox"]')) return
  var only = box.closest('[data-admin-policy-only]').querySelector('input[type="radio"][value="set"]')
  if (only) only.checked = true
})

// A policy setting changed in its row, with a switch, a dropdown or text,
// is sent as soon as it changes, text when its field is left. A change with consequences opens the setting's
// dialog instead, to say what it will do before it's made.
document.addEventListener('change', function(event) {
  var control = event.target
  if (!control || !control.closest) return
  var form = control.closest('form[data-admin-policy-inline]')
  if (!form) return
  var value
  if (control.matches('[data-admin-policy-switch]')) {
    value = control.checked ? 'true' : 'false'
    var hidden = form.querySelector('[data-admin-policy-switch-value]')
    if (hidden) hidden.value = value
  } else if (control.matches('[data-admin-policy-select]')) {
    value = control.value
  } else if (control.matches('[data-admin-policy-text]')) {
    // Text is sent when the field is left, with what it says then.
    value = control.value.trim()
  } else {
    return
  }
  // Picking the choice it already has changes nothing.
  if (value === form.getAttribute('data-admin-policy-current')) return
  // Splitting no list gives one empty value, which emptied text would match.
  var confirm = (form.getAttribute('data-admin-policy-confirm') || '').split(' ').filter(Boolean)
  if (confirm.indexOf(value) >= 0) {
    window.location.assign(form.getAttribute('data-admin-policy-confirm-path') + '?value=' + encodeURIComponent(value))
    return
  }
  form.requestSubmit()
})

// The Jobs page follows its jobs: a change to any of them fetches the lists
// again, at most once a second, and not while a Stop dialog is open, which
// would close it; that waits until the dialog has closed.
function followAdminJobs() {
  var root = document.querySelector('[data-admin-jobs]')
  if (!root || !window.EventSource || !window.htmx) return
  var timer = null
  function refresh() {
    timer = null
    if (root.querySelector('[data-tui-dialog-open="true"]')) {
      timer = setTimeout(refresh, 1000)
      return
    }
    window.htmx.ajax('GET', root.getAttribute('data-admin-jobs-list-path'), { target: root.querySelector('[data-admin-jobs-list]'), swap: 'outerHTML' })
  }
  var source = new EventSource('/api/admin/events')
  source.addEventListener('admin-job', function () {
    if (!timer) timer = setTimeout(refresh, 1000)
  })
  window.addEventListener('pagehide', function () { source.close() })
}
if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', followAdminJobs)
} else {
  followAdminJobs()
}
