// The search field in the Settings sidebar (settings_search.templ). The list
// of settings comes from the server when the field is first used; typing
// filters it here and shows it in place of the categories. A result opens its
// section the way the sidebar's own link does, then scrolls to the setting
// and marks it for a moment.
;(function () {
  if (window.GoferSettingsSearch) return

  // The list's HTML, or the request for it. A failed one is asked for again.
  var list = null
  // The setting to show once its section, or the part of it that loads by
  // itself, is on the page.
  var wanted = null
  var unmark = 0
  // How long a setting stays marked, as in input.css, and how long to wait
  // for one that hasn't come.
  var MARK_MS = 2600
  var WAIT_MS = 10000

  // fold writes text the way it is compared: lowercase, without accents.
  // map gives the place in text each folded character came from.
  function fold(text) {
    var folded = ""
    var map = []
    Array.from(String(text || "")).reduce(function (at, character) {
      var plain = character.normalize("NFD").replace(/[\u0300-\u036f]/g, "").toLowerCase()
      for (var i = 0; i < plain.length; i++) map.push({ start: at, end: at + character.length })
      folded += plain
      return at + character.length
    }, 0)
    return { text: folded, map: map }
  }

  function words(query) {
    return fold(query).text.split(/\s+/).filter(Boolean)
  }

  // startsWord says whether a word in text begins with part. Chinese isn't
  // written with spaces, so there any place counts.
  function startsWord(text, part) {
    if (/^\p{Script=Han}/u.test(part)) return text.indexOf(part) !== -1
    for (var at = text.indexOf(part); at !== -1; at = text.indexOf(part, at + 1)) {
      if (at === 0 || !/[\p{L}\p{N}]/u.test(text.charAt(at - 1))) return true
    }
    return false
  }

  // rank says how well an entry matches, lower being better, or 0 when one
  // of the words isn't in it. Its title counts most, then its other names,
  // where it is, and its description.
  function rank(entry, parts) {
    var total = 0
    for (var i = 0; i < parts.length; i++) {
      var part = parts[i]
      var at = entry.title.indexOf(part)
      if (at === 0) total += 1
      else if (startsWord(entry.title, part)) total += 2
      else if (startsWord(entry.words, part)) total += 3
      else if (at > 0) total += 4
      else if (startsWord(entry.place, part)) total += 6
      else if (startsWord(entry.description, part)) total += 8
      else return 0
    }
    return total / parts.length
  }

  // find gives the indexes of the entries that match query, best first.
  // Equal matches keep the order of the pages.
  function find(entries, query) {
    var parts = words(query)
    if (!parts.length) return []
    return entries.map(function (entry, index) {
      return { index: index, rank: rank(entry, parts) }
    }).filter(function (match) { return match.rank > 0 }).sort(function (a, b) {
      return a.rank - b.rank || a.index - b.index
    }).map(function (match) { return match.index })
  }

  // ranges are the parts of title that match query, in order and without
  // overlaps.
  function ranges(title, query) {
    var folded = fold(title)
    var found = []
    words(query).forEach(function (part) {
      var at = folded.text.indexOf(part)
      if (at !== -1) found.push([folded.map[at].start, folded.map[at + part.length - 1].end])
    })
    found.sort(function (a, b) { return a[0] - b[0] || b[1] - a[1] })
    return found.reduce(function (merged, range) {
      var last = merged[merged.length - 1]
      if (last && range[0] <= last[1]) last[1] = Math.max(last[1], range[1])
      else merged.push(range)
      return merged
    }, [])
  }

  function field() { return document.querySelector("[data-settings-search-input]") }
  function panel() { return document.querySelector("[data-settings-search-panel]") }
  function results() {
    var root = document.querySelector("[data-settings-search-results]")
    return root ? Array.from(root.querySelectorAll("[data-settings-search-result]")) : []
  }
  function shownResults() { return results().filter(function (result) { return !result.hidden }) }
  function activeResult() { return document.querySelector('[data-settings-search-result][aria-selected="true"]') }

  function load() {
    if (!list) {
      list = fetch("/settings/search", { headers: { Accept: "text/html" }, credentials: "same-origin" }).then(function (response) {
        // Signed out, the request ends at the sign-in page instead.
        if (!response.ok || response.redirected) throw new Error("settings list unavailable")
        return response.text()
      })
      list.catch(function () { list = null })
    }
    return list
  }

  function setActive(result) {
    results().forEach(function (other) {
      var active = other === result
      other.setAttribute("aria-selected", active ? "true" : "false")
      other.classList.toggle("bg-sidebar-accent", active)
      other.classList.toggle("hover:bg-sidebar-accent/60", !active)
    })
    var input = field()
    if (!input) return
    if (result) {
      input.setAttribute("aria-activedescendant", result.id)
      result.scrollIntoView({ block: "nearest" })
    } else input.removeAttribute("aria-activedescendant")
  }

  function markTitle(result, query) {
    var title = result.querySelector("[data-settings-search-title]")
    var text = title.textContent
    var pieces = []
    var at = 0
    ranges(text, query).forEach(function (range) {
      pieces.push(text.slice(at, range[0]))
      var mark = document.createElement("mark")
      mark.textContent = text.slice(range[0], range[1])
      pieces.push(mark)
      at = range[1]
    })
    pieces.push(text.slice(at))
    title.replaceChildren.apply(title, pieces.filter(function (piece) { return piece !== "" }))
  }

  // show puts the results for what's typed in the sidebar, or the
  // categories back when nothing is.
  function show() {
    var input = field()
    var box = panel()
    if (!input || !box) return
    var query = input.value.trim()
    var categories = document.querySelector("[data-settings-categories]")
    var key = document.querySelector("[data-settings-search-key]")
    var clear = document.querySelector("[data-settings-search-clear]")
    box.hidden = !query
    if (categories) categories.hidden = !!query
    if (key) key.hidden = !!query
    if (clear) clear.classList.toggle("hidden", !query)
    input.setAttribute("aria-expanded", query ? "true" : "false")
    if (!query) {
      setActive(null)
      return
    }
    var status = box.querySelector("[data-settings-search-status]")
    load().then(function (html) {
      if (field() !== input || input.value.trim() !== query) return
      var root = box.querySelector("[data-settings-search-results]")
      if (!root.firstElementChild) {
        root.innerHTML = html
        results().forEach(function (result, index) { result.goferOrder = index })
      }
      var all = results().sort(function (a, b) { return a.goferOrder - b.goferOrder })
      var matches = find(all.map(entryOf), query)
      all.forEach(function (result) { result.hidden = true })
      matches.forEach(function (index) {
        var result = all[index]
        result.hidden = false
        markTitle(result, query)
        root.appendChild(result)
      })
      status.textContent = matches.length ? goferTn("js.settings.search.results", matches.length) : goferT("js.settings.search.none")
      setActive(shownResults()[0] || null)
      box.scrollTop = 0
    }).catch(function () {
      if (field() === input && input.value.trim() === query) status.textContent = goferT("js.settings.search.failed")
    })
  }

  function entryOf(result) {
    if (!result.goferEntry) {
      var place = result.querySelector("[data-settings-search-place]")
      result.goferEntry = {
        title: fold(result.querySelector("[data-settings-search-title]").textContent).text,
        place: fold(place ? place.textContent : "").text,
        words: fold(result.dataset.settingsSearchWords).text,
        description: fold(result.dataset.settingsSearchDescription).text,
      }
    }
    return result.goferEntry
  }

  function clearSearch() {
    var input = field()
    if (!input) return
    input.value = ""
    show()
    input.focus()
  }

  function loading() {
    var main = document.getElementById("main-content")
    return !!main && main.hasAttribute("data-navigation-pending")
  }

  function wantedSetting() {
    return wanted && document.querySelector('#settings-content [data-setting-anchor="' + wanted.anchor + '"]')
  }

  // scrollPane is what scrolls a Settings page. It stays when the page in it
  // is replaced.
  function scrollPane() {
    var content = document.getElementById("settings-content")
    return content && content.parentElement
  }

  // openTab opens the tab a setting is in. A page that has just come can show
  // a tab that isn't the open one, or hide the one that is: HTMX gives the tab
  // the class of the one it replaces, and its own back once the page settles.
  // Its style tells without a layout, which would take the page to its top.
  function openTab(target) {
    var tab = target && target.closest('[data-slot="tabs-content"]')
    if (!tab || !window.templ || !window.templ.tabs) return
    if (!tab.hasAttribute("data-hidden") && window.getComputedStyle(tab).display !== "none") return
    window.templ.tabs.setActive(tab.closest('[data-slot="tabs"]'), tab.getAttribute("data-templ-value"), false)
  }

  // reveal scrolls to the wanted setting and marks it, if it's on the page.
  // A section shows a copy of itself while it loads (navigation.js), so it
  // starts there and goes on in the real page. Parts that load by themselves
  // can also move the setting or replace it, so it stays wanted for as long as
  // it's marked.
  function reveal() {
    if (!wanted) return
    if (Date.now() > wanted.until) {
      wanted = null
      return
    }
    var waiting = loading()
    var target = wantedSetting()
    // Most security settings aren't on the page until the person verifies.
    // What asks for that is shown in their place.
    if (!target && !waiting) target = document.querySelector("#settings-content [data-security-step-up]")
    if (!target) return
    openTab(target)
    // The mark leaves out the space between the setting and the line above it.
    // Set each time, as HTMX gives elements with an id their own style back
    // once the page settles.
    var style = window.getComputedStyle(target)
    target.style.setProperty("--setting-found-top", (parseFloat(style.paddingTop) || 0) - (parseFloat(style.paddingBottom) || 0) + "px")
    if (!wanted.scrolled) {
      var still = window.matchMedia("(prefers-reduced-motion: reduce)").matches
      target.scrollIntoView({ block: "center", behavior: still ? "auto" : "smooth" })
    }
    // Tab goes on from the setting, to its control. A field in it that has
    // the focus already, such as the one for a code, keeps it. The copy can't
    // be focused.
    if (!waiting) {
      var active = document.activeElement
      if (!target.contains(active) && (!wanted.focused || !active || active === document.body)) {
        target.setAttribute("tabindex", "-1")
        target.focus({ preventScroll: true })
      }
      wanted.focused = true
    }
    if (target === wanted.target) return
    if (!waiting) wanted.until = Date.now() + MARK_MS
    wanted.target = target
    // Back and Forward only know addresses without it.
    if (window.location.hash === "#" + wanted.anchor) history.replaceState(history.state, "", window.location.pathname + window.location.search)
    mark(target, waiting)
  }

  // mark draws the frame around a setting. It stays while the page is still
  // loading and starts to fade in the real one.
  function mark(target, waiting) {
    document.querySelectorAll("[data-setting-found]").forEach(function (old) { old.removeAttribute("data-setting-found") })
    // Reading the size lets the mark start over on the same setting.
    void target.offsetWidth
    target.setAttribute("data-setting-found", waiting ? "loading" : "")
    clearTimeout(unmark)
    if (waiting) return
    unmark = setTimeout(function () {
      target.removeAttribute("data-setting-found")
      target.style.removeProperty("--setting-found-top")
    }, MARK_MS)
  }

  function want(anchor) {
    wanted = anchor ? { anchor: anchor, until: Date.now() + WAIT_MS, target: null, focused: false, scrolled: false } : null
  }

  // open shows a result: its section, through the sidebar's link to it, and
  // then the setting. False leaves the link to the browser.
  function open(result) {
    var section = result.dataset.settingsSearchSection
    var link = document.querySelector('[data-settings-sidebar-link][data-settings-sidebar-value="' + section + '"]')
    if (!link) return false
    setActive(result)
    want(result.dataset.settingsSearchAnchor)
    // The open section isn't loaded again. Its address tells which it is: the
    // sidebar's links say so in another way after a page load.
    if (window.location.pathname.replace(/\/+$/, "") !== "/settings/" + section) link.click()
    reveal()
    return true
  }

  document.addEventListener("focusin", function (event) {
    if (event.target.matches && event.target.matches("[data-settings-search-input]")) load().catch(function () {})
  })

  document.addEventListener("input", function (event) {
    if (event.target.matches && event.target.matches("[data-settings-search-input]")) show()
  })

  // Before navigation.js, which would open the section without the setting.
  window.addEventListener("click", function (event) {
    var target = event.target && event.target.closest ? event.target : null
    if (!target) return
    if (target.closest("[data-settings-search-clear]")) {
      clearSearch()
      return
    }
    // Another section opened meanwhile isn't the wanted one.
    if (event.isTrusted && target.closest("a[href]")) wanted = null
    var result = target.closest("[data-settings-search-result]")
    if (!result || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    if (open(result)) event.preventDefault()
  }, true)

  document.addEventListener("keydown", function (event) {
    if (event.defaultPrevented || event.isComposing || event.metaKey || event.ctrlKey || event.altKey) return
    var input = field()
    if (!input) return
    if (event.target !== input) {
      if (event.key !== "/" || !input.getClientRects().length) return
      if (event.target.closest && event.target.closest("input, textarea, select, [contenteditable='true']")) return
      if (document.querySelector("[data-slot='dialog-content'][data-open]")) return
      event.preventDefault()
      input.focus()
      input.select()
      return
    }
    if (event.key === "Escape" && input.value) {
      event.preventDefault()
      event.stopPropagation()
      clearSearch()
      return
    }
    if (!input.value.trim()) return
    var shown = shownResults()
    if (!shown.length) return
    var at = shown.indexOf(activeResult())
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault()
      var step = event.key === "ArrowDown" ? 1 : -1
      setActive(shown[(at + step + shown.length) % shown.length])
    } else if (event.key === "Enter") {
      event.preventDefault()
      ;(shown[at] || shown[0]).click()
    }
  }, true)

  // On the window, so after navigation.js has said that the page is loaded,
  // and before the new page is drawn without the mark.
  var swapTop = 0
  window.addEventListener("htmx:afterSwap", function () {
    reveal()
    var pane = scrollPane()
    swapTop = wanted && pane ? pane.scrollTop : 0
  })
  // When settling hid the setting's tab, the page went to its top. It's put
  // back where it was, so that it doesn't scroll down a second time.
  document.addEventListener("htmx:afterSettle", function () {
    openTab(wantedSetting())
    var pane = scrollPane()
    if (wanted && pane && pane.scrollTop < swapTop) pane.scrollTop = swapTop
    swapTop = 0
    reveal()
  })

  // Once someone scrolls on, a part that loads late mustn't take them back.
  ;["wheel", "touchmove"].forEach(function (name) {
    window.addEventListener(name, function () { if (wanted && wanted.target) wanted.scrolled = true }, { passive: true })
  })

  // A result opened in its own tab, or a link to one setting.
  if (/^\/settings\//.test(window.location.pathname) && /^#[a-z0-9-]+$/.test(window.location.hash)) {
    want(window.location.hash.slice(1))
    if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", reveal)
    else reveal()
  }

  window.GoferSettingsSearch = { find: find, fold: fold, ranges: ranges, open: open, reveal: reveal }
})()
