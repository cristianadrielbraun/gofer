// The folder picker the dialogs that choose folders share
// (folder_picker.templ). Typing in its search field shows the folders whose
// account, name or path has the text, so a parent's name finds the folders
// inside it too. An account with no folder left is hidden, unless it has a
// row that stays (data-folder-picker-keep), such as its New folder row,
// which is then named for the search. A row another filter left out
// (data-folder-picker-out), such as a rule for another folder in the rules
// list, stays hidden whatever is typed.
;(function () {
  // filter applies the search field of the picker inside root and returns
  // the text typed, trimmed. A new folder's name field being typed in goes.
  function filter(root) {
    if (!root) return ""
    var search = root.querySelector("[data-folder-picker-search]")
    var typed = search ? search.value.trim() : ""
    var query = typed.toLowerCase()
    var visible = 0
    // The dialog is as wide as its widest folder: hiding folders would
    // narrow it while typing, so it keeps the width it opened with.
    var box = root.closest('[data-slot="dialog-content"]')
    if (box && window.templ && window.templ.dialog.isOpen(box) && !box.style.width && box.offsetWidth) box.style.width = box.offsetWidth + "px"
    root.querySelectorAll("[data-folder-picker-create-form]").forEach(function (form) { form.remove() })
    root.querySelectorAll("[data-folder-picker-new-label]").forEach(function (label) {
      label.textContent = typed ? goferT("js.mail.move.new_folder_named", { name: typed }) : goferT("js.mail.move.new_folder")
    })
    root.querySelectorAll("[data-folder-picker-account]").forEach(function (account) {
      var matches = 0
      account.querySelectorAll("[data-folder-picker-row]").forEach(function (row) {
        row.hidden = row.hasAttribute("data-folder-picker-out") || (query !== "" && (row.dataset.searchText || "").indexOf(query) === -1)
        if (!row.hidden) matches++
      })
      account.hidden = matches === 0 && !account.querySelector("[data-folder-picker-keep]")
      visible += matches
    })
    var empty = root.querySelector("[data-folder-picker-empty]")
    if (empty) empty.classList.toggle("hidden", visible !== 0)
    return typed
  }

  // startCreate names a new folder in the list, where it will be: at the
  // top of an account (data-folder-picker-create-parent "") or inside the
  // folder whose button was pressed. Once the server made it, made(folder)
  // decides what the picker does with it; an error shows under the name.
  function startCreate(button, made) {
    var root = button && button.closest('[data-slot="dialog-content"]')
    if (!root) return
    root.querySelectorAll("[data-folder-picker-create-form]").forEach(function (form) { form.remove() })
    var account = button.getAttribute("data-folder-picker-create-account") || ""
    var parent = button.getAttribute("data-folder-picker-create-parent") || ""
    var depth = Number(button.getAttribute("data-folder-picker-create-depth") || 0)
    if (!account) return
    var search = root.querySelector("[data-folder-picker-search]")

    var form = document.createElement("form")
    form.setAttribute("data-folder-picker-create-form", "")
    form.className = "py-1 pr-6"
    form.style.paddingLeft = (24 + Math.min(depth, 8) * 16) + "px"
    var line = document.createElement("div")
    line.className = "flex items-center gap-1.5"
    var input = document.createElement("input")
    input.type = "text"
    input.autocomplete = "off"
    input.placeholder = goferT("js.folders.name")
    input.setAttribute("aria-label", goferT("js.mail.move.new_folder_name"))
    input.className = "h-7 min-w-0 flex-1 rounded-md border border-input bg-background px-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-1 focus:ring-ring"
    input.value = search ? search.value.trim() : ""
    var create = document.createElement("button")
    create.type = "submit"
    create.className = "h-7 shrink-0 rounded-md bg-primary px-2.5 text-xs font-medium text-primary-foreground disabled:opacity-50"
    create.textContent = goferT("js.mail.move.create")
    var problem = document.createElement("p")
    problem.className = "mt-1 hidden text-xs text-destructive"
    line.appendChild(input)
    line.appendChild(create)
    form.appendChild(line)
    form.appendChild(problem)

    var row = button.closest("[data-folder-picker-row]") || button
    row.insertAdjacentElement("afterend", form)
    input.focus()
    input.select()

    input.addEventListener("keydown", function (event) {
      // Escape closes only the new folder's field, not the dialog.
      if (event.key !== "Escape") return
      event.preventDefault()
      event.stopPropagation()
      form.remove()
    })
    form.addEventListener("submit", function (event) {
      event.preventDefault()
      // The picker can sit inside another form, such as a rule's.
      event.stopPropagation()
      var name = input.value.trim()
      if (!name || create.disabled) return
      create.disabled = true
      input.disabled = true
      problem.classList.add("hidden")
      var body = new URLSearchParams()
      body.set("name", name)
      body.set("parent", parent)
      fetch("/api/accounts/" + encodeURIComponent(account) + "/folders", { method: "POST", headers: { Accept: "application/json" }, body: body })
        .then(function (response) {
          if (response.ok) return response.json()
          return response.text().then(function (text) {
            throw new Error(response.status >= 500 && response.status !== 502 ? goferT("js.mail.move.create_failed") : String(text || "").trim())
          })
        })
        .then(function (folder) {
          if (!folder || !folder.id) throw new Error(goferT("js.mail.move.create_failed"))
          if (window.goferRefreshSidebarAccount) window.goferRefreshSidebarAccount(account)
          return made(folder)
        })
        .catch(function (err) {
          create.disabled = false
          input.disabled = false
          problem.textContent = err && err.message ? err.message : goferT("js.mail.move.create_failed")
          problem.classList.remove("hidden")
          input.focus()
        })
    })
  }

  // A closed picker sizes itself again when next opened: its folders may
  // have changed.
  document.addEventListener("dialog-close", function (event) {
    var box = event.target
    if (box && box.matches && box.matches('[data-slot="dialog-content"]') && box.querySelector("[data-folder-picker-list]")) box.style.width = ""
  }, true)

  // A picker can sit inside a form, such as a rule's: typing in its own
  // fields neither submits that form nor counts as changing it.
  document.addEventListener("change", function (event) {
    if (event.target.closest && event.target.closest("[data-folder-picker-search], [data-folder-picker-create-form]")) event.stopPropagation()
  }, true)
  document.addEventListener("keydown", function (event) {
    if (event.key === "Enter" && event.target.matches && event.target.matches("[data-folder-picker-search]")) event.preventDefault()
  })

  // A folder field (folderFieldView) opens the picker in its dialog.
  // Picking a folder fills the field and closes the picker, and the field's
  // value says it changed, which redraws or sends the form around it where
  // that is asked for. A new folder, made in the picker, is chosen once
  // made.
  // The picker's dialog moves to the end of the page as it opens, out of
  // its field, so a choice in it finds the field by the field's button,
  // which names the dialog.
  function fieldOf(element) {
    var dialog = element && element.closest("[data-folder-field-dialog]")
    var opener = null
    if (dialog && dialog.id) {
      document.querySelectorAll("[data-folder-field-open]").forEach(function (button) {
        if (button.getAttribute("data-folder-field-open") === dialog.id) opener = button
      })
    }
    var field = opener ? opener.closest("[data-folder-field]") : element && element.closest("[data-folder-field]")
    if (!opener) opener = field && field.querySelector("[data-folder-field-open]")
    return field && opener ? { field: field, id: opener.getAttribute("data-folder-field-open") } : null
  }

  function chooseInField(picker, value, template) {
    var input = picker.field.querySelector("[data-folder-field-value]")
    var shown = picker.field.querySelector("[data-folder-field-shown]")
    if (!input) return
    if (shown && template) shown.replaceChildren(template.content.cloneNode(true))
    var dialog = document.getElementById(picker.id) || picker.field
    dialog.querySelectorAll("[data-folder-field-choice]").forEach(function (choice) {
      choice.setAttribute("aria-selected", choice.getAttribute("data-folder-field-choice") === value ? "true" : "false")
    })
    if (window.templ && window.templ.dialog) window.templ.dialog.close(picker.id)
    if (input.value === value) return
    input.value = value
    input.dispatchEvent(new Event("change", { bubbles: true }))
  }

  document.addEventListener("click", function (event) {
    var target = event.target
    if (!target || !target.closest) return
    var open = target.closest("[data-folder-field-open]")
    if (open) {
      var opening = fieldOf(open)
      var root = opening && document.getElementById(opening.id)
      if (!root || !window.templ || !window.templ.dialog) return
      var search = root.querySelector("[data-folder-picker-search]")
      if (search) search.value = ""
      filter(root)
      window.templ.dialog.open(opening.id)
      var selected = root.querySelector('[data-folder-field-choice][aria-selected="true"]')
      if (selected) selected.scrollIntoView({ block: "center" })
      if (search && window.matchMedia("(pointer: fine)").matches) search.focus()
      return
    }
    var create = target.closest("[data-folder-field-create]")
    if (create) {
      var making = fieldOf(create)
      if (!making) return
      var prefix = making.field.getAttribute("data-folder-field-id-prefix") || ""
      startCreate(create, function (folder) {
        chooseInField(making, prefix + folder.id, null)
      })
      return
    }
    var choice = target.closest("[data-folder-field-choice]")
    if (choice && !choice.disabled) {
      var picker = fieldOf(choice)
      if (picker) chooseInField(picker, choice.getAttribute("data-folder-field-choice"), choice.querySelector("template[data-folder-field-shown-template]"))
    }
  })

  document.addEventListener("input", function (event) {
    var search = event.target
    if (!search.matches || !search.matches("[data-folder-picker-search]")) return
    var root = search.closest("[data-folder-field-dialog]")
    if (root) filter(root)
  })

  window.goferFolderPicker = { filter: filter, startCreate: startCreate }
})()
