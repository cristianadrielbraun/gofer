// List rows are sized in rem so they grow with the root font size on small screens; this
// converts those sizes to the pixels the virtual lists position rows with.
// How long opening a thread waits for its messages before showing
// placeholders (VirtualMailList.toggleThreadExpand).
var THREAD_PLACEHOLDER_WAIT = 100

// The root size is read once a frame: a list being set up asks many times,
// and each read made the browser restyle the page.
var listRootFontPx = 0
function listRemPx(rem) {
  if (!listRootFontPx) {
    listRootFontPx = parseFloat(window.getComputedStyle(document.documentElement).fontSize) || 16
    requestAnimationFrame(function () { listRootFontPx = 0 })
  }
  return Math.round(rem * listRootFontPx)
}

// fanInElements brings elements in the way a new list's rows arrive: each
// fades in first and then drops into place from above, slightly bigger as if
// dropped, one after another (25ms apart, the last at most 150ms after the
// first), each after delay ms. The calendar sidebar in Mail brings its events in
// the same way. Callers skip it when the user prefers reduced motion.
function fanInElements(nodes, delay) {
  delay = delay || 0
  for (var j = 0; j < nodes.length; j++) {
    nodes[j].style.opacity = ""
    if (typeof nodes[j].animate !== "function") continue
    nodes[j].animate([
      { opacity: 0, translate: "0 -18px", scale: "1.01" },
      { opacity: 1, offset: 0.55 },
      { opacity: 1, translate: "0 0", scale: "1" },
    ], { duration: 220, delay: delay + Math.min(150, j * 25), easing: "cubic-bezier(0, 0, 0.6, 1)", fill: "backwards" })
  }
}

// fanOutElement takes away one row of a list that's leaving, the way a
// folder's rows go when switching folders: it drops back and shrinks a
// little before it fades, so it reads as moving away. Each row goes 25ms
// after the one above it (index), the last at most 150ms after the first.
// The calendar sidebar's events leave the same way.
function fanOutElement(node, index) {
  return node.animate([
    { opacity: 1, translate: "0 0", scale: "1" },
    { opacity: 1, offset: 0.45 },
    { opacity: 0, translate: "0 18px", scale: "0.99" },
  ], { duration: 220, delay: Math.min(150, index * 25), easing: "cubic-bezier(0.4, 0, 1, 1)", fill: "forwards" })
}

// Search results show where they are in a band (data-search-group): along
// the top of every card, 1.5rem, and above a table row's columns, 1.25rem,
// once per run of rows from one place (input.css). getHeight adds it to
// those rows.
function mailSearchBandRem(viewMode) {
  return viewMode === "table" ? 1.25 : 1.5
}

// listTableRowRem is the height of a table row (--list-table-row) or of a
// row in a thread opened in the table (--list-table-sub-row), in rem, as
// input.css sizes them; a style can make them shorter. fallback is used
// when the page has no such size.
function listTableRowRem(name, fallback) {
  var rem = parseFloat(window.getComputedStyle(document.documentElement).getPropertyValue(name))
  return rem > 0 ? rem : fallback
}

// Mail card rows are shorter on small screens, where they use a fixed phone layout
// (see the small-screen mail list styles).
function mailCardRowRem() {
  return window.matchMedia("(max-width: 1023.98px)").matches ? 5.25 : 7.0625
}

// Contact rows use one 4rem phone layout on small screens, in either view.
// Cards are one or two lines beside the avatar, as many as the card layout
// uses (.contact-card in input.css); two lines, the default, is 3.875rem.
function contactRowRem(viewMode, lines) {
  if (window.matchMedia("(max-width: 1023.98px)").matches) return 4
  if (viewMode === "table") return listTableRowRem("--list-table-row", 2.75)
  return lines === 1 ? 3.125 : 3.875
}

// How many lines the contact card layout uses (ui-settings.js).
function contactCardLineCount() {
  return window.GoferListLayouts ? window.GoferListLayouts.contactCardLines() : 2
}

// Slides entering rows into place from JavaScript, one whole pixel at a time.
// A CSS transition, a fade or a scale leaves the row on its own layer at
// fractional positions, where Chrome draws its text blurry until it settles.
// Whole-pixel offsets set frame by frame keep the text sharp all the way.
//
// MAX_ROW_SLIDE caps how far a row slides; at 0 rows appear in place, as any
// slide's last whole-pixel step read as a small jump once it landed.
var MAX_ROW_SLIDE = 0

function slideRowsInWholePixels(nodes, duration, offsetY, delay, stagger) {
  offsetY = Math.max(-MAX_ROW_SLIDE, Math.min(MAX_ROW_SLIDE, offsetY))
  if (!nodes.length || Math.round(offsetY) === 0) return
  var rows = []
  for (var i = 0; i < nodes.length; i++) {
    var node = nodes[i]
    var base = node.style.transform || ""
    node.style.transition = "none"
    node.style.transform = base + " translateY(" + Math.round(offsetY) + "px)"
    // Reads back the browser's spelling, to notice when the list moves the row.
    rows.push({ node: node, base: base, last: node.style.transform, delay: delay + Math.min(120, i * stagger), done: false })
  }
  var start = null
  function frame(now) {
    if (start === null) start = now
    var pending = false
    for (var j = 0; j < rows.length; j++) {
      var row = rows[j]
      if (row.done) continue
      // The list positioned the row again (a scroll or re-render); leave it there.
      if (row.node.style.transform !== row.last) {
        row.done = true
        row.node.style.transition = ""
        continue
      }
      var t = Math.min(1, Math.max(0, (now - start - row.delay) / duration))
      // Eases out but still moves at the end, about 0.4 of its starting
      // speed. An ease that stops gently held the row a pixel short for a few
      // frames, and its last whole-pixel step then read as a small jump.
      var p = (2 * t - 0.6 * t * t) / 1.4
      var y = Math.round(offsetY * (1 - p))
      row.node.style.transform = y === 0 ? row.base : row.base + " translateY(" + y + "px)"
      row.last = row.node.style.transform
      if (t >= 1) {
        row.done = true
        row.node.style.transition = ""
      } else {
        pending = true
      }
    }
    if (pending) requestAnimationFrame(frame)
  }
  requestAnimationFrame(frame)
}

// Rows of the other layout, shared by the mail and contacts lists. Each list
// fetches the rows it loads again in the other layout while idle, so a switch
// between cards and table is made from them with no request. A list gives:
//   otherViewRows (Map), otherViewGeneration, otherViewPending, otherViewTimer
//   otherViewRowSelector  the rows in a reply, such as ".mail-list-item[data-email-id]"
//   otherViewRowId(el)    a row's id
//   otherViewURL(viewMode, start, limit)
//   otherViewEnabled()    false where the list doesn't fetch ahead
//   otherViewReplyAttrs() extra attributes for a reply built from stored rows
// and cache (position to { id, html }) and totalCount, as both lists have.
var otherViewRowsMethods = {
  otherViewMode() {
    return this.viewMode === "table" ? "cards" : "table"
  },

  // Called when the rows change meaning, such as a new folder or filters.
  // otherViewGeneration tells a late fetch so.
  dropOtherViewRows() {
    this.otherViewRows.clear()
    this.otherViewGeneration++
    this.otherViewPending = []
    if (this.otherViewTimer) clearTimeout(this.otherViewTimer)
    this.otherViewTimer = null
  },

  // queueOtherViewRows fetches a range just loaded again in the other layout
  // once the page is idle, so a switch finds it ready. Ranges loaded close
  // together go in one quiet batch.
  queueOtherViewRows(start, end) {
    if (!this.otherViewEnabled()) return
    this.otherViewPending.push([start, end])
    if (this.otherViewTimer) return
    var list = this
    this.otherViewTimer = setTimeout(function () {
      list.otherViewTimer = null
      var idle = window.requestIdleCallback || function (fn) { return setTimeout(fn, 0) }
      idle(function () { list.fetchOtherViewRows() })
    }, 400)
  },

  async fetchOtherViewRows() {
    var ranges = this.otherViewPending
    this.otherViewPending = []
    var generation = this.otherViewGeneration
    var mode = this.otherViewMode()
    for (var i = 0; i < ranges.length; i++) {
      var start = ranges[i][0]
      var end = ranges[i][1]
      try {
        var html = await this.fetchHTML(this.otherViewURL(mode, start, end - start + 1))
        if (generation !== this.otherViewGeneration || mode !== this.otherViewMode()) return
        var template = document.createElement("template")
        template.innerHTML = html
        var rows = template.content.querySelectorAll(this.otherViewRowSelector)
        for (var j = 0; j < rows.length; j++) this.otherViewRows.set(mode + ":" + this.otherViewRowId(rows[j]), rows[j].outerHTML)
      } catch (_) {
        // A switch then asks the server, as before.
      }
    }
  },

  // otherViewReply builds, from the other layout's stored rows, the reply the
  // server would give for the rows from rangeStart to rangeEnd, as one reply
  // for each run of them stored, or null when the rows on screen, first to
  // last, aren't all stored. Rows further away load from the server as they
  // used to, so none shows a state older than the refresh that follows. The
  // current layout's rows are all kept for switching back.
  otherViewReply(viewMode, first, last, rangeStart, rangeEnd) {
    for (var pos = first; pos <= last; pos++) {
      var item = this.cache.get(pos)
      if (!item || !item.id || !this.otherViewRows.has(viewMode + ":" + item.id)) return null
    }
    var positions = Array.from(this.cache.keys()).sort(function (a, b) { return a - b })
    var replies = []
    var run = null
    var template = document.createElement("template")
    for (var i = 0; i < positions.length; i++) {
      var p = positions[i]
      var cached = this.cache.get(p)
      var stored = cached && cached.id ? this.otherViewRows.get(viewMode + ":" + cached.id) : null
      if (cached && cached.id && cached.html) this.otherViewRows.set(this.viewMode + ":" + cached.id, cached.html)
      if (!stored || p < rangeStart || p > rangeEnd) {
        run = null
        continue
      }
      template.innerHTML = stored
      var row = template.content.firstElementChild
      if (!row) continue
      row.dataset.position = String(p)
      if (!run || run.end !== p - 1) {
        run = { start: p, end: p, rows: [] }
        replies.push(run)
      }
      run.end = p
      run.rows.push(row.outerHTML)
    }
    var list = this
    return replies.map(function (r) {
      return '<div data-local-view-switch data-view-mode="' + viewMode + '" data-total-count="' + list.totalCount + '"' +
        list.otherViewReplyAttrs() + ' data-window-start="' + r.start + '" data-window-end="' + r.end + '">' +
        r.rows.join("") + "</div>"
    })
  },
}

class VirtualMailList {
  constructor(container, options) {
    this.container = container
    this.root = container.closest("#mail-list") || container.parentElement || container
    this.folderID = options.folderID || "inbox"
    try { this.searchScope = JSON.parse(this.root.dataset.mailSearchScope || "null") } catch (_) { this.searchScope = null }
    this.viewMode = options.viewMode || container.dataset.viewMode || "cards"
    this.navigationMode = (options.navigationMode || container.dataset.navigationMode) === "pagination" ? "pagination" : "infinite"
    this.itemHeight = listRemPx(this.viewMode === "table" ? listTableRowRem("--list-table-row", 2.75) : mailCardRowRem())
    this.subItemHeight = listRemPx(this.viewMode === "table" ? listTableRowRem("--list-table-sub-row", 2) : 3)
    // The thread's margins, padding and bottom line, until it is measured.
    this.expandedThreadGap = 15
    // Thread messages being fetched, by the row's email id.
    this.threadFetches = new Map()
    this.overscan = 10

    this.cache = new Map()
    this.indexById = new Map()
    // Rows of the other layout, by "<view mode>:<email id>" (otherViewRowsMethods).
    this.otherViewRowSelector = ".mail-list-item[data-email-id]"
    this.otherViewRows = new Map()
    this.otherViewGeneration = 0
    this.otherViewPending = []
    this.otherViewTimer = null
    this.loadedRanges = []
    this.totalCount = 0
    this.displayTotalCount = 0
    this.effectiveCount = 0
    this.windowStart = 0
    this.selectedEmailId = this.searchScope ? new URLSearchParams(window.location.search).get("selected") : null
    this.nextCursor = null
    this.hasMore = true
    this.isLoading = false
    this.activeFetches = new Set()
    this.newEmailCount = 0
    this.syncState = { active: false, current: 0, total: 0 }
    this.syncBannerDelay = 3000
    this.syncBannerMinVisible = 800
    this.syncBannerLargeRemaining = 1000
    this.syncBannerShowTimer = null
    this.syncBannerHideTimer = null
    this.syncBannerShownAt = 0
    this.filters = this.readFiltersFromURL()
    // Messages read while the Unread filter is on, which the list keeps
    // until its filters change (keepRead).
    this.keptRead = []
    this.sidebarTag = this.readSidebarTagFromURL()
    this.refreshInFlight = null
    this.refreshQueued = false
    this.refreshQueuedOptions = null
    this.windowedMode = false
    this.windowThreshold = 20000
    this.chunkSize = 100
    this.chunkBuffer = 2
    this.pageSize = parseInt(container.dataset.pageSize) || 50
    this.pageStart = parseInt(container.dataset.windowStart) || 0
    this.loadingSkeletonMinDuration = 180
    this.loadingDirection = null
    this.pendingLoadStart = null
    this.pendingLoadEnd = null
    this.loadError = null
    this.frontierDown = -1
    this.frontierUp = 0
    this.activeChunkFetches = new Set()

    this.prevFirst = null
    this.prevLast = null

    this.spacerTop = null
    this.spacerBottom = null
    this.itemsContainer = null
    this.bannerEl = null
    this.loaderEl = null
    this.transitionOverlay = null
    this.edgeSkeletonEl = null

    this.rowPool = []
    this.visibleRows = new Map()
    this.rowByIndex = new Map()
    this.poolSlack = 6

    this.expandedThreads = new Map()
    this._offsetCache = null
    this._offsetCacheLen = -1
    this._offsetCacheStart = -1

    this.container.style.overflowAnchor = "none"
    this.applyPaneLayoutDensity()
    this.bindEvents()
  }

  isStackedPaneLayout() {
    var main = this.root && this.root.closest ? this.root.closest("#main-content") : null
    if (!main) main = document.getElementById("main-content")
    return !!(main && main.dataset.mailPaneLayout === "stacked")
  }

  mailListFetchLimit() {
    return this.isStackedPaneLayout() ? 32 : 50
  }

  selectedFetchLimit() {
    return this.isStackedPaneLayout() ? 52 : 80
  }

  applyPaneLayoutDensity() {
    var stacked = this.isStackedPaneLayout()
    var overscan = stacked ? 6 : 10
    var chunkSize = stacked ? 60 : 100
    var poolSlack = stacked ? 4 : 6
    var changed = this.overscan !== overscan || this.chunkSize !== chunkSize || this.poolSlack !== poolSlack
    this.overscan = overscan
    this.chunkSize = chunkSize
    this.poolSlack = poolSlack
    if (changed) {
      this.prevFirst = null
      this.prevLast = null
      this.trimRowPool()
    }
  }

  trimRowPool() {
    if (!this.itemsContainer || this.rowPool.length === 0) return
    var needed = Math.ceil(this.container.clientHeight / this.itemHeight) + this.overscan * 2 + this.poolSlack
    for (var i = this.rowPool.length - 1; i >= 0 && this.rowPool.length > needed; i--) {
      var row = this.rowPool[i]
      if (this.visibleRows.has(row)) continue
      row.remove()
      this.rowPool.splice(i, 1)
    }
  }

  rowHTML(item, viewMode) {
    if (!item) return ""
    return item.html || ""
  }

  setCachedRow(pos, id, html, viewMode) {
    var existing = this.cache.get(pos)
    if (existing && existing.id !== id && this.indexById.get(existing.id) === pos) this.indexById.delete(existing.id)
    var item = existing && existing.id === id ? existing : { id: id, html: "" }
    item.id = id
    item.html = html
    // Search results: where the row is, and whether its location band shows.
    var opening = html.slice(0, html.indexOf(">") + 1)
    var location = opening.match(/ data-search-location="([^"]*)"/)
    item.searchLocation = location ? location[1] : ""
    item.searchGroup = opening.indexOf(" data-search-group") !== -1
    this.cache.set(pos, item)
    this.indexById.set(id, pos)
  }

  itemsURLForView(viewMode, start, limit, options) {
    options = options || {}
    var selected = options.selected !== undefined ? options.selected : this.selectedEmailId
    var includeKnownTotal = options.knownTotal !== false
    var url = "/mail/folder/" + this.folderID + "/items?start=" + start + "&limit=" + limit + "&view=" + encodeURIComponent(viewMode === "table" ? "table" : "cards")
    if (selected) url += "&selected=" + encodeURIComponent(selected)
    if (includeKnownTotal && this.totalCount >= 0) url += "&known_total=" + encodeURIComponent(this.totalCount)
    return this.withFilterParams(url)
  }

  _rebuildOffsets() {
    if (this._offsetCacheLen === this.effectiveCount && this._offsetCacheStart === this.windowStart) return
    this._offsetCache = new Array(this.effectiveCount + 1)
    this._offsetCache[0] = 0
    for (var i = 0; i < this.effectiveCount; i++) {
      this._offsetCache[i + 1] = this._offsetCache[i] + this.getHeight(this.windowStart + i)
    }
    this._offsetCacheLen = this.effectiveCount
    this._offsetCacheStart = this.windowStart
  }

  totalHeight() {
    if (this.effectiveCount === 0) return 0
    this._rebuildOffsets()
    return this._offsetCache[this.effectiveCount]
  }

  // scrollToOffset scrolls to rows that may not be drawn yet. The browser
  // caps a scroll at the content it has, so the window gets its full height
  // first; the next render sizes the spacers properly.
  scrollToOffset(offset) {
    if (this.spacerBottom) this.spacerBottom.style.height = this.totalHeight() + "px"
    this.container.scrollTop = offset
  }

  offsetAtPosition(pos) {
    if (pos <= this.windowStart) return 0
    this._rebuildOffsets()
    var rel = pos - this.windowStart
    if (rel >= this.effectiveCount) return this._offsetCache[this.effectiveCount]
    return this._offsetCache[rel]
  }

  positionAtOffset(targetOffset) {
    if (this.effectiveCount === 0) return this.windowStart
    if (targetOffset <= 0) return this.windowStart
    this._rebuildOffsets()
    var lo = 0, hi = this.effectiveCount
    while (lo < hi) {
      var mid = (lo + hi) >> 1
      if (this._offsetCache[mid + 1] <= targetOffset) lo = mid + 1
      else hi = mid
    }
    return this.windowStart + Math.min(lo, this.effectiveCount - 1)
  }

  getHeight(pos) {
    var item = this.cache.get(pos)
    if (!item) return this.itemHeight
    var rowHeight = this.itemHeight + (item.searchGroup ? listRemPx(mailSearchBandRem(this.viewMode)) : 0)
    var expanded = this.expandedThreads.get(item.id)
    if (expanded && expanded.subCount) {
      if (expanded.measuredHeight) return expanded.measuredHeight
      var gap = this.viewMode === "table" ? 0 : this.expandedThreadGap
      return rowHeight + expanded.subCount * this.subItemHeight + gap
    }
    return rowHeight
  }

  invalidateOffsets() {
    this._offsetCacheLen = -1
    this._offsetCacheStart = -1
    this._offsetCache = null
  }

  captureExpandedThreads() {
    if (!this.expandedThreads || this.expandedThreads.size === 0) return null
    var snapshot = new Map()
    this.expandedThreads.forEach(function (thread, emailId) {
      if (!thread || thread.collapsing) return
      // An in-flight response belongs to this exact expansion. Keep its
      // identity across a refresh, including before the placeholders appear.
      snapshot.set(emailId, {
        thread: thread,
        threadId: this.getThreadDataAttr(emailId) || "",
        fetch: this.threadFetches.get(emailId),
      })
    }, this)
    return snapshot.size > 0 ? snapshot : null
  }

  restoreExpandedThreads(snapshot) {
    if (!snapshot || typeof snapshot.forEach !== "function") return
    var restored = new Map()
    snapshot.forEach(function (entry, emailId) {
      var pos = this.indexById.get(emailId)
      if (pos === undefined) return
      var item = this.cache.get(pos)
      if (!item || !item.html) return
      var tmp = document.createElement("div")
      tmp.innerHTML = this.rowHTML(item, this.viewMode)
      var node = tmp.firstElementChild
      if (!node || node.dataset.hasThread !== "true") return
      var nextThreadId = node.dataset.threadId || ""
      if (entry.threadId && nextThreadId && entry.threadId !== nextThreadId) return
      restored.set(emailId, entry.thread)
      if (entry.fetch) this.threadFetches.set(emailId, entry.fetch)
    }, this)
    this.expandedThreads = restored
    this.invalidateOffsets()
  }

  // forgetThreadHeights drops the heights open threads were measured at, for
  // a new layout: cards and table rows differ, so a thread keeps none of them.
  forgetThreadHeights() {
    if (!this.expandedThreads) return
    this.expandedThreads.forEach(function (thread) { thread.measuredHeight = 0 })
  }

  // threadShellHeight is the height an open thread's shell needs: its row,
  // its messages and the gap before the next row. The messages are measured
  // by their content, which their opening animation doesn't cut short, and
  // not through the shell: that is drawn at the guessed height, and
  // scrollHeight never reads less than it, so a guess that was too tall
  // stayed. Each message is a little shorter than the guess, so the space
  // under an open thread grew with every message in it.
  threadShellHeight(shell) {
    var main = shell.firstElementChild
    var sub = shell.querySelector(":scope > .thread-sub-items")
    if (!main || !sub) return Math.ceil(shell.scrollHeight || 0)
    var style = window.getComputedStyle(sub)
    var subHeight = sub.scrollHeight +
      (parseFloat(style.borderTopWidth) || 0) + (parseFloat(style.borderBottomWidth) || 0) +
      (parseFloat(style.marginTop) || 0) + (parseFloat(style.marginBottom) || 0)
    var gap = this.viewMode === "table" ? 0 : this.expandedThreadGap
    return Math.ceil(main.getBoundingClientRect().height + subHeight + gap)
  }

  updateExpandedThreadMeasuredHeight(emailId, shell) {
    var expanded = this.expandedThreads.get(emailId)
    if (!expanded || !shell) return
    var measured = this.threadShellHeight(shell)
    if (measured <= 0) return
    if (Math.abs((expanded.measuredHeight || 0) - measured) <= 1) return
    expanded.measuredHeight = measured
    this.invalidateOffsets()
    // Measured while the list is being drawn, the rows after it are placed
    // again before that draw ends, so they never show a frame at the guess.
    if (this._renderDepth) this._measuredDuringRender = true
    else this.scheduleMeasuredLayoutRefresh()
  }

  scheduleMeasuredLayoutRefresh() {
    if (this._threadMeasureRaf) return
    var self = this
    var schedule = typeof requestAnimationFrame === "function"
      ? requestAnimationFrame
      : function (fn) { return setTimeout(fn, 16) }
    this._threadMeasureRaf = schedule(function () {
      self._threadMeasureRaf = null
      self.prevFirst = null
      self.prevLast = null
      self.render()
    })
  }

  setupDOM() {
    this.spacerTop = document.createElement("div")
    this.spacerBottom = document.createElement("div")
    this.itemsContainer = document.createElement("div")

    this.container.innerHTML = ""
    this.appendStickySearchGroup()
    this.container.appendChild(this.spacerTop)
    this.container.appendChild(this.itemsContainer)
    this.container.appendChild(this.spacerBottom)
    this.itemsContainer.style.position = "relative"
    this.itemsContainer.style.minWidth = "0"
    this.itemsContainer.style.overflowAnchor = "none"
  }

  showEdgeSkeleton(direction) {
    if (direction !== "up" || !this.itemsContainer) return
    if (!this.edgeSkeletonEl) {
      this.edgeSkeletonEl = document.createElement("div")
      this.edgeSkeletonEl.style.position = "absolute"
      this.edgeSkeletonEl.style.left = "0"
      this.edgeSkeletonEl.style.right = "0"
      this.edgeSkeletonEl.style.top = "0"
      this.edgeSkeletonEl.style.zIndex = "30"
      this.edgeSkeletonEl.style.pointerEvents = "none"
      this.itemsContainer.appendChild(this.edgeSkeletonEl)
    }
    this.edgeSkeletonEl.style.height = this.itemHeight + "px"
    this.edgeSkeletonEl.innerHTML = this.createSkeleton().outerHTML
  }

  hideEdgeSkeleton() {
    if (!this.edgeSkeletonEl) return
    this.edgeSkeletonEl.remove()
    this.edgeSkeletonEl = null
  }

  bindEvents() {
    var self = this
    var rafId = null
    this.container.addEventListener("scroll", function () {
      if (rafId) return
      rafId = requestAnimationFrame(function () {
        self.render({ scrolling: true })
        rafId = null
      })
    })
    if (this.root) {
      this.root.addEventListener("click", function (e) {
        if (self.navigationMode !== "pagination") return
        var prev = e.target.closest && e.target.closest("[data-mail-page-prev]")
        var next = e.target.closest && e.target.closest("[data-mail-page-next]")
        if (!prev && !next) return
        e.preventDefault()
        if (self.isLoading || (prev && prev.disabled) || (next && next.disabled)) return
        var targetStart = prev ? self.pageStart - self.pageSize : self.pageStart + self.pageSize
        self.loadPage(targetStart, { preserveSelection: true }).catch(function () {})
      })
    }
  }

  // Capture focus just before replacing the rows. A request may have been
  // in flight while the user moved to a different message or the search box.
  focusedMailRowSelector() {
    var control = document.activeElement
    if (!control || !this.itemsContainer.contains(control)) return null
    if (control.matches("[data-thread-toggle]")) {
      return '[data-thread-toggle="' + this.cssEscape(control.dataset.threadToggle) + '"]:not([hidden] *)'
    }
    // The row's own message can also be one of its children.
    if (!control.matches(".mail-list-item > a, .thread-sub-item > a")) return null
    var row = control.parentElement.dataset
    if (row.subEmailId) return '[data-sub-email-id="' + this.cssEscape(row.subEmailId) + '"]:not([hidden] *) > a'
    return '.mail-list-item[data-email-id="' + this.cssEscape(row.emailId) + '"]:not([hidden] *) > a'
  }

  // While scrolling, only rows coming into view change: they get their selection
  // marks and htmx here, and the toolbar and select-all controls are left alone
  // unless loaded rows were dropped. Syncing those measures the toolbar, which
  // made Chrome lay out the whole page for every row scrolled in.
  render(options) {
    var scrolling = !!(options && options.scrolling)
    this.applyPaneLayoutDensity()
    this.updateStickySearchGroup()
    var scrollTop = this.container.scrollTop
    var clientHeight = this.container.clientHeight
    if (this.effectiveCount === 0) {
      var stale = this.captureListTransition()
      this.hideEdgeSkeleton()
      this.spacerTop.style.height = "0px"
      this.spacerBottom.style.height = "0px"
      this.rowPool = []
      this.visibleRows.clear()
      this.rowByIndex.clear()
      var syncing = this.syncState && this.syncState.active
      var syncCount = syncing ? this.syncCountLabel() : ""
      var subtitle = syncing
        ? (this.syncActionLabel() + (syncCount ? " (" + syncCount + ")" : "..."))
        : goferT("js.mail.empty.folder")
      this.itemsContainer.innerHTML =
        '<div class="flex flex-col items-center justify-center py-20 px-4 text-center">' +
          '<div class="empty-icon-box size-16 rounded-2xl bg-muted/50 flex items-center justify-center mb-4 raised">' +
            '<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" class="size-7 text-muted-foreground/40" data-lucide="icon">' +
              '<polyline points="22 12 16 12 14 15 10 15 8 12 2 12"/>' +
              '<path d="M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z"/>' +
            '</svg>' +
          '</div>' +
          '<h3 class="font-semibold text-sm mb-1">' + (syncing ? goferT("js.mail.sync.folder") : goferT("js.mail.empty.title")) + '</h3>' +
          '<p class="text-xs text-muted-foreground">' + subtitle + '</p>' +
        '</div>'
      if (stale) this.fanOutLeavingRows(stale.rows, new Set())
      return
    }

    this._rebuildOffsets()

    var first = this.positionAtOffset(Math.max(0, scrollTop - this.overscan * this.itemHeight))
    var last = this.positionAtOffset(Math.min(this.totalHeight(), scrollTop + clientHeight + this.overscan * this.itemHeight))
    last = Math.min(last, this.windowStart + this.effectiveCount - 1)

    if (first === this.prevFirst && last === this.prevLast) {
      this.maybeLoadAtEdges(first, last)
      return
    }
    this.prevFirst = first
    this.prevLast = last

    this.ensureRangeLoaded(first, last)
    this.maybeLoadAtEdges(first, last)
    if (this.evictFarChunks(first, last)) {
      scrolling = false
      scrollTop = this.container.scrollTop
      this._rebuildOffsets()
      first = this.positionAtOffset(Math.max(0, scrollTop - this.overscan * this.itemHeight))
      last = this.positionAtOffset(Math.min(this.totalHeight(), scrollTop + clientHeight + this.overscan * this.itemHeight))
      last = Math.min(last, this.windowStart + this.effectiveCount - 1)
      this.prevFirst = first
      this.prevLast = last
    }

    this.spacerTop.style.height = "0px"
    this.spacerBottom.style.height = "0px"
    var height = this.totalHeight() + "px"
    if (this.itemsContainer.style.height !== height) this.itemsContainer.style.height = height

    var focusSelector = (options && options.focusSelector) || this.focusedMailRowSelector()
    this._renderDepth = (this._renderDepth || 0) + 1
    var stamped
    try {
      stamped = this.renderPooled(first, last)
      if (this._measuredDuringRender && this._renderDepth === 1) {
        this._measuredDuringRender = false
        // Only the rows' places change: renderPooled keeps the content it
        // has already stamped. The next frame then fills the visible range
        // again, which the new height may have grown or shrunk.
        this.renderPooled(first, last)
        this.scheduleMeasuredLayoutRefresh()
      }
    } finally {
      this._renderDepth--
      this._measuredDuringRender = false
    }
    if (scrolling) {
      for (var i = 0; i < stamped.length; i++) {
        if (typeof window.syncMailRowSelection === "function") window.syncMailRowSelection(stamped[i])
        if (typeof htmx !== "undefined") htmx.process(stamped[i])
      }
    } else {
      this.syncSelectionClasses(this.itemsContainer)
      if (typeof window.syncMailSelectionControls === "function") window.syncMailSelectionControls()
      if (typeof htmx !== "undefined") htmx.process(this.itemsContainer)
    }

    if (focusSelector) {
      var control = this.itemsContainer.querySelector(focusSelector)
      if (control && document.activeElement !== control) control.focus({ preventScroll: true })
    }
    if (this.container.scrollTop !== scrollTop) {
      this.container.scrollTop = scrollTop
    }
  }

  ensureRowPool() {
    var needed = Math.ceil(this.container.clientHeight / this.itemHeight) + this.overscan * 2 + this.poolSlack
    while (this.rowPool.length < needed) {
      var shell = document.createElement("div")
      shell.style.position = "absolute"
      shell.style.left = "0"
      shell.style.right = "0"
      // No will-change: a row on its own compositor layer loses subpixel text
      // smoothing in Chrome, and bold or colored text looked blurry.
      shell.hidden = true
      this.itemsContainer.appendChild(shell)
      this.rowPool.push(shell)
    }
  }

  acquireRow(index) {
    if (this.rowByIndex.has(index)) return this.rowByIndex.get(index)
    for (var i = 0; i < this.rowPool.length; i++) {
      var row = this.rowPool[i]
      if (!this.visibleRows.has(row)) {
        this.visibleRows.set(row, index)
        this.rowByIndex.set(index, row)
        return row
      }
    }
    return null
  }

  releaseRow(row) {
    var idx = this.visibleRows.get(row)
    if (idx !== undefined) this.rowByIndex.delete(idx)
    this.visibleRows.delete(row)
    row.hidden = true
  }

  // Returns the shells that got a mail row's content.
  renderPooled(first, last) {
    this.ensureRowPool()
    var stamped = []
    var entries = Array.from(this.visibleRows.entries())
    for (var i = 0; i < entries.length; i++) {
      var idx = entries[i][1]
      if (idx < first || idx > last) this.releaseRow(entries[i][0])
    }
    for (var pos = first; pos <= last; pos++) {
      if (this.rowByIndex.has(pos)) continue
      var row = this.acquireRow(pos)
      if (!row) continue
      if (this.stampRow(row, pos)) stamped.push(row)
    }
    var vis = Array.from(this.visibleRows.entries())
    for (var j = 0; j < vis.length; j++) {
      if (this.stampRow(vis[j][0], vis[j][1])) stamped.push(vis[j][0])
    }
    return stamped
  }

  // Returns whether the shell got a mail row's content.
  stampRow(shell, index) {
    var item = this.cache.get(index)
    if (shell.hidden) shell.hidden = false
    var transform = "translateY(" + this.offsetAtPosition(index) + "px)"
    if (shell.style.transform !== transform) shell.style.transform = transform
    var height = this.getHeight(index) + "px"
    if (shell.style.height !== height) shell.style.height = height
    if (!item) {
      if (shell._mailRenderSkeleton === true && shell._mailRenderViewMode === this.viewMode) return false
      shell._mailRenderSkeleton = true
      shell._mailRenderId = ""
      shell._mailRenderHTML = ""
      shell._mailRenderExpandedHTML = ""
      shell._mailRenderExpandedSubCount = 0
      shell._mailRenderExpandedEntering = false
      shell._mailRenderExpandedCollapsing = false
      shell._mailRenderViewMode = this.viewMode
      shell.className = ""
      shell.removeAttribute("data-thread-entering")
      shell.removeAttribute("data-thread-collapsing")
      shell.innerHTML = this.createSkeleton().outerHTML
      if (this.viewMode === "cards" && typeof window.applyMailCardLayoutSettings === "function") window.applyMailCardLayoutSettings(shell)
      return false
    }
    var expanded = this.expandedThreads.get(item.id)
    var expandedHTML = expanded && expanded.html ? expanded.html : ""
    var expandedSubCount = expanded ? (expanded.subCount || 0) : 0
    var expandedEntering = !!(expanded && expanded.entering)
    var expandedCollapsing = !!(expanded && expanded.collapsing)
    if (
      shell._mailRenderSkeleton === false &&
      shell._mailRenderId === item.id &&
      shell._mailRenderHTML === item.html &&
      shell._mailRenderExpandedHTML === expandedHTML &&
      shell._mailRenderExpandedSubCount === expandedSubCount &&
      shell._mailRenderExpandedEntering === expandedEntering &&
      shell._mailRenderExpandedCollapsing === expandedCollapsing &&
      shell._mailRenderViewMode === this.viewMode
    ) {
      return false
    }
    shell._mailRenderSkeleton = false
    shell._mailRenderId = item.id
    shell._mailRenderHTML = item.html
    shell._mailRenderExpandedHTML = expandedHTML
    shell._mailRenderExpandedSubCount = expandedSubCount
    shell._mailRenderExpandedEntering = expandedEntering
    shell._mailRenderExpandedCollapsing = expandedCollapsing
    shell._mailRenderViewMode = this.viewMode
    shell.className = ""
    shell.removeAttribute("data-thread-entering")
    shell.removeAttribute("data-thread-collapsing")
    shell.innerHTML = this.rowHTML(item, this.viewMode)
    if (this.viewMode === "cards" && typeof window.applyMailCardLayoutSettings === "function") window.applyMailCardLayoutSettings(shell)
    var row = shell.querySelector(".mail-list-item") || shell.firstElementChild
    if (!row) return true
    var anchor = row.querySelector("a")
    if (!anchor) return true
    if (item.id === this.selectedEmailId) {
      anchor.classList.remove("envelope")
      anchor.classList.add("envelope-active")
    } else {
      anchor.classList.remove("envelope-active")
      anchor.classList.add("envelope")
    }
    var toggle = row.querySelector("[data-thread-toggle]")
    if (expanded && expanded.html) {
      shell.className = "mail-list-thread-slot"
      if (expanded.entering) shell.setAttribute("data-thread-entering", "")
      else shell.removeAttribute("data-thread-entering")
      if (expanded.collapsing) shell.setAttribute("data-thread-collapsing", "")
      else shell.removeAttribute("data-thread-collapsing")
      var mainRow = document.createElement("div")
      mainRow.className = "mail-list-thread-main"
      if (item.searchGroup) mainRow.setAttribute("data-search-group", "")
      anchor.style.height = ""
      anchor.setAttribute("aria-expanded", "true")
      if (expanded.placeholder) anchor.setAttribute("aria-busy", "true")
      if (toggle) {
        toggle.setAttribute("data-expanded", "")
        toggle.setAttribute("aria-expanded", "true")
      }
      mainRow.appendChild(row)

      var subContainer = document.createElement("div")
      subContainer.className = "thread-sub-items"
      subContainer.innerHTML = expanded.html

      shell.replaceChildren(mainRow, subContainer)
      this.syncSelectionClasses(shell)
      if (typeof window.syncMailRowSelection === "function") window.syncMailRowSelection(shell)
      this.updateExpandedThreadMeasuredHeight(item.id, shell)
      return true
    }
    if (toggle) {
      toggle.removeAttribute("data-expanded")
      toggle.setAttribute("aria-expanded", "false")
      anchor.setAttribute("aria-expanded", "false")
      anchor.removeAttribute("aria-busy")
    }
    anchor.style.height = ""
    return true
  }

  setSyncState(active, current, total, meta) {
    meta = meta || {}
    this.syncState = {
      active: !!active,
      current: current || 0,
      total: total || 0,
      accountName: meta.accountName || meta.account_name || meta.name || "",
      accountEmail: meta.accountEmail || meta.account_email || meta.email || "",
      folderName: meta.folderName || meta.current_folder || meta.folder_name || "",
      folderRole: meta.folderRole || meta.folder_role || "",
      provider: meta.provider || "",
      mode: meta.mode || "",
      refreshOnly: !!(meta.refreshOnly || meta.refresh_only),
      totalEstimated: !!(meta.totalEstimated || meta.total_estimated),
    }
    if (this.totalCount === 0) {
      this.prevFirst = null
      this.prevLast = null
      this.render()
    }
    this.updateSyncHeader()
  }

  syncUsesIndeterminateProgress() {
    var state = this.syncState || {}
    return !!(state.refreshOnly || state.totalEstimated || !(state.total > 0))
  }

  syncActionLabel() {
    var state = this.syncState || {}
    if (state.refreshOnly && state.provider === "gmail_api" && state.mode === "repair") return goferT("js.sync.repairing_gmail")
    if (state.refreshOnly && state.provider === "gmail_api") return goferT("js.mail.sync.gmail_labels")
    if (state.refreshOnly) return goferT("js.mail.sync.mailbox_state")
    return goferT("js.mail.sync.folder")
  }

  syncDetailLabel() {
    var state = this.syncState || {}
    var parts = []
    var account = state.accountEmail || state.accountName || ""
    if (account) parts.push(account)
    if (state.folderName) parts.push(state.folderName)
    return parts.join(" · ")
  }

  syncNumber(value) {
    value = Math.max(0, Number(value) || 0)
    return goferNumber(value)
  }

  syncCountLabel() {
    var state = this.syncState || {}
    var current = Math.max(0, Number(state.current) || 0)
    var total = Math.max(0, Number(state.total) || 0)
    var verb = state.refreshOnly ? "refreshed" : "fetched"
    if (!this.syncUsesIndeterminateProgress() && total > 0) {
      return this.syncNumber(current) + " / " + this.syncNumber(total) + " " + verb
    }
    if (current > 0) return this.syncNumber(current) + " " + verb
    return ""
  }

  syncHeaderText() {
    var detail = this.syncDetailLabel()
    return this.syncActionLabel() + (detail ? ": " + detail : "")
  }

  createMailRow(html) {
    var row = document.createElement("div")
    row.innerHTML = html
    return row.firstChild
  }

  collectRenderedRows() {
    var rows = new Map()
    if (!this.itemsContainer) return rows
    for (var i = 0; i < this.itemsContainer.children.length; i++) {
      var node = this.itemsContainer.children[i]
      var row = node.classList.contains("mail-list-item") ? node : node.querySelector(".mail-list-item")
      if (!row || !row.dataset.emailId) continue
      rows.set(row.dataset.emailId, {
        row: row,
        slot: node.classList.contains("mail-list-thread-slot") ? node : null,
      })
    }
    return rows
  }

  // A shell back in the pool is hidden but still holds the row it last
  // showed. It isn't on screen, so it has no place to move from: taking its
  // empty box for one dropped that row in from the top of the list.
  captureRenderedLayout() {
    var layout = new Map()
    if (!this.itemsContainer) return layout
    for (var i = 0; i < this.itemsContainer.children.length; i++) {
      var node = this.itemsContainer.children[i]
      if (node.hidden) continue
      var row = node.classList.contains("mail-list-item") ? node : node.querySelector(".mail-list-item")
      if (!row || !row.dataset.emailId) continue
      layout.set(row.dataset.emailId, node.getBoundingClientRect())
    }
    return layout
  }

  captureListTransition() {
    if (this.prefersReducedMotion()) return null
    var rows = new Map()
    if (!this.itemsContainer) return { rows: rows }
    for (var i = 0; i < this.itemsContainer.children.length; i++) {
      var node = this.itemsContainer.children[i]
      // Pooled shells aren't on screen (see captureRenderedLayout).
      if (node.hidden) continue
      var row = node.classList.contains("mail-list-item") ? node : node.querySelector(".mail-list-item")
      if (!row || !row.dataset.emailId) continue
      var anchor = row.querySelector("a")
      var visualRect = anchor ? anchor.getBoundingClientRect() : node.getBoundingClientRect()
      var shellRect = node.getBoundingClientRect()
      rows.set(row.dataset.emailId, {
        rect: shellRect,
        visualTopOffset: visualRect.top - shellRect.top,
        html: row.outerHTML,
      })
    }
    return { rows: rows }
  }

  prefersReducedMotion() {
    return window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches
  }

  // appendStickySearchGroup adds the band that pins a run of search results'
  // location to the top of the list (updateStickySearchGroup).
  appendStickySearchGroup() {
    this.stickySearchGroup = document.createElement("div")
    this.stickySearchGroup.className = "mail-search-sticky"
    this.stickySearchGroup.hidden = true
    this.stickySearchGroup.setAttribute("aria-hidden", "true")
    this.container.appendChild(this.stickySearchGroup)
  }

  // updateStickySearchGroup keeps the location of the topmost table row's run
  // of search results pinned under the column names once that run's own
  // band has scrolled away. The next run's band pushes it up as it arrives.
  updateStickySearchGroup() {
    var sticky = this.stickySearchGroup
    if (!sticky) return
    var hide = function () { if (!sticky.hidden) sticky.hidden = true }
    // Only the table groups rows under one band; every card has its own.
    if (!this.searchScope || this.viewMode !== "table" || this.effectiveCount === 0) return hide()
    var scrollTop = this.container.scrollTop
    var top = this.positionAtOffset(scrollTop)
    var item = this.cache.get(top)
    if (!item || !item.searchLocation) return hide()
    var start = top
    while (start > this.windowStart) {
      var previous = this.cache.get(start - 1)
      if (!previous || previous.searchLocation !== item.searchLocation) break
      start--
    }
    // The run's own band is still in view.
    if (this.offsetAtPosition(start) >= scrollTop) return hide()
    var band = listRemPx(mailSearchBandRem(this.viewMode))
    var shift = 0
    var last = Math.min(this.windowStart + this.effectiveCount - 1, top + 3)
    for (var next = top + 1; next <= last; next++) {
      var nextItem = this.cache.get(next)
      if (!nextItem) break
      if (nextItem.searchGroup) {
        shift = Math.min(0, this.offsetAtPosition(next) - scrollTop - band)
        break
      }
    }
    if (sticky._location !== item.searchLocation) {
      sticky._location = item.searchLocation
      var decode = document.createElement("textarea")
      decode.innerHTML = item.searchLocation
      sticky.innerHTML = '<div class="mail-search-location-strip"><svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" class="size-3 shrink-0"><path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/></svg><span class="truncate"></span></div>'
      sticky.querySelector("span").textContent = decode.value
    }
    if (sticky.hidden) sticky.hidden = false
    // In the table it pins below the column names, which pin at the top. It
    // tucks a pixel under them (they draw above it), so a fractional height
    // can't leave a gap for the rows to show through.
    var columns = this.viewMode === "table" ? this.container.querySelector(".mail-list-table-header") : null
    var pinnedTop = (columns ? Math.max(0, parseFloat(getComputedStyle(columns).height) - 1) : 0) + "px"
    if (sticky.style.top !== pinnedTop) sticky.style.top = pinnedTop
    // The band lines up with the rows' own bands; the next run's pushes it.
    var strip = sticky.firstElementChild
    var anchor = this.itemsContainer && this.itemsContainer.querySelector(".mail-list-item > a")
    if (anchor) {
      var anchorRect = anchor.getBoundingClientRect()
      var left = (anchorRect.left - sticky.getBoundingClientRect().left) + "px"
      var width = anchorRect.width + "px"
      if (strip.style.left !== left) strip.style.left = left
      if (strip.style.width !== width) strip.style.width = width
    }
    var transform = shift ? "translateY(" + shift + "px)" : ""
    if (strip.style.transform !== transform) strip.style.transform = transform
  }

  // onScreenRows are the rendered rows the reader can see, top to bottom.
  onScreenRows() {
    if (!this.itemsContainer) return []
    var view = this.container.getBoundingClientRect()
    var rows = []
    for (var i = 0; i < this.itemsContainer.children.length; i++) {
      var node = this.itemsContainer.children[i]
      var row = node.classList.contains("mail-list-item") ? node : node.querySelector(".mail-list-item")
      if (!row || !row.dataset.emailId) continue
      var rect = node.getBoundingClientRect()
      if (rect.bottom > view.top && rect.top < view.bottom) rows.push({ node: node, top: rect.top })
    }
    rows.sort(function (a, b) { return a.top - b.top })
    return rows.map(function (row) { return row.node })
  }

  // clearForTransition fans the list's rows out, top to bottom, and resolves
  // once the last is gone. Moving between a folder and search results
  // replaces the whole list rather than morphing one into the other, so the
  // old list visibly ends before the new one fans in (fanInRows). Rows keep
  // their positioning transform; the fan uses translate and opacity.
  clearForTransition() {
    var nodes = this.prefersReducedMotion() ? [] : this.onScreenRows()
    var self = this
    var hide = function () { if (self.itemsContainer) self.itemsContainer.style.visibility = "hidden" }
    VirtualMailList.fanInNext = nodes.length > 0
    if (nodes.length === 0 || typeof nodes[0].animate !== "function") {
      hide()
      return Promise.resolve()
    }
    this.transitionAnimations = nodes.map(fanOutElement)
    return Promise.all(this.transitionAnimations.map(function (animation) {
      return animation.finished.catch(function () {})
    })).then(hide)
  }

  // releaseClearedRows drops the finished fan-out from the row elements but
  // keeps the list hidden, so the list can reuse them for new rows and show
  // those with fanInRows.
  releaseClearedRows() {
    VirtualMailList.fanInNext = false
    ;(this.transitionAnimations || []).forEach(function (animation) { animation.cancel() })
    this.transitionAnimations = null
  }

  // cancelTransitionClear shows the rows again when the list they were
  // cleared for couldn't load.
  cancelTransitionClear() {
    VirtualMailList.fanInNext = false
    document.documentElement.classList.remove("mail-list-entering")
    ;(this.transitionAnimations || []).forEach(function (animation) { animation.cancel() })
    this.transitionAnimations = null
    if (this.itemsContainer) this.itemsContainer.style.visibility = ""
  }

  // fanOutLeavingRows fans out the rows a list change removed, from where
  // they were, top to bottom, and returns how many it shows leaving. They
  // are copies by now, drawn under the list so the rows arriving in their
  // place land on top of them.
  fanOutLeavingRows(before, afterIds) {
    var view = this.container.getBoundingClientRect()
    var leaving = []
    before.forEach(function (item, id) {
      if (afterIds.has(id)) return
      if (item.rect.bottom > view.top && item.rect.top < view.bottom) leaving.push(item)
    })
    if (leaving.length === 0 || this.prefersReducedMotion()) return 0
    leaving.sort(function (a, b) { return a.rect.top - b.rect.top })
    var overlay = this.ensureTransitionOverlay()
    overlay.style.zIndex = "0"
    this.itemsContainer.style.zIndex = "1"
    var itemsContainer = this.itemsContainer
    var scrollLeft = this.container.scrollLeft
    var scrollTop = this.container.scrollTop
    var last = null
    var clones = []
    for (var i = 0; i < leaving.length; i++) {
      var item = leaving[i]
      var clone = document.createElement("div")
      clone.innerHTML = item.html
      clone.style.position = "absolute"
      clone.style.left = (item.rect.left - view.left + scrollLeft) + "px"
      clone.style.top = (item.rect.top - view.top + scrollTop) + "px"
      clone.style.width = item.rect.width + "px"
      clone.style.height = item.rect.height + "px"
      overlay.appendChild(clone)
      clones.push(clone)
      if (typeof clone.animate !== "function") continue
      last = fanOutElement(clone, i)
    }
    if (this.viewMode === "table") this.keepTableColumns(overlay, clones)
    var done = function () {
      if (overlay.parentNode) overlay.remove()
      itemsContainer.style.zIndex = ""
    }
    if (last) last.finished.then(done, done)
    else done()
    return leaving.length
  }

  // fanInRows is clearForTransition run backwards for the new list's rows:
  // the same stagger and distance, each card fading in first and then
  // dropping into place from above, slightly bigger as if dropped. The rows
  // arrive hidden (the mail-list-entering class); they stay hidden until the
  // list has been drawn once, because an animation started during the rest
  // of the set-up would have its first cards done before anyone saw them.
  fanInRows(rows, delay) {
    delay = delay || 0
    var nodes = this.prefersReducedMotion() ? [] : this.onScreenRows()
    if (rows) nodes = nodes.filter(function (node) { return rows.indexOf(node) !== -1 })
    for (var i = 0; i < nodes.length; i++) nodes[i].style.opacity = "0"
    document.documentElement.classList.remove("mail-list-entering")
    if (nodes.length === 0) return
    requestAnimationFrame(function () {
      requestAnimationFrame(function () {
        fanInElements(nodes, delay)
      })
    })
  }

  // keepTableColumns holds the leaving rows' copies to the columns they were
  // drawn with: a folder with columns of its own changes them for the list
  // (syncTableColumnsPlace) while those rows are still fading out.
  keepTableColumns(overlay, clones) {
    if (clones.length === 0) return
    overlay.style.setProperty("--mail-list-table-columns", this.container.style.getPropertyValue("--mail-list-table-columns"))
    var displays = {}
    clones[0].querySelectorAll("[data-mail-table-cell]").forEach(function (cell) {
      if (!(cell.dataset.mailTableCell in displays)) displays[cell.dataset.mailTableCell] = getComputedStyle(cell).display
    })
    clones.forEach(function (clone) {
      clone.querySelectorAll("[data-mail-table-cell]").forEach(function (cell) {
        var display = displays[cell.dataset.mailTableCell]
        if (display) cell.style.display = display
      })
    })
  }

  ensureTransitionOverlay() {
    var existing = this.container.querySelector("[data-mail-list-transition-overlay]")
    if (existing) existing.remove()
    var overlay = document.createElement("div")
    overlay.setAttribute("data-mail-list-transition-overlay", "")
    overlay.style.position = "absolute"
    overlay.style.left = "0"
    overlay.style.top = "0"
    overlay.style.right = "0"
    overlay.style.pointerEvents = "none"
    overlay.style.zIndex = "30"
    overlay.style.overflow = "visible"
    var containerStyle = window.getComputedStyle(this.container)
    if (containerStyle.position === "static") this.container.style.position = "relative"
    this.container.appendChild(overlay)
    this.transitionOverlay = overlay
    return overlay
  }

  animateListTransition(snapshot, options) {
    if (!snapshot || !snapshot.rows || this.prefersReducedMotion()) return
    if (!this.itemsContainer) return

    options = options || {}
    var duration = options.duration || 190
    var ease = "cubic-bezier(0.2, 0, 0, 1)"
    var before = snapshot.rows
    var afterIds = new Set()
    var entering = []

    if (this.effectiveCount === 0) {
      this.fanOutLeavingRows(before, afterIds)
      return
    }

    // Every row is measured first, then every row moved to where it was,
    // then the page laid out once before they slide back. Measuring and
    // moving each row in turn made Chrome lay out the whole list again for
    // every row, which froze a switch between cards and table for most of a
    // second.
    var moving = []
    for (var i = 0; i < this.itemsContainer.children.length; i++) {
      var node = this.itemsContainer.children[i]
      // A pooled shell's row has left the screen, so it leaves like one.
      if (node.hidden) continue
      var row = node.classList.contains("mail-list-item") ? node : node.querySelector(".mail-list-item")
      if (!row || !row.dataset.emailId) continue
      var id = row.dataset.emailId
      afterIds.add(id)
      var old = before.get(id)
      if (!old) {
        entering.push(node)
        continue
      }
      var next = node.getBoundingClientRect()
      var nextAnchor = node.querySelector(".mail-list-item > a")
      var nextVisualRect = nextAnchor ? nextAnchor.getBoundingClientRect() : next
      var nextVisualTopOffset = nextVisualRect.top - next.top
      var dx = old.rect.left - next.left
      var dy = (old.rect.top + (old.visualTopOffset || 0)) - (next.top + nextVisualTopOffset)
      var heightChanged = options.animateHeight && Math.abs(old.rect.height - next.height) > 0.5
      if (Math.abs(dx) > 0.5 || Math.abs(dy) > 0.5 || heightChanged) {
        moving.push({ node: node, dx: dx, dy: dy, oldHeight: old.rect.height, finalHeight: node.style.height || (next.height + "px"), heightChanged: heightChanged, base: node.style.transform || "" })
      } else if (options.enterExisting) {
        entering.push(node)
      }
    }
    for (var m = 0; m < moving.length; m++) {
      var move = moving[m]
      move.node.style.transition = "none"
      move.node.style.transform = move.base + " translate(" + move.dx + "px," + move.dy + "px)"
      if (move.heightChanged) {
        move.node.style.height = move.oldHeight + "px"
        move.node.style.overflow = "hidden"
      }
    }
    if (moving.length) this.itemsContainer.offsetHeight
    for (var n = 0; n < moving.length; n++) {
      var moved = moving[n]
      moved.node.style.transition = "transform " + duration + "ms " + ease + (moved.heightChanged ? ", height " + duration + "ms " + ease : "")
      moved.node.style.transform = moved.base
      if (moved.heightChanged) moved.node.style.height = moved.finalHeight
      this.cleanupTransition(moved.node, duration)
    }

    // The rows staying slide to their places, while the ones leaving fan out
    // and the new ones fan in, together; the leaving ones get a short head
    // start.
    var leaving = this.fanOutLeavingRows(before, afterIds)
    this.fanInRows(entering, leaving > 0 ? 60 : 0)
  }

  animateRenderedRows(options) {
    if (this.prefersReducedMotion() || !this.itemsContainer) return
    options = options || {}
    var nodes = []
    for (var i = 0; i < this.itemsContainer.children.length; i++) {
      var node = this.itemsContainer.children[i]
      var row = node.classList.contains("mail-list-item") ? node : node.querySelector(".mail-list-item")
      if (row && row.dataset.emailId) nodes.push(node)
    }
    if (nodes.length === 0) return
    var duration = options.duration || 190
    var ease = "cubic-bezier(0.2, 0, 0, 1)"
    var stagger = options.enterStagger !== undefined ? options.enterStagger : (nodes.length > 3 ? 12 : 0)
    this.animateEnteringRows(nodes, duration, ease, options.enterFrom || -8, options.enterDelay || 0, stagger)
  }

  animateEnteringRows(nodes, duration, ease, offsetY, delay, stagger) {
    slideRowsInWholePixels(nodes, duration, offsetY, delay || 0, stagger || 0)
  }

  cleanupTransition(node, duration) {
    setTimeout(function () {
      node.style.transition = ""
      node.style.opacity = ""
      node.style.willChange = ""
      node.style.overflow = ""
    }, duration + 40)
  }

  // Every row is measured first, then every moved row put back where it was,
  // then the page laid out once before they slide. Measuring and moving each
  // row in turn laid out the whole list twice per row, which on a phone held
  // a thread's expansion for over a second, as animateListTransition once did.
  //
  // threadId names the thread that opened or closed. The rows under it that
  // weren't on screen before slide from where they were then too: off
  // screen, as far from their place as the thread grew or shrank. Closing a
  // long thread brings them up from the bottom, as opening it pushed the rows
  // under it down, instead of showing them in place at once. They start just
  // under the list's bottom edge at most: from further down they spent the
  // whole slide out of sight and only snapped in at its end.
  animateLayoutShift(previousLayout, threadId) {
    if (!previousLayout || previousLayout.size === 0) return
    var current = []
    var threadShift = 0
    var threadBottom = Infinity
    for (var i = 0; i < this.itemsContainer.children.length; i++) {
      var node = this.itemsContainer.children[i]
      if (node.hidden) continue
      var row = node.classList.contains("mail-list-item") ? node : node.querySelector(".mail-list-item")
      if (!row || !row.dataset.emailId) continue
      var rect = node.getBoundingClientRect()
      current.push({ node: node, id: row.dataset.emailId, rect: rect })
      var threadRect = row.dataset.emailId === threadId ? previousLayout.get(threadId) : null
      if (threadRect) {
        threadShift = threadRect.bottom - rect.bottom
        threadBottom = rect.bottom
      }
    }
    if (threadShift > 0) {
      threadShift = Math.min(threadShift, Math.max(0, this.container.getBoundingClientRect().bottom - threadBottom))
    }
    var moving = []
    for (var c = 0; c < current.length; c++) {
      var oldRect = previousLayout.get(current[c].id)
      var dy
      if (oldRect) dy = oldRect.top - current[c].rect.top
      else if (current[c].rect.top >= threadBottom - 1) dy = threadShift
      else continue
      if (Math.abs(dy) < 1) continue
      moving.push({ node: current[c].node, dy: dy, base: current[c].node.style.transform || "" })
    }
    if (!moving.length) return
    for (var m = 0; m < moving.length; m++) {
      moving[m].node.style.transition = "none"
      moving[m].node.style.transform = moving[m].base + " translateY(" + moving[m].dy + "px)"
    }
    this.itemsContainer.offsetHeight
    for (var n = 0; n < moving.length; n++) {
      moving[n].node.style.transition = "transform 120ms ease-out"
      moving[n].node.style.transform = moving[n].base
      this.cleanupTransition(moving[n].node, 120)
    }
  }

  finishThreadEnter(emailId) {
    var expanded = this.expandedThreads.get(emailId)
    if (expanded) expanded.entering = false
    var row = this.container.querySelector('[data-email-id="' + emailId + '"]')
    var slot = row ? row.closest(".mail-list-thread-slot") : null
    if (slot) slot.removeAttribute("data-thread-entering")
  }

  syncSelectionClasses(root) {
    if (!root) return
    var active = root.querySelectorAll(".envelope-active")
    for (var i = 0; i < active.length; i++) {
      active[i].classList.remove("envelope-active")
      if (active[i].closest(".mail-list-item")) active[i].classList.add("envelope")
    }

    if (!this.selectedEmailId) return
    var main = root.querySelector('[data-email-id="' + this.selectedEmailId + '"] > a')
    var sub = root.querySelector('[data-sub-email-id="' + this.selectedEmailId + '"] > a')
    // A row's own message, opened from its place in the expanded thread, is
    // selected there, like the thread's other messages.
    if (main && !(this.selectedInThread && sub)) {
      main.classList.remove("envelope")
      main.classList.add("envelope-active")
      return
    }
    if (sub) sub.classList.add("envelope-active")
  }

  createSkeleton() {
    var row = document.createElement("div")
    row.className = "mail-list-skeleton" + (this.viewMode === "table" ? " mail-list-table-skeleton" : " mail-list-card")
    if (this.viewMode === "table") {
      row.innerHTML =
        '<div class="mail-list-table-grid grid items-center gap-3 w-full px-3 py-1.5">' +
        '<div data-mail-table-cell="account">' +
        '<div class="h-2.5 rounded bg-muted animate-pulse"></div>' +
        "</div>" +
        '<div class="flex items-center justify-center shrink-0" data-mail-table-cell="starred">' +
        '<div class="h-3 w-3 rounded bg-muted animate-pulse"></div>' +
        "</div>" +
        '<div data-mail-table-cell="flagColor"></div>' +
        '<div class="flex items-center justify-center shrink-0" data-mail-table-cell="attachment">' +
        '<div class="h-3 w-3 rounded bg-muted animate-pulse"></div>' +
        "</div>" +
        '<div data-mail-table-cell="thread"></div>' +
        '<div class="flex items-center min-w-0" data-mail-table-cell="from">' +
        '<div class="h-3 w-24 rounded bg-muted animate-pulse"></div>' +
        "</div>" +
        '<div class="flex items-center min-w-0" data-mail-table-cell="to">' +
        '<div class="h-3 w-24 rounded bg-muted animate-pulse"></div>' +
        "</div>" +
        '<div class="flex items-center gap-2 min-w-0" data-mail-table-cell="subject">' +
        '<div class="h-3 w-40 rounded bg-muted animate-pulse"></div>' +
        '<div class="hidden xl:block h-3 w-28 rounded bg-muted animate-pulse"></div>' +
        "</div>" +
        '<div class="flex items-center justify-end shrink-0" data-mail-table-cell="date">' +
        '<div class="h-3 w-12 rounded bg-muted animate-pulse"></div>' +
        "</div>" +
        "</div>"
      return row
    }
    row.setAttribute("data-mail-card-layout-scope", "")
    row.innerHTML =
      '<div class="mail-list-card-zone mail-list-card-zone-rail-top" data-mail-card-zone="railTop">' +
      '<div data-mail-card-field="avatar" class="size-6 rounded-full bg-muted animate-pulse shadow-[0_1px_3px_rgba(0,0,0,0.12)]"></div>' +
      "</div>" +
      '<div class="mail-list-card-zone mail-list-card-zone-rail-middle" data-mail-card-zone="railMiddle">' +
      '<div data-mail-card-field="accountMarker" class="account-color-marker size-2.5 shrink-0 bg-muted animate-pulse"></div>' +
      "</div>" +
      '<div class="mail-list-card-zone mail-list-card-zone-rail-bottom" data-mail-card-zone="railBottom">' +
      '<div data-mail-card-field="thread" class="mail-list-card-empty-icon-slot"></div>' +
      "</div>" +
      '<div class="mail-list-card-zone mail-list-card-zone-header" data-mail-card-zone="header">' +
      '<div data-mail-card-field="from" class="h-3.5 w-32 max-w-[42%] rounded bg-muted animate-pulse"></div>' +
      '<div data-mail-card-field="date" class="h-3 w-16 rounded bg-muted animate-pulse"></div>' +
      '<div data-mail-card-field="account" class="h-4 w-20 rounded-lg border border-border bg-background animate-pulse"></div>' +
      "</div>" +
      '<div class="mail-list-card-zone mail-list-card-zone-meta" data-mail-card-zone="meta">' +
      '<div data-mail-card-field="attachment" class="mail-list-card-empty-icon-slot"></div>' +
      '<div data-mail-card-field="unread" class="inline-flex size-4 shrink-0 items-center justify-center"><span class="size-2 rounded-full bg-muted animate-pulse"></span></div>' +
      "</div>" +
      '<div class="mail-list-card-zone mail-list-card-zone-body" data-mail-card-zone="body">' +
      '<div data-mail-card-field="to" class="h-3 w-36 max-w-[46%] rounded bg-muted animate-pulse"></div>' +
      "</div>" +
      '<div class="mail-list-card-zone mail-list-card-zone-body-bottom" data-mail-card-zone="bodyBottom">' +
      '<div data-mail-card-field="subject" class="h-3.5 w-56 max-w-[58%] rounded bg-muted animate-pulse"></div>' +
      "</div>" +
      '<div class="mail-list-card-zone mail-list-card-zone-footer" data-mail-card-zone="footer">' +
      '<div data-mail-card-field="preview" class="h-3 w-72 max-w-[70%] rounded bg-muted animate-pulse"></div>' +
      '<div data-mail-card-field="labels" class="h-4 w-10 rounded bg-muted animate-pulse"></div>' +
      "</div>" +
      '<div class="mail-list-card-zone mail-list-card-zone-status" data-mail-card-zone="status"></div>' +
      '<div class="mail-list-card-zone mail-list-card-zone-corner" data-mail-card-zone="corner"><div data-mail-card-field="starred" class="h-3 w-3 rounded bg-muted animate-pulse"></div></div>' +
      '<div class="hidden" data-mail-card-zone="hidden"></div>'
    if (typeof window.applyMailCardLayoutSettings === "function") window.applyMailCardLayoutSettings(row)
    return row
  }

  async ensureRangeLoaded(first, last) {
    if (first > last) return
    if (this.activeChunkFetches.size > 0) return
    var gaps = this.findGaps(first, last)
    for (var i = 0; i < gaps.length; i++) {
      var gap = gaps[i]
      if (gap.end - gap.start > 300) {
        for (var splitStart = gap.start; splitStart <= gap.end; splitStart += 300) {
          await this.fetchRange(splitStart, Math.min(splitStart + 299, gap.end))
        }
      } else {
        await this.fetchRange(gap.start, gap.end)
      }
    }
  }

  maybeLoadAtEdges(first, last) {
    if (this.navigationMode === "pagination") return
    if (this.activeChunkFetches.size > 0) return
    if (!this.hasMore) return
    if (this.effectiveCount >= this.totalCount) return

    var viewportBottom = this.container.scrollTop + this.container.clientHeight
    if (this.frontierDown < this.totalCount - 1 && viewportBottom >= this.totalHeight() - 1) {
      this.loadChunk(Math.floor((this.frontierDown + 1) / this.chunkSize), "down")
      return
    }
    if (this.frontierUp > 0 && this.container.scrollTop <= 1) {
      this.loadChunk(Math.floor((this.frontierUp - 1) / this.chunkSize), "up")
    }
  }

  async loadChunk(chunkIndex, direction) {
    var start = direction === "down" ? this.frontierDown + 1 : chunkIndex * this.chunkSize
    if (chunkIndex < 0 || start >= this.totalCount) return
    var end = direction === "up" ? this.frontierUp - 1 : Math.min(this.totalCount - 1, start + this.chunkSize - 1)
    if (end < start) return
    var chunkKey = "chunk-" + chunkIndex
    if (this.activeChunkFetches.has(chunkKey)) return
    if (this.findGaps(start, end).length === 0) return
    this.activeChunkFetches.add(chunkKey)
    this.loadingDirection = direction
    this.pendingLoadStart = direction === "up" ? end : null
    this.pendingLoadEnd = direction === "down" ? start : null
    this.loadError = null
    var revealStartedAt = this.now()
    var revealPendingDownRow = direction === "down"
    this.updateEffectiveCount()
    if (revealPendingDownRow) {
      this.container.scrollTop = this.container.scrollTop + this.itemHeight
    }
    this.prevFirst = null
    this.prevLast = null
    this.render()
    this.showEdgeSkeleton(direction)
    this.pinPendingSkeleton(direction)
    var skeletonRevealed = this.waitForSkeletonReveal(revealStartedAt, direction)
    try {
      if (window.__debugWindowedMail) {
        console.debug("[mail-chunk] load", direction, chunkIndex, start, end)
      }
      var htmlPromise = this.fetchHTML(this.itemsURLForView(this.viewMode, start, end - start + 1))
      if (direction === "up") await skeletonRevealed
      var html = await htmlPromise
      if (direction !== "up") await skeletonRevealed
      this.ingestHTML(html)
      this.prevFirst = null
      this.prevLast = null
      this.render()
      this.frontierDown = Math.max(this.frontierDown, end)
      this.frontierUp = Math.min(this.frontierUp, start)
    } catch (_) {
      await skeletonRevealed
      this.loadError = goferT("js.mail.list.load_failed")
    } finally {
      this.loadingDirection = null
      this.pendingLoadStart = null
      this.pendingLoadEnd = null
      this.activeChunkFetches.delete(chunkKey)
      this.hideEdgeSkeleton()
      this.updateEffectiveCount()
    }
  }

  now() {
    return typeof performance !== "undefined" && performance.now ? performance.now() : Date.now()
  }

  waitForViewSwitchPending(startedAt) {
    var elapsed = this.now() - startedAt
    var remaining = 130 - elapsed
    if (remaining <= 0) return Promise.resolve()
    return new Promise(function (resolve) { setTimeout(resolve, remaining) })
  }

  waitForSkeletonReveal(startedAt, direction) {
    var self = this
    return new Promise(function (resolve) {
      var afterPaint = function () {
        self.pinPendingSkeleton(direction)
        var elapsed = self.now() - startedAt
        var remaining = self.loadingSkeletonMinDuration - elapsed
        if (remaining > 0) {
          setTimeout(function () {
            self.pinPendingSkeleton(direction)
            resolve()
          }, remaining)
        } else resolve()
      }
      self.pinPendingSkeleton(direction)
      if (typeof requestAnimationFrame !== "function") {
        setTimeout(afterPaint, 16)
        return
      }
      requestAnimationFrame(function () {
        self.pinPendingSkeleton(direction)
        requestAnimationFrame(afterPaint)
      })
    })
  }

  pinPendingSkeleton(direction) {
    if (!this.container) return
    if (direction === "up") {
      this.container.scrollTop = 0
      return
    }
    if (direction === "down") {
      var maxScroll = Math.max(0, this.container.scrollHeight - this.container.clientHeight)
      if (this.container.scrollTop < maxScroll) this.container.scrollTop = maxScroll
    }
  }

  getLoadedMin() {
    if (this.loadedRanges.length === 0) return 0
    return this.loadedRanges[0].start
  }

  getLoadedMax() {
    if (this.loadedRanges.length === 0) return -1
    return this.loadedRanges[this.loadedRanges.length - 1].end
  }

  updateFrontiers() {
    var range = this.currentLoadedRange()
    if (!range) {
      this.frontierUp = 0
      this.frontierDown = -1
      return
    }
    this.frontierUp = range.start
    this.frontierDown = range.end
  }

  currentLoadedRange() {
    if (this.loadedRanges.length === 0) return null
    var anchor = this.windowStart
    if (this.effectiveCount > 0 && this.container) {
      anchor = this.positionAtOffset(this.container.scrollTop)
    }
    for (var i = 0; i < this.loadedRanges.length; i++) {
      var range = this.loadedRanges[i]
      if (anchor >= range.start && anchor <= range.end) return range
    }
    var windowEnd = this.windowStart + Math.max(0, this.effectiveCount - 1)
    for (var j = 0; j < this.loadedRanges.length; j++) {
      var current = this.loadedRanges[j]
      if ((this.windowStart >= current.start && this.windowStart <= current.end) || (windowEnd >= current.start && windowEnd <= current.end)) return current
    }
    return this.loadedRanges[0]
  }

  evictFarChunks(first, last) {
    if (this.navigationMode === "pagination") return false
    var firstChunk = Math.floor(first / this.chunkSize)
    var lastChunk = Math.floor(last / this.chunkSize)
    var keepMin = Math.max(0, (firstChunk - this.chunkBuffer) * this.chunkSize)
    var keepMax = Math.min(this.totalCount - 1, ((lastChunk + this.chunkBuffer + 1) * this.chunkSize) - 1)
    var keys = Array.from(this.cache.keys())
    var evicted = false
    for (var i = 0; i < keys.length; i++) {
      var pos = keys[i]
      if (pos < keepMin || pos > keepMax) {
        var item = this.cache.get(pos)
        if (item && item.id) this.indexById.delete(item.id)
        this.cache.delete(pos)
        evicted = true
      }
    }
    if (evicted) this.invalidateLoadedRanges({ preserveScroll: true })
    return evicted
  }

  async fetchRange(start, end) {
    var key = "range-" + this.viewMode + "-" + start + "-" + end
    if (this.activeFetches.has(key)) return
    this.activeFetches.add(key)
    try {
      var url =
        "/mail/folder/" +
        this.folderID +
        "/items?start=" +
        start +
        "&limit=" +
        (end - start + 1) +
        "&view=" +
        encodeURIComponent(this.viewMode)
      if (this.selectedEmailId) {
        url += "&selected=" + encodeURIComponent(this.selectedEmailId)
      }
      url = this.withFilterParams(url)
      var html = await this.fetchHTML(url)
      this.ingestHTML(html)
      this.prevFirst = null
      this.prevLast = null
      this.render()
    } catch (_) {
    } finally {
      this.activeFetches.delete(key)
    }
  }

  async prefetchSequential(last) {
    if (this.navigationMode === "pagination") return
    if (this.cache.size === 0) return
    if (last < this.cache.size - 30) return
    if (!this.hasMore || this.isLoading) return
    this.isLoading = true
    try {
      var params = "limit=" + this.mailListFetchLimit()
      if (this.searchScope) {
        params += "&start=" + (this.frontierDown + 1)
      } else if (this.nextCursor) {
        params += "&after=" + encodeURIComponent(this.nextCursor)
      }
      if (this.selectedEmailId) {
        params += "&selected=" + encodeURIComponent(this.selectedEmailId)
      }
      var url = "/mail/folder/" + this.folderID + "/items?" + params + "&view=" + encodeURIComponent(this.viewMode)
      url = this.withFilterParams(url)
      var html = await this.fetchHTML(url)
      this.ingestHTML(html)
      this.prevFirst = null
      this.prevLast = null
      this.render()
    } catch (_) {
    } finally {
      this.isLoading = false
    }
  }

  maybeShiftWindow() {}

  shiftWindowTo() {}

  prefetchWindowNeighbors() {}

  async prefetchWindowRange() {}

  async fetchHTML(url) {
    var res = await fetch(url, {
      headers: { Accept: "text/html" },
    })
    if (!res.ok) throw new Error("Fetch failed: " + res.status)
    return res.text()
  }

  ingestHTML(html) {
    var template = document.createElement("template")
    template.innerHTML = html
    var wrapper = template.content.firstElementChild
    if (!wrapper) return
    var viewMode = wrapper.dataset.viewMode === "table" ? "table" : "cards"

    var tc = parseInt(wrapper.dataset.totalCount)
    if (!isNaN(tc)) this.totalCount = tc
    var displayTotal = parseInt(wrapper.dataset.displayTotalCount)
    if (!isNaN(displayTotal)) this.displayTotalCount = displayTotal
    else if (!isNaN(tc)) this.displayTotalCount = tc

    if (wrapper.dataset.nextCursor) {
      this.nextCursor = wrapper.dataset.nextCursor
    }
    if (wrapper.dataset.folderId) {
      this.folderID = wrapper.dataset.folderId
    }
    if (wrapper.dataset.hasMore !== undefined) {
      this.hasMore = wrapper.dataset.hasMore === "true"
    }

    if (this.navigationMode === "pagination") {
      this.ingestPaginationHTML(wrapper, viewMode)
      return
    }

    var items = wrapper.querySelectorAll(".mail-list-item[data-email-id]")
    for (var i = 0; i < items.length; i++) {
      var el = items[i]
      var pos = parseInt(el.dataset.position)
      var id = el.dataset.emailId
      if (isNaN(pos) || !id) continue
      this.setCachedRow(pos, id, el.outerHTML, viewMode)
    }

    var start = parseInt(wrapper.dataset.windowStart)
    var end = parseInt(wrapper.dataset.windowEnd)
    if (viewMode === this.viewMode && !isNaN(start) && !isNaN(end) && end >= start) {
      this.addLoadedRange(start, end)
      if (!wrapper.hasAttribute("data-local-view-switch")) this.queueOtherViewRows(start, end)
    }
    if (viewMode === this.viewMode) {
      this.updateFrontiers()
      this.updateEffectiveCount({ preserveScroll: this.loadingDirection === "up" })
    }
  }

  otherViewRowId(el) {
    return el.dataset.emailId
  }

  otherViewURL(viewMode, start, limit) {
    return this.itemsURLForView(viewMode, start, limit)
  }

  otherViewEnabled() {
    return this.navigationMode !== "pagination"
  }

  otherViewReplyAttrs() {
    return ' data-display-total-count="' + this.displayTotalCount + '"'
  }

  updateEffectiveCount(options) {
    options = options || {}
    var anchorPos = null
    var anchorOffset = 0
    if (options.preserveScroll && this.effectiveCount > 0 && this.container) {
      anchorPos = this.positionAtOffset(this.container.scrollTop)
      anchorOffset = Math.max(0, this.container.scrollTop - this.offsetAtPosition(anchorPos))
    }
    var activeRange = this.currentLoadedRange()
    if (!activeRange) {
      this.windowStart = 0
      this.effectiveCount = 0
      this.frontierUp = 0
      this.frontierDown = -1
      this.invalidateOffsets()
      return
    }
    this.frontierUp = activeRange.start
    this.frontierDown = activeRange.end
    var nextStart = Math.max(0, activeRange.start)
    var nextEnd = Math.min(this.totalCount - 1, activeRange.end)
    if (this.loadingDirection === "up" && this.pendingLoadStart !== null) {
      nextStart = Math.max(0, Math.min(nextStart, this.pendingLoadStart))
    }
    if (this.loadingDirection === "down" && this.pendingLoadEnd !== null) {
      nextEnd = Math.min(this.totalCount - 1, Math.max(nextEnd, this.pendingLoadEnd))
    }
    var next = nextEnd >= nextStart ? nextEnd - nextStart + 1 : 0
    if (next !== this.effectiveCount || nextStart !== this.windowStart) {
      this.windowStart = nextStart
      this.effectiveCount = next
      this.invalidateOffsets()
      if (anchorPos !== null) {
        this.scrollToOffset(this.offsetAtPosition(anchorPos) + anchorOffset)
      }
    }
  }

  findGaps(first, last) {
    var gaps = []
    var pos = first
    var sorted = this.loadedRanges.slice().sort(function (a, b) {
      return a.start - b.start
    })

    for (var i = 0; i < sorted.length; i++) {
      var range = sorted[i]
      if (range.end < pos) continue
      if (range.start > last) break
      if (range.start > pos) {
        gaps.push({ start: pos, end: Math.min(range.start - 1, last) })
      }
      pos = Math.max(pos, range.end + 1)
    }

    if (pos <= last) {
      gaps.push({ start: pos, end: last })
    }

    return gaps
  }

  addLoadedRange(start, end) {
    this.loadedRanges.push({ start: start, end: end })
    this.mergeRanges()
  }

  mergeRanges() {
    if (this.loadedRanges.length === 0) return
    this.loadedRanges.sort(function (a, b) {
      return a.start - b.start
    })
    var merged = [this.loadedRanges[0]]
    for (var i = 1; i < this.loadedRanges.length; i++) {
      var last = merged[merged.length - 1]
      var current = this.loadedRanges[i]
      if (current.start <= last.end + 1) {
        last.end = Math.max(last.end, current.end)
      } else {
        merged.push(current)
      }
    }
    this.loadedRanges = merged
  }

  invalidateLoadedRanges(options) {
    this.loadedRanges = []
    var entries = Array.from(this.cache.entries())
    for (var i = 0; i < entries.length; i++) {
      this.loadedRanges.push({ start: entries[i][0], end: entries[i][0] })
    }
    this.mergeRanges()
    this.updateFrontiers()
    this.updateEffectiveCount(options)
  }

  ingestPaginationHTML(wrapper, viewMode) {
    if (viewMode !== this.viewMode) {
      this.setViewMode(viewMode, false)
    } else {
      this.cache.clear()
      this.indexById.clear()
      this.loadedRanges = []
      this.expandedThreads.clear()
      this.threadFetches.clear()
      this.rowPool = []
      this.visibleRows.clear()
      this.rowByIndex.clear()
      if (this.itemsContainer) this.itemsContainer.innerHTML = ""
      this.invalidateOffsets()
    }

    var start = parseInt(wrapper.dataset.windowStart)
    this.pageStart = isNaN(start) ? 0 : start
    this.windowStart = this.pageStart
    this.container.dataset.windowStart = String(this.pageStart)
    this.container.dataset.totalCount = String(this.totalCount)
    this.container.dataset.displayTotalCount = String(this.displayTotalCount)
    this.container.dataset.viewMode = this.viewMode
    this.container.dataset.navigationMode = "pagination"
    if (this.root) this.root.dataset.mailListView = this.viewMode

    var items = wrapper.querySelectorAll(".mail-list-item[data-email-id]")
    for (var i = 0; i < items.length; i++) {
      var el = items[i]
      var pos = parseInt(el.dataset.position)
      var id = el.dataset.emailId
      if (isNaN(pos) || !id) continue
      this.setCachedRow(pos, id, el.outerHTML, viewMode)
    }

    this.effectiveCount = items.length
    if (items.length > 0) {
      this.frontierUp = this.pageStart
      this.frontierDown = this.pageStart + items.length - 1
      this.addLoadedRange(this.frontierUp, this.frontierDown)
    } else {
      this.frontierUp = this.pageStart
      this.frontierDown = this.pageStart - 1
    }
    this.invalidateOffsets()
    this.prevFirst = null
    this.prevLast = null
    this.updateHeader()
    this.updatePaginationControls()
  }

  clampPageStart(start) {
    start = parseInt(start)
    if (isNaN(start) || start < 0) start = 0
    if (this.totalCount <= 0) return 0
    var maxStart = Math.floor((this.totalCount - 1) / this.pageSize) * this.pageSize
    return Math.max(0, Math.min(start, maxStart))
  }

  firstEmailId() {
    for (var pos = this.windowStart; pos < this.windowStart + this.effectiveCount; pos++) {
      var item = this.cache.get(pos)
      if (item && item.id) return item.id
    }
    return null
  }

  updatePaginationControls() {
    if (this.navigationMode !== "pagination") return
    var pagination = this.root && this.root.querySelector("[data-mail-pagination]")
    if (!pagination) return
    var pageSize = parseInt(pagination.dataset.pageSize)
    if (!isNaN(pageSize) && pageSize > 0) this.pageSize = pageSize
    var itemCount = this.effectiveCount
    var totalPages = Math.max(1, Math.ceil(this.totalCount / this.pageSize))
    var currentPage = this.totalCount > 0 ? Math.floor(this.pageStart / this.pageSize) + 1 : 1
    var summary = pagination.querySelector("[data-mail-pagination-summary]")
    var page = pagination.querySelector("[data-mail-pagination-page]")
    var prev = pagination.querySelector("[data-mail-page-prev]")
    var next = pagination.querySelector("[data-mail-page-next]")
    if (summary) summary.textContent = itemCount > 0 ? goferT("js.mail.pagination.range", { start: goferNumber(this.pageStart + 1), end: goferNumber(Math.min(this.totalCount, this.pageStart + itemCount)), total: goferNumber(this.totalCount) }) : goferT("js.mail.pagination.none")
    if (page) page.textContent = currentPage + " / " + totalPages
    if (prev) prev.disabled = this.isLoading || this.pageStart <= 0
    if (next) next.disabled = this.isLoading || itemCount === 0 || this.pageStart + itemCount >= this.totalCount
  }

  setPaginationLoading(loading) {
    this.isLoading = !!loading
    this.container.dataset.pageLoading = loading ? "true" : "false"
    this.updatePaginationControls()
  }

  captureScrollAnchor() {
    if (!this.container || !this.itemsContainer) return null
    var containerRect = this.container.getBoundingClientRect()
    var rows = this.itemsContainer.querySelectorAll(".mail-list-item[data-email-id]")
    for (var i = 0; i < rows.length; i++) {
      var rect = rows[i].getBoundingClientRect()
      if (rect.bottom <= containerRect.top) continue
      return {
        id: rows[i].dataset.emailId,
        offset: rect.top - containerRect.top,
        scrollTop: this.container.scrollTop,
      }
    }
    return { id: "", offset: 0, scrollTop: this.container.scrollTop }
  }

  restoreScrollAnchor(anchor) {
    if (!anchor || !this.container || !this.itemsContainer) return
    if (!anchor.id) {
      this.container.scrollTop = anchor.scrollTop || 0
      return
    }
    var row = this.itemsContainer.querySelector('[data-email-id="' + this.cssEscape(anchor.id) + '"]')
    if (!row) {
      this.container.scrollTop = anchor.scrollTop || 0
      return
    }
    var containerRect = this.container.getBoundingClientRect()
    var rect = row.getBoundingClientRect()
    this.container.scrollTop += rect.top - containerRect.top - anchor.offset
  }

  cssEscape(value) {
    if (window.CSS && CSS.escape) return CSS.escape(value)
    return String(value).replace(/"/g, '\\"')
  }

  async loadPage(start, options) {
    if (this.navigationMode !== "pagination") return
    options = options || {}
    start = this.clampPageStart(start)
    var targetViewMode = options.viewMode === "table" ? "table" : (options.viewMode === "cards" ? "cards" : this.viewMode)
    var transition = options.noAnimation ? null : this.captureListTransition()
    var selected = options.preserveSelection ? this.selectedEmailId : null
    var folderID = this.folderID
    this.setPaginationLoading(true)
    try {
      var html = await this.fetchHTML(this.itemsURLForView(targetViewMode, start, this.pageSize, { selected: selected, knownTotal: options.knownTotal !== false }))
      if (options.pendingStartedAt !== undefined) await this.waitForViewSwitchPending(options.pendingStartedAt)
      if (this.folderID !== folderID) return
      // The user may have moved or toggled a thread while the page loaded.
      var scrollAnchor = options.preserveScroll ? this.captureScrollAnchor() : null
      var expandedSnapshot = options.preserveExpandedThreads ? this.captureExpandedThreads() : null
      var focusSelector = this.focusedMailRowSelector()
      if (options.preserveSelection) selected = this.selectedEmailId
      this.ingestHTML(html)
      if (expandedSnapshot) this.restoreExpandedThreads(expandedSnapshot)
      if (options.preserveScroll) this.restoreScrollAnchor(scrollAnchor)
      else this.container.scrollTop = 0
      if (selected && this.indexById.has(selected)) this.selectedEmailId = selected
      else if (!options.keepSelection) this.selectedEmailId = null
      this.prevFirst = null
      this.prevLast = null
      this.render({ focusSelector: focusSelector })
      this.syncSelectionClasses(this.itemsContainer)
      if (typeof htmx !== "undefined") htmx.process(this.itemsContainer)
      if (typeof window.applyMailTableColumnSettings === "function") window.applyMailTableColumnSettings(this.container)
      if (typeof window.applyMailCardFieldSettings === "function") window.applyMailCardFieldSettings(this.container)
      this.setPaginationLoading(false)
      if (options.clearViewSwitchPending) this.setViewSwitchPending(false)
      if (transition) this.animateListTransition(transition, options.animation || {})
      else if (options.animateInitial) this.animateRenderedRows({ enterFrom: -8 })
      if (options.loadSelected !== false && this.selectedEmailId && this.selectedEmailId !== selected && typeof htmx !== "undefined") {
        if (typeof showMailViewLoading === "function") showMailViewLoading()
        htmx.ajax("GET", typeof mailViewRequestURL === "function" ? mailViewRequestURL(this.selectedEmailId) : "/email/" + this.selectedEmailId, "#mail-view")
      }
    } finally {
      this.setPaginationLoading(false)
    }
  }

  hydrateFromDOM(options) {
    options = options || {}
    var scrollEl =
      document.getElementById("mail-list-scroll") || this.container
    this.navigationMode = scrollEl.dataset.navigationMode === "pagination" ? "pagination" : "infinite"
    this.container.dataset.navigationMode = this.navigationMode
    var pageSize = parseInt(scrollEl.dataset.pageSize)
    if (!isNaN(pageSize) && pageSize > 0) this.pageSize = pageSize
    var pageStart = parseInt(scrollEl.dataset.windowStart)
    this.pageStart = isNaN(pageStart) ? 0 : pageStart
    this.setViewMode(scrollEl.dataset.viewMode || this.viewMode, true)
    var totalCount = parseInt(scrollEl.dataset.totalCount)
    if (!isNaN(totalCount)) this.totalCount = totalCount
    var displayTotalCount = parseInt(scrollEl.dataset.displayTotalCount)
    if (!isNaN(displayTotalCount)) this.displayTotalCount = displayTotalCount
    else if (!isNaN(totalCount)) this.displayTotalCount = totalCount
    if (scrollEl.dataset.folderId) {
      this.folderID = scrollEl.dataset.folderId
    }
    this.syncFilterInputs()

    var items = scrollEl.querySelectorAll(".mail-list-item[data-email-id]")
    for (var i = 0; i < items.length; i++) {
      var el = items[i]
      var pos = parseInt(el.dataset.position)
      var id = el.dataset.emailId
      if (isNaN(pos) || !id) continue
      this.setCachedRow(pos, id, el.outerHTML, this.viewMode)
    }

    if (this.cache.size > 0) {
      var positions = Array.from(this.cache.keys())
      this.frontierUp = Math.min.apply(null, positions)
      this.frontierDown = Math.max.apply(null, positions)
      if (this.navigationMode === "pagination") {
        this.pageStart = isNaN(pageStart) ? this.frontierUp : pageStart
        this.windowStart = this.pageStart
        this.effectiveCount = this.cache.size
        this.loadedRanges = [{ start: this.windowStart, end: this.windowStart + this.effectiveCount - 1 }]
        this.frontierUp = this.windowStart
        this.frontierDown = this.windowStart + this.effectiveCount - 1
        this.invalidateOffsets()
      } else {
        this.addLoadedRange(
          this.frontierUp,
          this.frontierDown
        )
        this.queueOtherViewRows(this.frontierUp, this.frontierDown)
      }
    }
    if (this.navigationMode === "pagination") {
      if (this.cache.size === 0) {
        this.windowStart = this.pageStart
        this.effectiveCount = 0
        this.frontierUp = this.pageStart
        this.frontierDown = this.pageStart - 1
        this.invalidateOffsets()
      }
    } else {
      this.updateEffectiveCount()
    }

    this.hasMore = this.totalCount > this.cache.size
    if (this.hasMore && this.cache.size > 0) {
      var maxPos = Math.max.apply(null, Array.from(this.cache.keys()))
      var lastItem = this.cache.get(maxPos)
      if (lastItem) this.nextCursor = lastItem.id
    }

    var selectedEl = scrollEl.querySelector(".envelope-active")
    if (selectedEl) {
      var parent = selectedEl.closest("[data-email-id]")
      if (parent) this.selectedEmailId = parent.dataset.emailId
    }

    this.windowedMode = false

    this.container.removeAttribute("data-hydrate-dropin")
    this.container.innerHTML = ""
    this.spacerTop = document.createElement("div")
    this.spacerBottom = document.createElement("div")
    this.itemsContainer = document.createElement("div")
    this.itemsContainer.style.position = "relative"
    this.itemsContainer.style.minWidth = "0"
    this.itemsContainer.style.overflowAnchor = "none"
    this.appendStickySearchGroup()
    this.container.appendChild(this.spacerTop)
    this.container.appendChild(this.itemsContainer)
    this.container.appendChild(this.spacerBottom)

    this.syncTableColumnsPlace()
    if (typeof window.applyMailTableColumnSettings === "function") {
      window.applyMailTableColumnSettings(this.container)
    }
    if (typeof window.applyMailCardFieldSettings === "function") {
      window.applyMailCardFieldSettings(this.container)
    }
    this.renderTableHeader()

    // Scroll before the first render: rendering at the top would start
    // loading the rows above the open message.
    if (this.selectedEmailId) {
      var selectedPos = this.indexById.get(this.selectedEmailId)
      if (selectedPos !== undefined) this.scrollToOffset(this.offsetAtPosition(selectedPos))
    }

    this.render()
    this.updatePaginationControls()
    if (VirtualMailList.fanInNext) {
      VirtualMailList.fanInNext = false
      this.fanInRows()
    } else if (VirtualMailList.moveFrom) {
      // The list this one replaced, within a search: move rather than refill.
      var previous = VirtualMailList.moveFrom
      VirtualMailList.moveFrom = null
      document.documentElement.classList.remove("mail-list-entering")
      this.animateListTransition(previous)
    } else if (options.animate !== false) {
      this.fanInRows()
    } else {
      document.documentElement.classList.remove("mail-list-entering")
    }
  }

  renderTableHeader() {
    var existing = this.container.querySelector(".mail-list-table-header")
    if (existing) existing.remove()
    if (this.viewMode !== "table") return

    var header = document.createElement("div")
    header.className = "mail-list-table-header mail-list-table-grid grid items-center gap-3 px-3 py-1.5 text-[10px] font-semibold uppercase tracking-wider text-muted-foreground bg-card/95 border-b border-border/70 sticky top-0 z-20 backdrop-blur-sm"
    header.style.opacity = "0"
    header.style.transform = "translateY(-4px)"
    header.style.transition = "opacity 140ms ease-out, transform 140ms ease-out"
    header.innerHTML = this.tableHeaderHTML()
    this.container.insertBefore(header, this.spacerTop)
    requestAnimationFrame(function () {
      header.style.opacity = "1"
      header.style.transform = "translateY(0)"
    })
  }

  setViewSwitchPending(pending) {
    if (!this.itemsContainer) return
    this.container.dataset.viewSwitchPending = pending ? "true" : "false"
    this.itemsContainer.style.transition = "opacity 220ms ease-out, transform 220ms ease-out, filter 220ms ease-out"
    if (pending) {
      this.itemsContainer.style.opacity = "0.72"
      this.itemsContainer.style.filter = "saturate(0.96)"
      return
    }
    this.itemsContainer.style.opacity = ""
    this.itemsContainer.style.transform = ""
    this.itemsContainer.style.filter = ""
    var container = this.itemsContainer
    setTimeout(function () {
      if (container.style.opacity === "") container.style.transition = ""
    }, 260)
  }

  tableHeaderHTML() {
    var accountMarkerStyle = String(this.container.dataset.accountMarkerStyle || "background-color: #8b5cf6").replace(/[&<>"]/g, function (ch) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[ch]
    })
    return '<div class="mail-list-table-heading flex items-center justify-center" data-mail-table-column="0" data-mail-table-column-id="accountMarker" data-mail-table-cell="accountMarker" title="' + goferT("js.mail.column.accountMarker") + '"><span class="account-color-marker size-2.5" style="' + accountMarkerStyle + '"></span><span class="mail-list-column-separator"></span></div>' +
      '<div class="mail-list-table-heading" data-mail-table-column="9" data-mail-table-column-id="account" data-mail-table-cell="account">' + goferT("js.mail.column.account") + '<span class="mail-list-column-resize" data-mail-table-resize="9"></span></div>' +
      '<div class="mail-list-table-heading text-center" data-mail-table-column="1" data-mail-table-column-id="starred" data-mail-table-cell="starred" title="' + goferT("js.mail.column.starred") + '"><svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" data-lucide="star" class="size-3 mx-auto"><path d="M11.525 2.295a.53.53 0 0 1 .95 0l2.31 4.679a2.12 2.12 0 0 0 1.595 1.16l5.166.751a.53.53 0 0 1 .294.904l-3.736 3.643a2.12 2.12 0 0 0-.611 1.878l.882 5.14a.53.53 0 0 1-.771.56l-4.618-2.428a2.12 2.12 0 0 0-1.973 0L6.396 21.01a.53.53 0 0 1-.77-.56l.881-5.139a2.12 2.12 0 0 0-.611-1.879L2.16 9.795a.53.53 0 0 1 .294-.906l5.165-.75a2.12 2.12 0 0 0 1.596-1.16z"/></svg><span class="mail-list-column-separator"></span></div>' +
      '<div class="mail-list-table-heading text-center" data-mail-table-column="2" data-mail-table-column-id="flagColor" data-mail-table-cell="flagColor" title="' + goferT("js.mail.flag_color.title") + '"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" data-lucide="flag" class="size-3 mx-auto" aria-hidden="true"><path d="M4 22V3c6-4 10 5 16 0v11c-6 4-10-5-16 0"/></svg><span class="mail-list-column-separator"></span></div>' +
      '<div class="mail-list-table-heading text-center" data-mail-table-column="3" data-mail-table-column-id="attachment" data-mail-table-cell="attachment" title="' + goferT("js.mail.column.attachment") + '"><svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" data-lucide="paperclip" class="size-3 mx-auto"><path d="m16 6-8.414 8.586a2 2 0 0 0 2.829 2.829l8.414-8.586a4 4 0 1 0-5.657-5.657l-8.379 8.551a6 6 0 1 0 8.485 8.485l8.379-8.551"/></svg><span class="mail-list-column-separator"></span></div>' +
      '<div class="mail-list-table-heading flex items-center justify-center" data-mail-table-column="4" data-mail-table-column-id="thread" data-mail-table-cell="thread" title="' + goferT("js.mail.column.thread") + '"><svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" data-lucide="messages-square" class="size-3"><path d="M14 9a2 2 0 0 1-2 2H6l-4 4V4a2 2 0 0 1 2-2h8a2 2 0 0 1 2 2z"></path><path d="M18 9h2a2 2 0 0 1 2 2v11l-4-4h-6a2 2 0 0 1-2-2v-1"></path></svg><span class="mail-list-column-separator"></span></div>' +
      '<div class="mail-list-table-heading pl-1" data-mail-table-column="5" data-mail-table-column-id="from" data-mail-table-cell="from">' + goferT("js.mail.column.from") + '<span class="mail-list-column-resize" data-mail-table-resize="5"></span></div>' +
      '<div class="mail-list-table-heading" data-mail-table-column="6" data-mail-table-column-id="to" data-mail-table-cell="to">' + goferT("js.mail.column.to") + '<span class="mail-list-column-resize" data-mail-table-resize="6"></span></div>' +
      '<div class="mail-list-table-heading" data-mail-table-column="7" data-mail-table-column-id="subject" data-mail-table-cell="subject">' + goferT("js.mail.column.subject") + '<span class="mail-list-column-resize" data-mail-table-resize="7"></span></div>' +
      '<div class="mail-list-table-heading min-w-12 text-right" data-mail-table-column="8" data-mail-table-column-id="date" data-mail-table-cell="date">' + goferT("js.mail.column.date") + '</div>'
  }

  async switchFolder(folderID, pushState) {
    if (folderID !== "search") {
      this.searchScope = null
      this.searchFrom = null
    }
    if (window.GoferMailSearch) window.GoferMailSearch.sync()
    if (pushState === undefined) pushState = true
    if (this.navigationMode === "pagination") {
      this.folderID = folderID
      this.selectedEmailId = null
      if (typeof setMailViewEmpty === "function") setMailViewEmpty()
      this.pageStart = 0
      await this.loadPage(0, { loadSelected: false, knownTotal: false, animation: { enterFrom: -8, exitTo: 14 } })
      this.updateHeader()
      this.updateSyncHeader()
      if (pushState) this.pushUrl()
      return
    }
    var transition = this.captureListTransition()
    this.selectedEmailId = null
    if (typeof setMailViewEmpty === "function") setMailViewEmpty()
    var params = "limit=" + this.mailListFetchLimit()
    var url = "/mail/folder/" + folderID + "/items?" + params
    url += "&view=" + encodeURIComponent(this.viewMode)
    url = this.withFilterParams(url)
    var html = await this.fetchHTML(url)

    this.reset()
    this.folderID = folderID
    this.ingestHTML(html)

    this.render()
    if (transition) this.animateListTransition(transition, { enterFrom: -8, exitTo: 14 })
    else this.animateRenderedRows({ enterFrom: -8 })
    this.updateHeader()
    this.updateSyncHeader()
    if (pushState) this.pushUrl()
  }

  async refreshCurrentFolder(options) {
    options = options || {}
    if (this.refreshInFlight) {
      this.refreshQueued = true
      this.refreshQueuedOptions = this.mergeRefreshOptions(this.refreshQueuedOptions, options)
      // A removal needs to wait for the queued refresh if the
      // current request started before the message was removed.
      if (!options.afterRemoval) return this.refreshInFlight
      await this.refreshInFlight.catch(function () {})
      return this.refreshInFlight
    }

    var self = this
    var folderID = this.folderID
    this.refreshInFlight = (async function () {
      if (self.navigationMode === "pagination") {
        await self.loadPage(self.pageStart, { preserveSelection: true, preserveExpandedThreads: true, loadSelected: false, preserveScroll: true, knownTotal: false, noAnimation: !!options.noAnimation, animation: { enterFrom: -12, exitTo: 12 } })
        self.updateHeader()
        self.updateSyncHeader()
        return
      }
      var transition = options.noAnimation ? null : self.captureListTransition()
      // Rows fetched ahead for this same request (a list kept off screen,
      // see app.js) are applied at once, without waiting on the network.
      var html = typeof options.html === "string" ? options.html : await self.fetchHTML(self.refreshURL(options))
      if (self.folderID !== folderID) return
      var selected = self.selectedEmailId
      var syncState = self.syncState
      var expandedSnapshot = self.captureExpandedThreads()
      var rebaseTopWindow = !!options.rebase || (!options.afterRemoval && (self.filterCount() > 0 || self.container.scrollTop < self.itemHeight * 2))
      var hardRebaseTopWindow = rebaseTopWindow && (self.windowStart !== 0 || self.frontierUp !== 0)
      var focusSelector = self.focusedMailRowSelector()
      if (hardRebaseTopWindow) {
        self.reset()
        self.selectedEmailId = selected
        self.syncState = syncState
      }
      self.ingestHTML(html)
      if (expandedSnapshot) self.restoreExpandedThreads(expandedSnapshot)
      self.prevFirst = null
      self.prevLast = null
      self.render({ focusSelector: focusSelector })
      if (transition) self.animateListTransition(transition, { enterFrom: -12, exitTo: 12 })
      self.updateHeader()
      self.updateSyncHeader()
      self.removeBanner()
    })()

    try {
      await this.refreshInFlight
      // A later sync can resolve a failed refresh. Prefetched rows may
      // predate the mutation, so they cannot confirm that a message stayed.
      if (this.pendingRemovals && this.folderID === folderID && typeof options.html !== "string") {
        this.pendingRemovals.forEach(function (pending) {
          if (pending.folderID === folderID && pending.retry) pending.onRefresh()
        })
      }
    } finally {
      this.refreshInFlight = null
      if (this.refreshQueued) {
        var queuedOptions = this.mergeRefreshOptions(options, this.refreshQueuedOptions)
        this.refreshQueued = false
        this.refreshQueuedOptions = null
        this.refreshCurrentFolder(queuedOptions).catch(function () {})
      }
    }
  }

  // A removal shifts the rows where the user is working, which can be
  // several windows below the first rows a normal refresh requests.
  refreshURL(options) {
    if (options && options.afterRemoval && !options.rebase && this.prevLast >= this.mailListFetchLimit()) {
      var start = Math.max(this.windowStart, this.prevFirst - this.overscan)
      return this.itemsURLForView(this.viewMode, start, this.chunkSize, { knownTotal: false })
    }
    var params = "limit=" + this.mailListFetchLimit()
    if (this.selectedEmailId) {
      params += "&selected=" + encodeURIComponent(this.selectedEmailId)
    }
    return this.withFilterParams("/mail/folder/" + this.folderID + "/items?" + params + "&view=" + encodeURIComponent(this.viewMode))
  }

  mergeRefreshOptions(base, next) {
    base = base || {}
    next = next || {}
    return {
      noAnimation: !!(base.noAnimation || next.noAnimation),
      rebase: !!(base.rebase || next.rebase),
      afterRemoval: !!(base.afterRemoval || next.afterRemoval),
    }
  }

  reset() {
    this.cache.clear()
    this.indexById.clear()
    this.dropOtherViewRows()
    this.loadedRanges = []
    this.totalCount = 0
    this.displayTotalCount = 0
    this.effectiveCount = 0
    this.windowStart = 0
    this.selectedEmailId = null
    this.nextCursor = null
    this.hasMore = true
    this.isLoading = false
    this.newEmailCount = 0
    this.syncState = { active: false, current: 0, total: 0 }
    this.activeFetches.clear()
    this.activeChunkFetches.clear()
    this.pendingLoadStart = null
    this.pendingLoadEnd = null
    this.loadingDirection = null
    this.loadError = null
    this.windowedMode = false
    this.anchorAbsoluteIndex = null
    this.suppressWindowShift = false
    this.prevFirst = null
    this.prevLast = null
    this.expandedThreads.clear()
    this.threadFetches.clear()
    this.rowPool = []
    this.hideEdgeSkeleton()
    this.visibleRows.clear()
    this.rowByIndex.clear()
    if (this.itemsContainer) this.itemsContainer.innerHTML = ""
    this.invalidateOffsets()
    this.container.scrollTop = 0
    this.frontierDown = -1
    this.frontierUp = 0
    this.removeBanner()
    this.updateSyncHeader()
  }

  // Row sizes depend on the screen (phone rows are shorter, and the root text size
  // differs), so they are worked out again when the screen crosses the breakpoint.
  refreshRowMetrics() {
    var anchor = this.positionAtOffset(this.container.scrollTop)
    this.itemHeight = listRemPx(this.viewMode === "table" ? listTableRowRem("--list-table-row", 2.75) : mailCardRowRem())
    this.subItemHeight = listRemPx(this.viewMode === "table" ? listTableRowRem("--list-table-sub-row", 2) : 3)
    this.forgetThreadHeights()
    this.invalidateOffsets()
    this.container.scrollTop = this.offsetAtPosition(anchor)
    // The visible range may be unchanged; the rows still need placing at the new size.
    this.prevFirst = null
    this.prevLast = null
    this.render()
  }

  setViewMode(viewMode, keepRows) {
    this.viewMode = viewMode === "table" ? "table" : "cards"
    this.itemHeight = listRemPx(this.viewMode === "table" ? listTableRowRem("--list-table-row", 2.75) : mailCardRowRem())
    this.subItemHeight = listRemPx(this.viewMode === "table" ? listTableRowRem("--list-table-sub-row", 2) : 3)
    this.forgetThreadHeights()
    this.container.dataset.viewMode = this.viewMode
    var mailList = document.getElementById("mail-list")
    if (mailList) mailList.dataset.mailListView = this.viewMode
    if (this.viewMode === "table" && typeof window.applyMailTableColumnSettings === "function") {
      window.applyMailTableColumnSettings(this.container)
    }
    if (this.viewMode === "cards" && typeof window.applyMailCardFieldSettings === "function") {
      window.applyMailCardFieldSettings(this.container)
    }
    this.renderTableHeader()
    this.invalidateOffsets()
    if (!keepRows) {
      this.cache.clear()
      this.indexById.clear()
      this.loadedRanges = []
      this.frontierDown = -1
      this.frontierUp = 0
      this.effectiveCount = 0
      this.windowStart = 0
      this.pendingLoadStart = null
      this.pendingLoadEnd = null
      this.loadingDirection = null
      this.loadError = null
      this.prevFirst = null
      this.prevLast = null
      this.rowPool = []
      this.hideEdgeSkeleton()
      this.visibleRows.clear()
      this.rowByIndex.clear()
      if (this.itemsContainer) this.itemsContainer.innerHTML = ""
    }
  }

  // A quiet switch (the window crossed the phone breakpoint, see app.js) hides the old
  // layout at once and fades the new rows in, without the pending state or the row
  // transition that follow the user's own switch.
  async switchViewModeQuietly(viewMode, load) {
    var items = this.itemsContainer
    if (items) {
      items.style.transition = "none"
      items.style.opacity = "0"
    }
    try {
      await load()
    } finally {
      items = this.itemsContainer
      if (items) {
        void items.offsetWidth
        items.style.transition = "opacity 140ms ease-out"
        items.style.opacity = ""
      }
    }
  }

  async switchViewMode(viewMode, options) {
    viewMode = viewMode === "table" ? "table" : "cards"
    if (viewMode === this.viewMode) return
    if (options && options.quiet) {
      var list = this
      return this.switchViewModeQuietly(viewMode, async function () {
        if (list.navigationMode === "pagination") {
          await list.loadPage(list.pageStart, { viewMode: viewMode, preserveSelection: true, loadSelected: false, preserveScroll: true, noAnimation: true })
          return
        }
        var anchorIndex = list.positionAtOffset(list.container.scrollTop)
        var rangeStart = Math.max(0, anchorIndex - list.overscan)
        var rangeEnd = Math.min(list.totalCount - 1, rangeStart + list.chunkSize - 1)
        var selected = list.selectedEmailId
        var html = await list.fetchHTML(list.itemsURLForView(viewMode, rangeStart, Math.max(1, rangeEnd - rangeStart + 1)))
        list.setViewMode(viewMode, false)
        list.ingestHTML(html)
        list.selectedEmailId = selected
        list.container.scrollTop = list.offsetAtPosition(anchorIndex)
        list.render()
      })
    }
    if (this.navigationMode === "pagination") {
      var pendingStartedAt = this.now()
      this.setViewSwitchPending(true)
      try {
        await this.loadPage(this.pageStart, {
          viewMode: viewMode,
          preserveSelection: true,
          loadSelected: false,
          preserveScroll: true,
          pendingStartedAt: pendingStartedAt,
          clearViewSwitchPending: true,
          animation: { enterFrom: -8, exitTo: 14, animateHeight: true, enterExisting: true },
        })
      } finally {
        if (this.container.dataset.viewSwitchPending === "true") this.setViewSwitchPending(false)
      }
      return
    }
    var transition = this.captureListTransition()
    var selected = this.selectedEmailId
    var oldItemHeight = this.itemHeight
    var targetItemHeight = viewMode === "table" ? 44 : 100
    var anchorIndex = this.positionAtOffset(this.container.scrollTop)
    var anchorOffset = Math.max(0, this.container.scrollTop - this.offsetAtPosition(anchorIndex))
    var anchorRatio = oldItemHeight > 0 ? Math.min(1, anchorOffset / oldItemHeight) : 0
    var viewportRows = Math.ceil(this.container.clientHeight / Math.max(1, targetItemHeight))
    var rangeStart = Math.max(0, anchorIndex - this.overscan)
    var rangeEnd = Math.min(this.totalCount - 1, rangeStart + Math.max(this.chunkSize, viewportRows + this.overscan * 2 + this.poolSlack) - 1)
    var rangeLimit = Math.max(1, rangeEnd - rangeStart + 1)
    // With the rows on screen fetched in this layout already, the switch is
    // made here, and the server is asked afterwards only to catch rows that
    // changed meanwhile, such as one just read.
    var firstShown = this.positionAtOffset(this.container.scrollTop)
    var lastShown = Math.min(this.totalCount - 1, this.positionAtOffset(this.container.scrollTop + this.container.clientHeight))
    var local = lastShown >= firstShown ? this.otherViewReply(viewMode, firstShown, lastShown, rangeStart, rangeEnd) : null
    if (local && local.length) {
      this.setViewMode(viewMode, false)
      for (var r = 0; r < local.length; r++) this.ingestHTML(local[r])
      this.selectedEmailId = selected
      this.container.scrollTop = this.offsetAtPosition(anchorIndex) + Math.round(anchorRatio * this.itemHeight)
      this.render()
      this.animateListTransition(transition, { enterFrom: -8, exitTo: 14, animateHeight: true, animateText: true })
      var list = this
      this.fetchHTML(this.itemsURLForView(viewMode, rangeStart, rangeLimit)).then(function (html) {
        if (list.viewMode !== viewMode) return
        list.ingestHTML(html)
        list.prevFirst = null
        list.prevLast = null
        list.render()
      }).catch(function () {})
      return
    }
    var pendingStart = performance.now ? performance.now() : Date.now()
    this.setViewSwitchPending(true)
    try {
      var html = await this.fetchHTML(this.itemsURLForView(viewMode, rangeStart, rangeLimit))
      var elapsed = (performance.now ? performance.now() : Date.now()) - pendingStart
      if (elapsed < 130) {
        await new Promise(function (resolve) { setTimeout(resolve, 130 - elapsed) })
      }
      this.setViewMode(viewMode, false)
      this.ingestHTML(html)
      this.selectedEmailId = selected
      this.container.scrollTop = this.offsetAtPosition(anchorIndex) + Math.round(anchorRatio * this.itemHeight)
      this.render()
      this.setViewSwitchPending(false)
      this.animateListTransition(transition, { enterFrom: -8, exitTo: 14, animateHeight: true, animateText: true })
    } catch (e) {
      this.setViewSwitchPending(false)
      throw e
    }
  }

  withFilterParams(url) {
    if (this.searchScope) url = url.replace(/^\/mail\/folder\/search\/(items|ids)/, "/mail/search/$1")
    var sep = url.indexOf("?") === -1 ? "?" : "&"
    var filters = this.filters || this.emptyFilters()
    var pairs = [
      ["unread", filters.unread ? "1" : ""],
      ["flag_color", filters.flagColor || ""],
      ["starred", filters.starred ? "1" : ""],
      ["attachments", filters.attachments ? "1" : ""],
      ["read", filters.read ? "1" : ""],
      ["no_attachments", filters.noAttachments ? "1" : ""],
      ["has_tags", filters.hasTags ? "1" : ""],
      ["no_tags", filters.noTags ? "1" : ""],
      ["threads_only", filters.threadsOnly ? "1" : ""],
      ["no_threads", filters.noThreads ? "1" : ""],
      ["participant", filters.participant || ""],
      ["from", filters.from || ""],
      ["to", filters.to || ""],
      ["recipient_type", filters.recipientType || ""],
      ["recipient_domain", filters.recipientDomain || ""],
      ["subject", filters.subject || ""],
      ["body", filters.body || ""],
      ["from_domain", filters.fromDomain || ""],
      ["attachment", filters.attachment || ""],
      ["attachment_type", filters.attachmentType || ""],
      ["attachment_extension", filters.attachmentExtension || ""],
      ["min_size_mb", filters.minSizeMB || ""],
      ["max_size_mb", filters.maxSizeMB || ""],
      ["account_id", filters.accountId || ""],
      ["q", filters.query || ""],
      ["after_date", filters.afterDate || ""],
      ["before_date", filters.beforeDate || ""],
      ["sort_by", filters.sortBy || "date"],
      ["sort_order", filters.sortOrder || "desc"],
    ]
    for (var i = 0; i < pairs.length; i++) {
      if (!pairs[i][1]) continue
      url += sep + encodeURIComponent(pairs[i][0]) + "=" + encodeURIComponent(pairs[i][1])
      sep = "&"
    }
    var tag = this.sidebarTag || this.emptySidebarTag()
    var filterTag = (filters.tag || tag.label || "").trim()
    if (filterTag) {
      url += sep + "tag=" + encodeURIComponent(filterTag)
      sep = "&"
    }
    if (tag.label === filterTag && tag.accountId) {
      url += sep + "tag_account_id=" + encodeURIComponent(tag.accountId)
      sep = "&"
    }
    if (tag.label === filterTag && tag.providerId) {
      url += sep + "tag_provider_id=" + encodeURIComponent(tag.providerId)
      sep = "&"
    }
    if (tag.label === filterTag && tag.providerId && tag.providerType) {
      url += sep + "tag_provider_type=" + encodeURIComponent(tag.providerType)
      sep = "&"
    }
    if (filters.unread && this.keptRead && this.keptRead.length) {
      url += sep + "keep=" + this.keptRead.join(",")
      sep = "&"
    }
    return this.searchScope && window.GoferMailSearch ? window.GoferMailSearch.scopeURL(url, this.searchScope) : url
  }

  // keepRead keeps emailId's row in an Unread list once it is read, as
  // opening a message there marks it read, until the filters change. The
  // server is told the latest 200 (maxKeepRead).
  keepRead(emailId) {
    if (!this.filters || !this.filters.unread || !/^\d+$/.test(String(emailId))) return
    var id = String(emailId)
    if (!this.keptRead) this.keptRead = []
    if (this.keptRead.indexOf(id) !== -1) return
    this.keptRead.push(id)
    if (this.keptRead.length > 200) this.keptRead.shift()
  }

  emptyFilters() {
    return {
      unread: false,
      starred: false,
      attachments: false,
      read: false,
      noAttachments: false,
      hasTags: false,
      noTags: false,
      threadsOnly: false,
      noThreads: false,
      participant: "",
      from: "",
      to: "",
      recipientType: "",
      recipientDomain: "",
      subject: "",
      body: "",
      fromDomain: "",
      attachment: "",
      attachmentType: "",
      attachmentExtension: "",
      minSizeMB: "",
      maxSizeMB: "",
      tag: "",
      flagColor: "",
      accountId: "",
      query: "",
      afterDate: "",
      beforeDate: "",
      sortBy: "date",
      sortOrder: "desc",
    }
  }

  // readFiltersFromURL reads the filters of an address's query, the page's
  // own by default.
  readFiltersFromURL(search) {
    var filters = this.emptyFilters()
    var params = new URLSearchParams(search === undefined ? window.location.search : search)
    filters.unread = params.get("unread") === "1"
    filters.starred = params.get("starred") === "1"
    filters.attachments = params.get("attachments") === "1"
    filters.read = params.get("read") === "1"
    filters.noAttachments = params.get("no_attachments") === "1"
    filters.hasTags = params.get("has_tags") === "1"
    filters.noTags = params.get("no_tags") === "1"
    filters.threadsOnly = params.get("threads_only") === "1"
    filters.noThreads = params.get("no_threads") === "1"
    filters.participant = (params.get("participant") || "").trim()
    filters.from = (params.get("from") || "").trim()
    filters.to = (params.get("to") || "").trim()
    filters.recipientType = (params.get("recipient_type") || "").trim()
    filters.recipientDomain = (params.get("recipient_domain") || "").trim()
    filters.subject = (params.get("subject") || "").trim()
    filters.body = (params.get("body") || "").trim()
    filters.fromDomain = (params.get("from_domain") || "").trim()
    filters.attachment = (params.get("attachment") || "").trim()
    filters.attachmentType = (params.get("attachment_type") || "").trim()
    filters.attachmentExtension = (params.get("attachment_extension") || "").trim()
    filters.minSizeMB = (params.get("min_size_mb") || "").trim()
    filters.maxSizeMB = (params.get("max_size_mb") || "").trim()
    filters.tag = (params.get("tag") || params.get("tag_provider_id") || "").trim()
    filters.flagColor = params.get("flag_color") || ""
    filters.accountId = (params.get("account_id") || "").trim()
    filters.query = (params.get("q") || "").trim()
    filters.afterDate = (params.get("after_date") || "").trim()
    filters.beforeDate = (params.get("before_date") || "").trim()
    filters.sortBy = (params.get("sort_by") || "date").trim()
    filters.sortOrder = (params.get("sort_order") || "desc").trim()
    if (filters.hasTags) filters.noTags = false
    if (filters.threadsOnly) filters.noThreads = false
    if (filters.attachmentType !== "custom") filters.attachmentExtension = ""
    else filters.attachmentExtension = filters.attachmentExtension.replace(/^\./, "").toLowerCase()
    var minSize = parseFloat(filters.minSizeMB)
    var maxSize = parseFloat(filters.maxSizeMB)
    if (!isFinite(minSize) || minSize <= 0) filters.minSizeMB = ""
    if (!isFinite(maxSize) || maxSize <= 0) filters.maxSizeMB = ""
    if (filters.minSizeMB && filters.maxSizeMB && minSize > maxSize) {
      var originalMin = filters.minSizeMB
      filters.minSizeMB = filters.maxSizeMB
      filters.maxSizeMB = originalMin
    }
    return filters
  }

  emptySidebarTag() {
    return {
      label: "",
      accountId: "",
      providerId: "",
      providerType: "",
    }
  }

  readSidebarTagFromURL(search) {
    var params = new URLSearchParams(search === undefined ? window.location.search : search)
    var label = (params.get("tag") || params.get("tag_provider_id") || "").trim()
    return {
      label: label,
      accountId: label ? (params.get("tag_account_id") || "").trim() : "",
      providerId: label ? (params.get("tag_provider_id") || "").trim() : "",
      providerType: label ? (params.get("tag_provider_type") || "").trim() : "",
    }
  }

  setSidebarTag(tag) {
    tag = tag || {}
    var label = (tag.label || "").trim()
    this.sidebarTag = {
      label: label,
      accountId: label ? (tag.accountId || "").trim() : "",
      providerId: label ? (tag.providerId || "").trim() : "",
      providerType: label ? (tag.providerType || "").trim() : "",
    }
  }

  syncFilterInputs() {
    var search = document.querySelector("[data-mail-search-input]")
    if (search) {
      search.dataset.mailCommittedQuery = this.filters.query || ""
      search.value = this.filters.query || ""
    }
    if (typeof window.syncMailFilterControls === "function") window.syncMailFilterControls(this.filters || this.emptyFilters())
  }

  filterQueryString() {
    var params = new URLSearchParams()
    var filters = this.filters || this.emptyFilters()
    if (filters.unread) params.set("unread", "1")
    if (filters.starred) params.set("starred", "1")
    if (filters.attachments) params.set("attachments", "1")
    if (filters.read) params.set("read", "1")
    if (filters.noAttachments) params.set("no_attachments", "1")
    if (filters.hasTags) params.set("has_tags", "1")
    if (filters.noTags) params.set("no_tags", "1")
    if (filters.threadsOnly) params.set("threads_only", "1")
    if (filters.noThreads) params.set("no_threads", "1")
    if (filters.participant) params.set("participant", filters.participant)
    if (filters.from) params.set("from", filters.from)
    if (filters.to) params.set("to", filters.to)
    if (filters.recipientType) params.set("recipient_type", filters.recipientType)
    if (filters.recipientDomain) params.set("recipient_domain", filters.recipientDomain)
    if (filters.subject) params.set("subject", filters.subject)
    if (filters.body) params.set("body", filters.body)
    if (filters.fromDomain) params.set("from_domain", filters.fromDomain)
    if (filters.attachment) params.set("attachment", filters.attachment)
    if (filters.attachmentType) params.set("attachment_type", filters.attachmentType)
    if (filters.attachmentExtension) params.set("attachment_extension", filters.attachmentExtension)
    if (filters.minSizeMB) params.set("min_size_mb", filters.minSizeMB)
    if (filters.maxSizeMB) params.set("max_size_mb", filters.maxSizeMB)
    var tag = this.sidebarTag || this.emptySidebarTag()
    var filterTag = (filters.tag || tag.label || "").trim()
    if (filterTag) params.set("tag", filterTag)
    if (filters.flagColor) params.set("flag_color", filters.flagColor)
    if (filters.accountId) params.set("account_id", filters.accountId)
    if (filters.query) params.set("q", filters.query)
    if (filters.afterDate) params.set("after_date", filters.afterDate)
    if (filters.beforeDate) params.set("before_date", filters.beforeDate)
    params.set("sort_by", filters.sortBy || "date")
    params.set("sort_order", filters.sortOrder || "desc")
    if (tag.label === filterTag && tag.accountId) params.set("tag_account_id", tag.accountId)
    if (tag.label === filterTag && tag.providerId) params.set("tag_provider_id", tag.providerId)
    if (tag.label === filterTag && tag.providerId && tag.providerType) params.set("tag_provider_type", tag.providerType)
    if (this.searchScope && window.GoferMailSearch) {
      // A search switched to in place knows the folder it started from before
      // the address does (GoferMailSearch.enter).
      var origin = this.searchFrom || new URLSearchParams(window.location.search).get("search_from")
      if (origin) params.set("search_from", origin)
      return window.GoferMailSearch.scopeURL("?" + params.toString(), this.searchScope).slice(1)
    }
    return params.toString()
  }

  filterCount() {
    var filters = this.filters || this.emptyFilters()
    return (filters.unread ? 1 : 0) + (filters.starred ? 1 : 0) + (filters.attachments ? 1 : 0) +
      (filters.read ? 1 : 0) + (filters.noAttachments ? 1 : 0) + (filters.hasTags ? 1 : 0) + (filters.noTags ? 1 : 0) +
      (filters.threadsOnly ? 1 : 0) + (filters.noThreads ? 1 : 0) + (filters.participant ? 1 : 0) + (filters.from ? 1 : 0) + (filters.to ? 1 : 0) +
      (filters.recipientType ? 1 : 0) + (filters.recipientDomain ? 1 : 0) + (filters.subject ? 1 : 0) + (filters.body ? 1 : 0) + (filters.fromDomain ? 1 : 0) +
      (filters.attachment ? 1 : 0) + (filters.attachmentType ? 1 : 0) + (filters.minSizeMB ? 1 : 0) + (filters.maxSizeMB ? 1 : 0) + (filters.tag ? 1 : 0) + (filters.flagColor ? 1 : 0) + (filters.accountId ? 1 : 0) +
      (filters.query ? 1 : 0) + (filters.afterDate ? 1 : 0) + (filters.beforeDate ? 1 : 0)
  }

  // applyFilters reloads the list for new filters. options.replace fans the
  // old rows out and then the new ones in (clearForTransition, fanInRows),
  // as starting or ending a search does; otherwise the rows move in one go
  // (animateListTransition), as a change within a search does.
  async applyFilters(filters, options) {
    var replacing = !!(options && options.replace) && !this.prefersReducedMotion()
    var next = this.emptyFilters()
    filters = filters || {}
    for (var key in next) {
      if (typeof next[key] === "boolean") next[key] = !!filters[key]
      else next[key] = (filters[key] || "").trim()
    }
    this.filters = next
    this.keptRead = []
    if (this.navigationMode === "pagination") {
      var previousSelectedPaginated = this.selectedEmailId
      if (replacing) {
        // A page renders as soon as it loads, so it waits for the rows to leave.
        await this.clearForTransition()
        this.releaseClearedRows()
      }
      try {
        await this.loadPage(0, replacing ? { preserveSelection: true, loadSelected: false, knownTotal: false, noAnimation: true }
          : { preserveSelection: true, loadSelected: false, knownTotal: false })
      } finally {
        if (replacing && this.itemsContainer) this.itemsContainer.style.visibility = ""
      }
      if (previousSelectedPaginated && this.indexById.has(previousSelectedPaginated)) this.selectedEmailId = previousSelectedPaginated
      else this.selectedEmailId = null
      this.prevFirst = null
      this.prevLast = null
      this.render()
      this.syncSelectionClasses(this.itemsContainer)
      if (options && options.pushUrl) this.pushUrl()
      else this.replaceUrl()
      this.updateFilteredSelection(previousSelectedPaginated)
      if (replacing) this.fanInRows()
      return
    }
    var transition = replacing ? null : this.captureListTransition()
    var previousSelected = this.selectedEmailId
    var params = "limit=" + this.mailListFetchLimit() + "&view=" + encodeURIComponent(this.viewMode)
    if (previousSelected) params += "&selected=" + encodeURIComponent(previousSelected)
    // The old rows leave while the new ones load.
    var leaving = replacing ? this.clearForTransition() : null
    var html
    try {
      html = await this.fetchHTML(this.withFilterParams("/mail/folder/" + this.folderID + "/items?" + params))
      if (leaving) await leaving
    } catch (err) {
      if (replacing) this.cancelTransitionClear()
      throw err
    }
    if (replacing) this.releaseClearedRows()
    var syncState = this.syncState
    this.reset()
    this.syncState = syncState
    this.ingestHTML(html)
    if (previousSelected && this.indexById.has(previousSelected)) {
      this.selectedEmailId = previousSelected
    } else {
      this.selectedEmailId = null
    }
    this.render()
    if (replacing) {
      if (this.itemsContainer) this.itemsContainer.style.visibility = ""
      this.fanInRows()
    } else {
      this.animateListTransition(transition)
    }
    // options.pushUrl, for a search switched to in place, moves to its
    // address only now that its rows are in, as a typed search's address
    // changes: an address that changes sooner sets off work elsewhere (a
    // password manager rescanning the page, say) while the list is moving.
    // The header follows the address.
    if (options && options.pushUrl) this.pushUrl()
    else this.replaceUrl()
    this.updateHeader()
    this.updateFilteredSelection(previousSelected)
  }

  updateFilteredSelection(previousSelected) {
    if (this.selectedEmailId && this.selectedEmailId !== previousSelected && typeof htmx !== "undefined") {
      if (typeof showMailViewLoading === "function") showMailViewLoading()
      htmx.ajax("GET", typeof mailViewRequestURL === "function" ? mailViewRequestURL(this.selectedEmailId) : "/email/" + this.selectedEmailId, "#mail-view")
      return
    }
    if (!this.selectedEmailId) {
      if (typeof setMailViewEmpty === "function") setMailViewEmpty()
    }
  }

  // onEmailSelected marks the open message; inThread when it was opened
  // from an expanded thread rather than its row.
  onEmailSelected(emailId, options) {
    this.selectedEmailId = emailId
    this.selectedInThread = !!(options && options.inThread)
    this.syncSelectionClasses(this.itemsContainer)
    this.pushUrl()
  }

  ensureSelectionWindowed() {}

  pushUrl() {
    var path = this.searchScope ? "/mail/search" : "/folder/" + this.folderID
    if (!this.searchScope && this.selectedEmailId) {
      path += "/" + this.selectedEmailId
    }
    var query = new URLSearchParams(this.filterQueryString())
    if (this.searchScope && this.selectedEmailId) query.set("selected", this.selectedEmailId)
    if (query.toString()) path += "?" + query.toString()
    if (window.location.pathname + window.location.search !== path) {
      // fromList lets the small-screen back button return to the list with history.back().
      var fromList = !!this.selectedEmailId && !(history.state && history.state.email)
      // The list's own address, as it was loaded or last written: going back
      // to it closes the message in place (see mailListPopState).
      // A page opened straight on a message has no list address to go to.
      if (fromList && !/^\/folder\/[^/]+\/[^/]+$/.test(window.location.pathname)) this.listAddress = window.location.pathname + window.location.search
      history.pushState({ folder: this.folderID, email: this.selectedEmailId, fromList: fromList }, "", path)
    }
    // Another folder's list has an address of its own. With the old one kept,
    // going back to the folder before would leave this list in its place.
    if (!this.selectedEmailId) this.listAddress = path
  }

  replaceUrl() {
    var path = this.searchScope ? "/mail/search" : "/folder/" + this.folderID
    if (!this.searchScope && this.selectedEmailId) path += "/" + this.selectedEmailId
    var query = new URLSearchParams(this.filterQueryString())
    if (this.searchScope && this.selectedEmailId) query.set("selected", this.selectedEmailId)
    if (query.toString()) path += "?" + query.toString()
    history.replaceState({ folder: this.folderID, email: this.selectedEmailId || null }, "", path)
    if (!this.selectedEmailId) this.listAddress = path
  }

  showNewEmailBanner() {
    var self = this
    if (this.bannerEl) return
    this.bannerEl = document.createElement("div")
    this.bannerEl.className = "new-email-banner"
    this.bannerEl.textContent = goferTn("js.mail.list.new_emails", this.newEmailCount)
    this.bannerEl.addEventListener("click", function () {
      self.container.scrollTop = 0
      self.refreshCurrentFolder({ rebase: true }).catch(function () {})
    })
    this.container.insertBefore(this.bannerEl, this.itemsContainer)
  }

  removeBanner() {
    if (this.bannerEl) {
      this.bannerEl.remove()
      this.bannerEl = null
    }
  }

  // The folder or tag whose own table columns show, if it has some
  // (ui-settings.js). It follows the header, which names the same place.
  syncTableColumnsPlace() {
    var tag = this.sidebarTag || this.emptySidebarTag()
    var place = this.searchScope || typeof window.mailTableColumnsPlace !== "function" ? "" : window.mailTableColumnsPlace(this.folderID, tag)
    if (this.container.dataset.tableColumnsPlace === place) return
    // The first place is set before anything is drawn, with nothing to move.
    var before = this.container.dataset.tableColumnsPlace === undefined ? null : this.measureTableHeader()
    this.container.dataset.tableColumnsPlace = place
    if (typeof window.applyMailTableColumnSettings === "function") window.applyMailTableColumnSettings(this.container)
    if (before) this.animateTableHeader(before)
  }

  // measureTableHeader notes where each column name sits in the table
  // header, so animateTableHeader can move them to where other columns put
  // them. A move still under way is measured where it is, and goes on from
  // there.
  measureTableHeader() {
    if (this.viewMode !== "table" || this.prefersReducedMotion()) return null
    var header = this.container.querySelector(".mail-list-table-header")
    if (!header || typeof header.animate !== "function") return null
    var box = header.getBoundingClientRect()
    var cells = new Map()
    header.querySelectorAll(":scope > [data-mail-table-column-id]").forEach(function (cell) {
      var rect = cell.getBoundingClientRect()
      if (!rect.width) return
      cells.set(cell.dataset.mailTableColumnId, {
        cell: cell,
        left: rect.left - box.left,
        top: rect.top - box.top,
        width: rect.width,
        height: rect.height,
        display: getComputedStyle(cell).display,
      })
    })
    ;(this.tableHeaderAnimations || []).forEach(function (animation) { animation.cancel() })
    this.tableHeaderAnimations = []
    header.querySelectorAll(":scope > [data-mail-table-header-leaving]").forEach(function (clone) { clone.remove() })
    return {
      header: header,
      cells: cells,
      columns: this.container.style.getPropertyValue("--mail-list-table-columns"),
      hidden: this.container.dataset.mailTableHidden || "",
    }
  }

  // animateTableHeader moves the column names from where measureTableHeader
  // found them to where the columns now put them, paced with the rows
  // changing below: a name in both slides and stretches to its new place,
  // one gone fades out where it was, and one new fades in as the new rows
  // arrive.
  animateTableHeader(before) {
    var header = before.header
    if (!header.isConnected) return
    if (before.columns === this.container.style.getPropertyValue("--mail-list-table-columns") && before.hidden === (this.container.dataset.mailTableHidden || "")) return
    // Everything is measured before any animation starts, so the header is
    // laid out once.
    var box = header.getBoundingClientRect()
    var after = []
    header.querySelectorAll(":scope > [data-mail-table-column-id]").forEach(function (cell) {
      var rect = cell.getBoundingClientRect()
      if (rect.width) after.push({ cell: cell, left: rect.left - box.left, width: rect.width })
    })
    var animations = this.tableHeaderAnimations
    var staying = new Set()
    after.forEach(function (item) {
      var id = item.cell.dataset.mailTableColumnId
      var old = before.cells.get(id)
      if (!old) {
        animations.push(item.cell.animate([
          { opacity: 0, translate: "0 -4px" },
          { opacity: 1, translate: "0 0" },
        ], { duration: 220, delay: 60, easing: "cubic-bezier(0, 0, 0.6, 1)", fill: "backwards" }))
        return
      }
      staying.add(id)
      var dx = old.left - item.left
      if (Math.abs(dx) < 0.5 && Math.abs(old.width - item.width) < 0.5) return
      animations.push(item.cell.animate([
        { translate: dx + "px 0", width: old.width + "px" },
        { translate: "0 0", width: item.width + "px" },
      ], { duration: 300, easing: "cubic-bezier(0.2, 0, 0, 1)" }))
    })
    // A name gone is drawn where it was, over the header, while it fades.
    before.cells.forEach(function (old, id) {
      if (staying.has(id)) return
      var clone = old.cell.cloneNode(true)
      clone.setAttribute("data-mail-table-header-leaving", "")
      clone.setAttribute("aria-hidden", "true")
      clone.removeAttribute("data-mail-table-column-id")
      clone.querySelectorAll("[data-mail-table-resize]").forEach(function (handle) { handle.removeAttribute("data-mail-table-resize") })
      clone.style.position = "absolute"
      clone.style.pointerEvents = "none"
      clone.style.margin = "0"
      clone.style.display = old.display
      clone.style.left = old.left + "px"
      clone.style.top = old.top + "px"
      clone.style.width = old.width + "px"
      clone.style.height = old.height + "px"
      header.appendChild(clone)
      var fade = clone.animate([{ opacity: 1 }, { opacity: 0 }], { duration: 180, easing: "cubic-bezier(0.4, 0, 1, 1)", fill: "forwards" })
      var remove = function () { clone.remove() }
      fade.finished.then(remove, remove)
      animations.push(fade)
    })
  }

  updateHeader() {
    // A list that is off the page can still finish a refresh, such as the
    // one a step back in the history left. The header is another list's then.
    if (!this.container.isConnected) return
    if (window.GoferMailSearch) window.GoferMailSearch.sync()
    this.syncTableColumnsPlace()
    var nameEl = document.getElementById("mail-folder-name")
    var folderName = document.querySelector('aside a[hx-get="/folder/' + this.folderID + '"] span.truncate')
    // Changing the filters shows this name (syncMailFolderHeading in app.js).
    if (nameEl && folderName) nameEl.setAttribute("data-mail-folder-default-name", folderName.textContent.trim())
    // Search results are named so, a tag's among them, and so is a contact's
    // mail, as the server does.
    if (nameEl && this.searchScope) {
      nameEl.textContent = goferT("js.mail.search_results")
    } else if (nameEl && this.filters && this.filters.participant) {
      nameEl.textContent = goferT("js.mail.all_mail")
    } else if (nameEl) {
      var name = folderName
      var tag = this.sidebarTag || this.emptySidebarTag()
      if (tag.label) {
        var tagLinks = document.querySelectorAll("aside a[data-sidebar-tag-filter]")
        for (var i = 0; i < tagLinks.length; i++) {
          if ((tagLinks[i].dataset.sidebarTagLabel || "") === tag.label && (tagLinks[i].dataset.sidebarTagAccount || "") === tag.accountId) {
            name = tagLinks[i].querySelector("span.truncate")
            break
          }
        }
      }
      if (name) nameEl.textContent = name.textContent.trim()
    }
    var countEl = document.getElementById("mail-folder-count")
    if (countEl) {
      countEl.className = "inline-flex h-5 min-w-10 items-center justify-center rounded-full bg-muted px-2 text-xs font-medium text-muted-foreground shadow-[0_1px_2px_rgba(0,0,0,0.06)]"
      countEl.textContent = String(this.displayTotalCount)
    }
    if (typeof syncMailDeleteActionState === "function") syncMailDeleteActionState()
  }

  updateSyncHeader() {
    var list = document.getElementById("mail-list")
    if (!list) return
    var row = document.getElementById("mail-sync-status")
    var rowCreated = false
    if (!row) {
      row = document.createElement("div")
      row.id = "mail-sync-status"
      row.className = "pointer-events-none absolute inset-x-0 bottom-0 z-30 translate-y-6 scale-[0.98] px-3 pb-4 opacity-0 transition-[opacity,transform] duration-300 ease-out"
      row.setAttribute("role", "status")
      row.setAttribute("aria-live", "polite")
      row.setAttribute("aria-hidden", "true")
      row.innerHTML =
        '<div class="relative overflow-hidden rounded-xl border border-border bg-card/98 px-3.5 py-3 shadow-[0_14px_38px_rgba(0,0,0,0.24),0_2px_8px_rgba(0,0,0,0.14)] ring-1 ring-black/5 dark:ring-white/10 backdrop-blur-md">' +
          '<div class="absolute inset-x-0 top-0 h-px bg-gradient-to-r from-transparent via-foreground/15 to-transparent"></div>' +
          '<div class="flex items-center justify-between gap-3">' +
            '<div class="flex min-w-0 items-center gap-2.5">' +
              '<span class="flex size-8 shrink-0 items-center justify-center rounded-lg border border-primary/25 bg-primary/10 text-primary shadow-sm">' +
                '<svg class="size-4 animate-spin" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 12a9 9 0 1 1-2.64-6.36"/><path d="M21 3v6h-6"/></svg>' +
              '</span>' +
              '<div class="min-w-0">' +
                '<div class="text-[10px] font-bold uppercase tracking-[0.12em] text-primary">' + goferT("js.mail.sync.in_progress") + '</div>' +
                '<div id="mail-sync-text" class="mt-0.5 truncate text-xs font-medium text-foreground">' + goferT("js.mail.sync.folder") + '</div>' +
              '</div>' +
            '</div>' +
            '<span id="mail-sync-count" class="shrink-0 rounded-md border border-primary/20 bg-primary/10 px-2 py-1 text-[11px] font-semibold tabular-nums text-primary"></span>' +
          '</div>' +
          '<div class="mt-2.5 h-2 w-full overflow-hidden rounded-full bg-primary/10 ring-1 ring-inset ring-primary/10">' +
            '<div id="mail-sync-progress" class="h-full rounded-full bg-primary transition-all duration-300 ease-out" style="width: 8%"></div>' +
          '</div>' +
        '</div>'
      var body = list.querySelector("[data-mail-list-body]")
      if (body) body.appendChild(row)
      else list.appendChild(row)
      rowCreated = true
      this.syncBannerShownAt = 0
    }

    var hide = function () {
      this.syncBannerHideTimer = null
      this.syncBannerShownAt = 0
      row.classList.add("pointer-events-none", "translate-y-6", "scale-[0.98]", "opacity-0")
      row.classList.remove("translate-y-0", "scale-100", "opacity-100")
      row.setAttribute("aria-hidden", "true")
    }.bind(this)
    if (!this.syncState || !this.syncState.active) {
      clearTimeout(this.syncBannerShowTimer)
      this.syncBannerShowTimer = null
      if (this.syncBannerHideTimer) return
      // A banner that just appeared stays briefly so it never blinks out.
      var visibleFor = this.syncBannerShownAt ? Date.now() - this.syncBannerShownAt : Infinity
      if (visibleFor < this.syncBannerMinVisible) {
        this.syncBannerHideTimer = setTimeout(hide, this.syncBannerMinVisible - visibleFor)
      } else {
        hide()
      }
      return
    }
    clearTimeout(this.syncBannerHideTimer)
    this.syncBannerHideTimer = null
    var cur = this.syncState.current || 0
    var total = this.syncState.total || 0
    var text = document.getElementById("mail-sync-text")
    var count = document.getElementById("mail-sync-count")
    var bar = document.getElementById("mail-sync-progress")
    if (text) {
      text.textContent = this.syncHeaderText()
    }
    if (count) {
      count.textContent = this.syncCountLabel()
    }
    if (bar) {
      if (!this.syncUsesIndeterminateProgress() && total > 0) {
        var pct = Math.max(4, Math.min(100, (cur / total) * 100))
        bar.style.width = pct + "%"
        bar.style.animation = "none"
        bar.style.transform = "translateX(0)"
      } else {
        bar.style.width = "35%"
        bar.style.animation = "mailSyncIndeterminate 1.2s ease-in-out infinite"
        bar.style.transform = ""
      }
    }
    if (this.syncBannerShownAt) return
    var show = function () {
      this.syncBannerShowTimer = null
      if (!this.syncState || !this.syncState.active || !row.isConnected) return
      this.syncBannerShownAt = Date.now()
      row.classList.remove("pointer-events-none", "translate-y-6", "scale-[0.98]", "opacity-0")
      row.classList.add("translate-y-0", "scale-100", "opacity-100")
      row.setAttribute("aria-hidden", "false")
    }.bind(this)
    if (this.syncIsLargeDownload()) {
      clearTimeout(this.syncBannerShowTimer)
      this.syncBannerShowTimer = null
      if (rowCreated) window.requestAnimationFrame(show)
      else show()
      return
    }
    // Most syncs are quick refreshes that finish before this delay, so they never show the banner.
    if (!this.syncBannerShowTimer) this.syncBannerShowTimer = setTimeout(show, this.syncBannerDelay)
  }

  // A real message download with many messages left is worth showing without waiting.
  syncIsLargeDownload() {
    var state = this.syncState || {}
    if (state.refreshOnly || state.totalEstimated) return false
    var current = Number(state.current) || 0
    var total = Number(state.total) || 0
    return current > 0 && total - current >= this.syncBannerLargeRemaining
  }

  onNewEmail() {
    if (this.navigationMode === "pagination") {
      this.loadPage(0, { preserveSelection: true, preserveExpandedThreads: true, loadSelected: false, knownTotal: false, animation: { enterFrom: -12, exitTo: 12 } }).catch(function () {})
      return
    }
    if (this.container.scrollTop < this.itemHeight * 2) {
      this.removeBanner()
      this.refreshCurrentFolder({ rebase: true }).catch(function () {})
    } else {
      this.newEmailCount++
      this.showNewEmailBanner()
    }
  }

  invalidateItem(emailId) {
    if (this.navigationMode === "pagination") {
      this.loadPage(this.pageStart, { preserveSelection: true, preserveExpandedThreads: true, loadSelected: false, preserveScroll: true, animation: { enterFrom: -8, exitTo: 12 } }).catch(function () {})
      return
    }
    var pos = this.indexById.get(emailId)
    if (pos === undefined) return
    var item = this.cache.get(pos)
    if (item) {
      item.html = ""
    }

    var url = "/mail/folder/" + this.folderID + "/items?start=" + pos + "&limit=1&view=" + encodeURIComponent(this.viewMode)
    if (this.selectedEmailId) {
      url += "&selected=" + encodeURIComponent(this.selectedEmailId)
    }
    url = this.withFilterParams(url)
    var self = this
    fetch(url, { headers: { Accept: "text/html" } })
      .then(function (r) { return r.text() })
      .then(function (html) {
        self.ingestHTML(html)
        self.prevFirst = null
        self.prevLast = null
        self.render()
      })
      .catch(function () {})
  }

  // toggleThreadExpand opens or closes a thread under its row. Closing is
  // immediate: the rows below slide up into place. Opening uses the request
  // a touch on the toggle may already have started (prefetchThreadSubItems):
  // messages already in, or in within THREAD_PLACEHOLDER_WAIT, are shown
  // straight away. Slower ones get as many placeholder rows as the thread
  // has messages, which the messages replace when they arrive; drawing the
  // placeholders first only made a quick answer show later.
  async toggleThreadExpand(emailId, options) {
    var pos = this.indexById.get(emailId)
    if (pos === undefined) return
    // Small screens expand a thread in place without selecting (and so opening) it.
    if (!options || options.select !== false) this.onEmailSelected(emailId)
    if (this.expandedThreads.has(emailId)) {
      var previousLayout = this.captureRenderedLayout()
      this.threadFetches.delete(emailId)
      this.expandedThreads.delete(emailId)
      this.redrawThreads(previousLayout, emailId)
      return
    }

    if (!this.cache.get(pos)) return
    var request = this.prefetchThreadSubItems(emailId)
    if (!request) return

    // A close can arrive even before the placeholders appear. Only this
    // opening may draw its response or release its request.
    var expanded = { subCount: 0, html: "", placeholder: true }
    this.expandedThreads.set(emailId, expanded)
    var self = this
    function showItems(html, count, placeholder) {
      var layout = self.captureRenderedLayout()
      var entering = !expanded.html
      expanded.entering = entering
      expanded.html = html
      expanded.subCount = count
      expanded.placeholder = placeholder
      expanded.measuredHeight = 0
      self.redrawThreads(layout, emailId)
      if (!entering) return
      if (self.viewMode === "table") requestAnimationFrame(function () { self.finishThreadEnter(emailId) })
      else setTimeout(function () { self.finishThreadEnter(emailId) }, 130)
    }
    setTimeout(function () {
      if (self.expandedThreads.get(emailId) !== expanded || !expanded.placeholder) return
      var count = self.threadPlaceholderCount(emailId)
      showItems(self.threadPlaceholderHTML(count), count, true)
    }, THREAD_PLACEHOLDER_WAIT)

    var html
    try {
      html = await request
    } catch (e) {
      html = null
    }
    if (this.expandedThreads.get(emailId) !== expanded) return
    this.threadFetches.delete(emailId)
    var sub = html ? this.threadSubItemsHTML(html, emailId) : null
    if (sub) {
      showItems(sub.html, sub.count, false)
    } else {
      var layout = this.captureRenderedLayout()
      this.expandedThreads.delete(emailId)
      if (expanded.html) this.redrawThreads(layout, emailId)
    }
  }

  // threadSubItemsHTML is the whole thread from the server's answer, in the
  // reading pane's order, or null when the row's message is all there is.
  // The row's own message keeps its place and is marked, so the list reads
  // in order around it.
  threadSubItemsHTML(html, emailId) {
    var tmp = document.createElement("template")
    tmp.innerHTML = html
    var wrapper = tmp.content.firstElementChild
    var subItems = wrapper ? wrapper.querySelectorAll("[data-sub-email-id]") : []
    var out = ""
    var others = 0
    for (var i = 0; i < subItems.length; i++) {
      if (subItems[i].dataset.subEmailId === emailId) subItems[i].setAttribute("data-thread-self", "")
      else others++
      out += subItems[i].outerHTML
    }
    return others ? { html: out, count: subItems.length } : null
  }

  // A folder refresh keeps expanded messages from the cache. Remove just
  // the confirmed message so a sibling can keep focus through the redraw.
  removeThreadMessage(parentId, emailId) {
    var thread = this.expandedThreads.get(parentId)
    if (!thread || thread.placeholder) return
    var tmp = document.createElement("template")
    tmp.innerHTML = thread.html
    var message = tmp.content.querySelector('[data-sub-email-id="' + this.cssEscape(emailId) + '"]')
    if (!message) return
    var layout = this.captureRenderedLayout()
    message.remove()
    thread.html = tmp.innerHTML
    thread.subCount--
    thread.measuredHeight = 0
    this.redrawThreads(layout, parentId)
  }

  // redrawThreads draws the list after the thread threadId opened, closed or
  // filled in, and slides the rows that moved from where they were.
  redrawThreads(previousLayout, threadId) {
    // A slow thread can grow by more than the entire rendered window after
    // the user has moved past it. Keep the focused row at its screen position
    // before choosing which shells to recycle, then account for measurement.
    var before = previousLayout.get(threadId)
    var active = document.activeElement
    var pos = this.indexById.get(threadId)
    var anchor
    if (before && pos !== undefined && active && this.itemsContainer.contains(active)) {
      // During a slide the next row may still overlap the placeholders.
      // Its virtual position already reflects the order of the messages.
      var slot = active.closest(".mail-list-thread-slot")
      var row = slot ? slot.querySelector(".mail-list-item") : active.closest(".mail-list-item")
      var rect = active.getBoundingClientRect()
      var viewport = this.container.getBoundingClientRect()
      if (row && Number(row.dataset.position) > pos && rect.top < viewport.bottom && rect.bottom > viewport.top) {
        anchor = this.container.scrollTop - before.height
      }
    }
    this.invalidateOffsets()
    this.prevFirst = null
    this.prevLast = null
    if (anchor !== undefined) this.scrollToOffset(anchor + this.getHeight(pos))
    this.render()
    if (anchor !== undefined) this.container.scrollTop = anchor + this.getHeight(pos)
    this.animateLayoutShift(previousLayout, threadId)
  }

  // prefetchThreadSubItems starts fetching a thread's messages, or returns
  // the request already on its way. A touch on the toggle starts it, so the
  // messages are often in by the time the tap ends.
  prefetchThreadSubItems(emailId) {
    var started = this.threadFetches.get(emailId)
    if (started && Date.now() - started.at < 10000) return started.request
    var threadId = this.getThreadDataAttr(emailId)
    if (!threadId) return null
    var threadURL = this.searchScope ? this.withFilterParams("/mail/search/thread/" + encodeURIComponent(emailId) + "/subitems") : "/mail/thread/" + encodeURIComponent(threadId) + "/subitems"
    // Messages filed outside the list's folder are named: a search's folder
    // is the row's, under its location heading. A contact's mail is no folder.
    var here = ""
    if (this.searchScope) {
      var row = this.container.querySelector('[data-email-id="' + emailId + '"]')
      here = row ? row.dataset.folderId || "" : ""
    } else if (!(this.filters && this.filters.participant)) {
      here = this.folderID
    }
    if (here) threadURL += (threadURL.indexOf("?") === -1 ? "?" : "&") + "folder=" + encodeURIComponent(here)
    var request = this.fetchHTML(threadURL)
    request.catch(function () {})
    this.threadFetches.set(emailId, { at: Date.now(), request: request })
    return request
  }

  // threadPlaceholderCount is how many messages the thread shows, from its
  // count, kept to a screenful.
  threadPlaceholderCount(emailId) {
    var el = this.container.querySelector('[data-email-id="' + emailId + '"]')
    var count = el ? parseInt(el.dataset.threadCount, 10) : NaN
    if (isNaN(count) || count < 2) return 1
    return Math.min(count, 8)
  }

  threadPlaceholderHTML(count) {
    var row =
      '<div class="thread-sub-item" data-thread-placeholder aria-hidden="true"><a class="flex items-start gap-2.5 px-3 py-1.5" tabindex="-1">' +
      '<div data-mail-table-cell="account"><span class="block h-2.5 rounded bg-muted animate-pulse"></span></div>' +
      (this.viewMode === "table" ? '<div data-mail-table-cell="starred"></div><div data-mail-table-cell="flagColor"></div><div data-mail-table-cell="attachment"></div><div data-mail-table-cell="to"></div>' : "") +
      '<div data-mail-table-cell="thread"><span class="block size-5 rounded-full bg-muted animate-pulse mt-0.5"></span></div>' +
      '<div class="flex-1 min-w-0"><div class="flex items-center justify-between gap-2"><span class="h-3 w-28 rounded bg-muted animate-pulse" data-mail-table-cell="from"></span><span class="h-2.5 w-10 rounded bg-muted animate-pulse" data-mail-table-cell="date"></span></div>' +
      '<p class="mt-1.5 h-2.5 w-44 max-w-full rounded bg-muted animate-pulse" data-mail-table-cell="subject"></p></div>' +
      "</a></div>"
    var html = ""
    for (var i = 0; i < count; i++) html += row
    return html
  }

  getThreadDataAttr(emailId) {
    var el = this.container.querySelector('[data-email-id="' + emailId + '"]')
    if (el) return el.dataset.threadId
    var pos = this.indexById.get(emailId)
    if (pos === undefined) return null
    var item = this.cache.get(pos)
    if (!item) return null
    var tmp = document.createElement("div")
    tmp.innerHTML = this.rowHTML(item, this.viewMode)
    var node = tmp.firstElementChild
    return node ? node.dataset.threadId : null
  }

  async restoreFromUrl() {
    var params = new URLSearchParams(window.location.search)
    var selectedId = params.get("selected")

    if (!selectedId) {
      await this.prefetchSequential(0)
      this.render()
      return
    }

    this.selectedEmailId = selectedId
    var url =
      "/mail/folder/" +
      this.folderID +
      "/items?around=" +
      encodeURIComponent(selectedId) +
      "&limit=" +
      this.selectedFetchLimit() +
      "&selected=" +
      encodeURIComponent(selectedId) +
      "&view=" +
      encodeURIComponent(this.viewMode)
    var html = await this.fetchHTML(this.withFilterParams(url))
    this.ingestHTML(html)

    var anchorPos = this.indexById.get(selectedId)
    if (anchorPos !== undefined) {
      this.container.scrollTop = this.offsetAtPosition(anchorPos)
    }

    this.render()
  }
}

class VirtualContactsList {
  constructor(container, options) {
    this.container = container
    this.viewMode = options.viewMode || container.dataset.viewMode || "cards"
    this.contactCardLines = contactCardLineCount()
    this.itemHeight = listRemPx(contactRowRem(this.viewMode, this.contactCardLines))
    this.overscan = 10
    this.chunkSize = 100
    this.loadingSkeletonMinDuration = 180
    this.cache = new Map()
    this.indexById = new Map()
    this.loadedRanges = []
    this.totalCount = 0
    this.effectiveCount = 0
    this.hasMore = true
    this.selectedContactId = options.selectedContactId || null
    this.filters = this.readFiltersFromContainer()
    this.activeFetches = new Set()
    this.activeChunkFetches = new Set()
    this.loadingDirection = null
    this.pendingLoadEnd = null
    this.loadError = null
    this.frontierDown = -1
    this.frontierUp = 0
    this.spacerTop = null
    this.spacerBottom = null
    this.itemsContainer = null
    this.rowPool = []
    this.visibleRows = new Map()
    this.rowByIndex = new Map()
    this.poolSlack = 6
    this.prevFirst = null
    this.prevLast = null
    this.transitionOverlay = null
    // Rows of the other layout, by "<view mode>:<contact id>" (otherViewRowsMethods).
    this.otherViewRowSelector = ".mail-list-item[data-contact-id]"
    this.otherViewRows = new Map()
    this.otherViewGeneration = 0
    this.otherViewPending = []
    this.otherViewTimer = null
    this.container.style.overflowAnchor = "none"
    this.bindEvents()
  }

  bindEvents() {
    var self = this
    var rafId = null
    this.container.addEventListener("scroll", function () {
      self.lastScrollTop = self.container.scrollTop
      if (rafId) return
      rafId = requestAnimationFrame(function () {
        self.render()
        rafId = null
      })
    })
  }

  // Where the list is scrolled. Off the page, where it reads 0, it is where
  // it was last seen.
  viewTop() {
    return this.container.isConnected ? this.container.scrollTop : (this.lastScrollTop || 0)
  }

  // The request refreshInPlace makes: the rows around those in view.
  refreshURL() {
    var first = Math.max(0, Math.floor(this.viewTop() / this.itemHeight) - this.overscan)
    return this.itemsURL(first, this.chunkSize)
  }

  // Brings the rows around those in view up to date where the list is
  // scrolled, for live updates, with nothing moving. Rows anywhere else may
  // have shifted, so they are dropped and load again when scrolled to. Rows
  // fetched ahead for this same request (a list kept off screen) are applied
  // at once. Resolves to whether the selected contact's row changed.
  async refreshInPlace(options) {
    options = options || {}
    if (this.refreshInFlight) {
      this.refreshQueued = true
      return this.refreshInFlight
    }
    var self = this
    this.refreshInFlight = (async function () {
      var html = typeof options.html === "string" ? options.html : await self.fetchHTML(self.refreshURL())
      var selected = self.selectedContactId
      var selectedPos = selected ? self.indexById.get(selected) : undefined
      var before = selectedPos !== undefined && self.cache.get(selectedPos)
      var top = self.container.scrollTop
      self.dropOtherViewRows()
      self.resetRows()
      self.ingestHTML(html)
      // Scrolled back before the first draw, which would otherwise ask for
      // the rows at the top.
      if (self.itemsContainer) self.itemsContainer.style.height = self.totalHeight() + "px"
      self.container.scrollTop = top
      self.render()
      if (!before) return false
      var afterPos = self.indexById.get(selected)
      var after = afterPos !== undefined && self.cache.get(afterPos)
      return !after || after.html !== before.html
    })()
    try {
      return await this.refreshInFlight
    } finally {
      this.refreshInFlight = null
      if (this.refreshQueued) {
        this.refreshQueued = false
        this.refreshInPlace().catch(function () {})
      }
    }
  }

  readFiltersFromContainer() {
    return {
      query: this.container.dataset.query || "",
      source: this.container.dataset.source || "",
      storedIn: this.container.dataset.storedIn || "",
      saveTarget: this.container.dataset.saveTarget || "",
      activity: this.container.dataset.activity || "",
      trash: this.container.dataset.trash === "1",
      unresolved: this.container.dataset.unresolved === "1",
      sortBy: this.container.dataset.sortBy || "updated",
      sortOrder: this.container.dataset.sortOrder || "desc",
    }
  }

  hydrateFromDOM(options) {
    options = options || {}
    this.setViewMode(this.container.dataset.viewMode || this.viewMode, true)
    var totalCount = parseInt(this.container.dataset.totalCount)
    if (!isNaN(totalCount)) this.totalCount = totalCount
    this.ingestRows(this.container, true)
    var selected = this.container.querySelector(".envelope-active")
    if (selected) {
      var selectedRow = selected.closest("[data-contact-id]")
      if (selectedRow) this.selectedContactId = selectedRow.dataset.contactId
    }
    this.container.removeAttribute("data-hydrate-dropin")
    this.container.innerHTML = ""
    this.spacerTop = document.createElement("div")
    this.spacerBottom = document.createElement("div")
    this.itemsContainer = document.createElement("div")
    this.itemsContainer.style.position = "relative"
    this.itemsContainer.style.minWidth = "0"
    this.itemsContainer.style.overflowAnchor = "none"
    this.container.appendChild(this.spacerTop)
    this.container.appendChild(this.itemsContainer)
    this.container.appendChild(this.spacerBottom)
    this.renderTableHeader()
    this.render()
    if (options.animate !== false) this.fanInRows()
  }

  // Row sizes depend on the screen (phone rows use one shorter layout, and the root
  // text size differs), so they are worked out again when it crosses the breakpoint.
  refreshRowMetrics() {
    var anchor = Math.floor(this.container.scrollTop / Math.max(1, this.itemHeight))
    this.contactCardLines = contactCardLineCount()
    this.itemHeight = listRemPx(contactRowRem(this.viewMode, this.contactCardLines))
    if (this.itemsContainer) this.itemsContainer.style.height = this.totalHeight() + "px"
    this.container.scrollTop = anchor * this.itemHeight
    // The visible range may be unchanged; the rows still need placing at the new size.
    this.prevFirst = null
    this.prevLast = null
    this.render()
  }

  setViewMode(viewMode, keepRows) {
    this.viewMode = viewMode === "table" ? "table" : "cards"
    this.contactCardLines = contactCardLineCount()
    this.itemHeight = listRemPx(contactRowRem(this.viewMode, this.contactCardLines))
    this.container.dataset.viewMode = this.viewMode
    if (typeof window.applyContactCardLayoutSettings === "function") window.applyContactCardLayoutSettings(this.container)
    if (typeof window.applyContactTableColumnSettings === "function") window.applyContactTableColumnSettings(this.container)
    var shell = document.querySelector("[data-contact-list-shell]") || document.getElementById("mail-list")
    if (shell) shell.dataset.viewMode = this.viewMode
    this.renderTableHeader()
    if (!keepRows) this.resetRows()
    this.prevFirst = null
    this.prevLast = null
  }

  resetRows() {
    this.cache.clear()
    this.indexById.clear()
    this.loadedRanges = []
    this.effectiveCount = 0
    this.hasMore = true
    this.activeChunkFetches.clear()
    this.loadingDirection = null
    this.pendingLoadEnd = null
    this.loadError = null
    this.frontierDown = -1
    this.frontierUp = 0
    this.rowPool = []
    this.visibleRows.clear()
    this.rowByIndex.clear()
    this.prevFirst = null
    this.prevLast = null
    if (this.itemsContainer) this.itemsContainer.innerHTML = ""
    this.container.scrollTop = 0
  }

  renderTableHeader() {
    var existing = this.container.querySelector(".mail-list-table-header")
    if (existing) existing.remove()
    if (this.viewMode !== "table") return
    // The server draws the header with every column (ContactListTableHeader);
    // the list hides the ones the user leaves out.
    var template = document.querySelector("template[data-contact-table-header-template]")
    var header = template && template.content.firstElementChild ? template.content.firstElementChild.cloneNode(true) : null
    if (!header) return
    header.style.opacity = "0"
    header.style.transform = "translateY(-4px)"
    header.style.transition = "opacity 140ms ease-out, transform 140ms ease-out"
    this.container.insertBefore(header, this.spacerTop || this.container.firstChild)
    requestAnimationFrame(function () {
      header.style.opacity = "1"
      header.style.transform = "translateY(0)"
    })
  }

  render() {
    if (!this.itemsContainer) return
    if (this.effectiveCount === 0) {
      var stale = this.captureListTransition()
      this.spacerTop.style.height = "0px"
      this.spacerBottom.style.height = "0px"
      this.itemsContainer.style.height = "auto"
      this.itemsContainer.innerHTML = this.emptyHTML()
      this.animateExitingRows(stale ? stale.rows : null, new Set(), 180, "cubic-bezier(0.2, 0, 0, 1)", 14, 18)
      return
    }

    var scrollTop = this.container.scrollTop
    var clientHeight = this.container.clientHeight
    var first = Math.max(0, Math.floor((scrollTop - this.overscan * this.itemHeight) / this.itemHeight))
    var last = Math.min(this.effectiveCount - 1, Math.ceil((scrollTop + clientHeight + this.overscan * this.itemHeight) / this.itemHeight))
    if (first === this.prevFirst && last === this.prevLast) {
      this.maybeLoadAtEdges(first, last)
      return
    }
    this.prevFirst = first
    this.prevLast = last
    this.ensureRangeLoaded(first, last)
    this.maybeLoadAtEdges(first, last)
    this.spacerTop.style.height = "0px"
    this.spacerBottom.style.height = "0px"
    this.itemsContainer.style.height = this.totalHeight() + "px"
    this.renderPooled(first, last)
    this.syncSelectionClasses(this.itemsContainer)
    if (typeof htmx !== "undefined") htmx.process(this.itemsContainer)
  }

  totalHeight() {
    return this.effectiveCount * this.itemHeight
  }

  emptyHTML() {
    return '<div class="flex flex-col items-center justify-center py-20 px-4 text-center">' +
      '<div class="empty-icon-box size-16 rounded-2xl bg-muted/50 flex items-center justify-center mb-4 raised">' +
      '<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" class="size-7 text-muted-foreground/40"><path d="M15 18a3 3 0 1 0-6 0"></path><circle cx="12" cy="10" r="2"></circle><rect width="18" height="18" x="3" y="4" rx="2"></rect><path d="M8 2v4"></path><path d="M16 2v4"></path></svg>' +
      '</div><h3 class="font-semibold text-sm mb-1">' + goferT("js.contacts.empty.title") + '</h3>' +
      '<p class="text-xs text-muted-foreground">' + goferT("js.contacts.empty.detail") + '</p></div>'
  }

  ensureRowPool() {
    var needed = Math.ceil(this.container.clientHeight / this.itemHeight) + this.overscan * 2 + this.poolSlack
    while (this.rowPool.length < needed) {
      var shell = document.createElement("div")
      shell.style.position = "absolute"
      shell.style.left = "0"
      shell.style.right = "0"
      // No will-change: a row on its own compositor layer loses subpixel text
      // smoothing in Chrome, and bold or colored text looked blurry.
      shell.hidden = true
      this.itemsContainer.appendChild(shell)
      this.rowPool.push(shell)
    }
  }

  acquireRow(index) {
    if (this.rowByIndex.has(index)) return this.rowByIndex.get(index)
    for (var i = 0; i < this.rowPool.length; i++) {
      var row = this.rowPool[i]
      if (!this.visibleRows.has(row)) {
        this.visibleRows.set(row, index)
        this.rowByIndex.set(index, row)
        return row
      }
    }
    return null
  }

  releaseRow(row) {
    var idx = this.visibleRows.get(row)
    if (idx !== undefined) this.rowByIndex.delete(idx)
    this.visibleRows.delete(row)
    row.hidden = true
  }

  renderPooled(first, last) {
    this.ensureRowPool()
    var entries = Array.from(this.visibleRows.entries())
    for (var i = 0; i < entries.length; i++) {
      var idx = entries[i][1]
      if (idx < first || idx > last) this.releaseRow(entries[i][0])
    }
    for (var pos = first; pos <= last; pos++) {
      var row = this.rowByIndex.has(pos) ? this.rowByIndex.get(pos) : this.acquireRow(pos)
      if (!row) continue
      this.stampRow(row, pos)
    }
  }

  stampRow(shell, index) {
    var item = this.cache.get(index)
    shell.hidden = false
    shell.style.transform = "translateY(" + (index * this.itemHeight) + "px)"
    shell.style.height = this.itemHeight + "px"
    if (!item) {
      shell.innerHTML = this.createSkeleton(index)
      // The card skeleton is laid out as the cards are.
      if (this.viewMode !== "table" && typeof window.applyContactCardLayoutSettings === "function") window.applyContactCardLayoutSettings(shell)
      return
    }
    shell.innerHTML = item.html
    if (this.viewMode !== "table" && typeof window.applyContactCardLayoutSettings === "function") window.applyContactCardLayoutSettings(shell)
    if (typeof htmx !== "undefined" && htmx.process) htmx.process(shell)
    // Rows are redrawn from cached HTML; app.js marks the selected ones again.
    if (typeof window.markContactRowsSelected === "function") window.markContactRowsSelected(shell)
    var anchor = shell.querySelector("a")
    if (!anchor) return
    if (item.id === this.selectedContactId) {
      anchor.classList.remove("envelope")
      anchor.classList.add("envelope-active")
      anchor.dataset.active = "true"
    } else {
      anchor.classList.remove("envelope-active")
      anchor.classList.add("envelope")
      anchor.dataset.active = "false"
    }
  }

  createSkeleton(index) {
    if (this.viewMode === "table") {
      var ids = window.GoferListLayouts ? window.GoferListLayouts.contacts.table.ids : ["name"]
      var cells = ids.map(function (id) {
        return '<div data-mail-table-cell="' + id + '"><div class="h-3 ' + (id === "messages" ? "ml-auto w-8" : "w-3/4") + ' rounded bg-muted animate-pulse"></div></div>'
      }).join("")
      return '<div class="mail-list-skeleton mail-list-table-skeleton"><div class="mail-list-table-grid grid items-center gap-3 w-full px-3 py-1.5">' + cells + '</div></div>'
    }
    return contactCardSkeletonHTML(index || 0)
  }

  async ensureRangeLoaded(first, last) {
    if (first > last) return
    if (this.activeChunkFetches.size > 0) return
    var gaps = this.findGaps(first, last)
    for (var i = 0; i < gaps.length; i++) {
      try {
        await this.fetchRange(gaps[i].start, gaps[i].end)
      } catch (_) {}
    }
  }

  maybeLoadAtEdges(first, last) {
    if (this.activeChunkFetches.size > 0) return
    if (this.effectiveCount >= this.totalCount) return

    var viewportBottom = this.container.scrollTop + this.container.clientHeight
    if (this.frontierDown < this.totalCount - 1 && viewportBottom >= this.totalHeight() - 1) {
      this.loadChunk(Math.floor((this.frontierDown + 1) / this.chunkSize), "down")
      return
    }
    if (this.frontierUp > 0 && this.container.scrollTop <= 1) {
      this.loadChunk(Math.floor((this.frontierUp - 1) / this.chunkSize), "up")
    }
  }

  async loadChunk(chunkIndex, direction) {
    var start = direction === "down" ? this.frontierDown + 1 : chunkIndex * this.chunkSize
    if (chunkIndex < 0 || start >= this.totalCount) return
    var end = Math.min(this.totalCount - 1, start + this.chunkSize - 1)
    var chunkKey = "chunk-" + chunkIndex + "-" + this.viewMode
    if (this.activeChunkFetches.has(chunkKey)) return
    if (this.findGaps(start, end).length === 0) return
    this.activeChunkFetches.add(chunkKey)
    this.loadingDirection = direction
    this.pendingLoadEnd = direction === "down" ? start : null
    this.loadError = null
    var revealStartedAt = this.now()
    var revealPendingDownRow = direction === "down"
    this.updateEffectiveCount()
    if (revealPendingDownRow) this.container.scrollTop = this.container.scrollTop + this.itemHeight
    this.prevFirst = null
    this.prevLast = null
    this.render()
    this.pinPendingSkeleton(direction)
    var skeletonRevealed = this.waitForSkeletonReveal(revealStartedAt, direction)
    try {
      var html = await this.fetchHTML(this.itemsURL(start, end - start + 1))
      await skeletonRevealed
      this.ingestHTML(html)
      this.prevFirst = null
      this.prevLast = null
      this.render()
      this.frontierDown = Math.max(this.frontierDown, end)
      this.frontierUp = Math.min(this.frontierUp, start)
    } catch (_) {
      await skeletonRevealed
      this.loadError = goferT("js.contacts.list.load_failed")
    } finally {
      this.loadingDirection = null
      this.pendingLoadEnd = null
      this.activeChunkFetches.delete(chunkKey)
      this.updateEffectiveCount()
    }
  }

  now() {
    return typeof performance !== "undefined" && performance.now ? performance.now() : Date.now()
  }

  waitForSkeletonReveal(startedAt, direction) {
    var self = this
    return new Promise(function (resolve) {
      var afterPaint = function () {
        self.pinPendingSkeleton(direction)
        var elapsed = self.now() - startedAt
        var remaining = self.loadingSkeletonMinDuration - elapsed
        if (remaining > 0) {
          setTimeout(function () {
            self.pinPendingSkeleton(direction)
            resolve()
          }, remaining)
        } else resolve()
      }
      self.pinPendingSkeleton(direction)
      if (typeof requestAnimationFrame !== "function") {
        setTimeout(afterPaint, 16)
        return
      }
      requestAnimationFrame(function () {
        self.pinPendingSkeleton(direction)
        requestAnimationFrame(afterPaint)
      })
    })
  }

  pinPendingSkeleton(direction) {
    if (!this.container) return
    if (direction === "up") {
      this.container.scrollTop = 0
      return
    }
    if (direction === "down") {
      var maxScroll = Math.max(0, this.container.scrollHeight - this.container.clientHeight)
      if (this.container.scrollTop < maxScroll) this.container.scrollTop = maxScroll
    }
  }

  findGaps(first, last) {
    var gaps = []
    var pos = first
    var sorted = this.loadedRanges.slice().sort(function (a, b) { return a.start - b.start })
    for (var i = 0; i < sorted.length; i++) {
      var range = sorted[i]
      if (range.end < pos) continue
      if (range.start > last) break
      if (range.start > pos) gaps.push({ start: pos, end: Math.min(range.start - 1, last) })
      pos = Math.max(pos, range.end + 1)
    }
    if (pos <= last) gaps.push({ start: pos, end: last })
    return gaps
  }

  async fetchRange(start, end) {
    var key = start + "-" + end + "-" + this.viewMode
    if (this.activeFetches.has(key)) return
    this.activeFetches.add(key)
    var url = this.itemsURL(start, end - start + 1)
    try {
      var html = await this.fetchHTML(url)
      this.ingestHTML(html)
      this.prevFirst = null
      this.prevLast = null
      this.render()
    } finally {
      this.activeFetches.delete(key)
    }
  }

  fetchHTML(url) {
    return fetch(url, { headers: { Accept: "text/html" } }).then(function (res) {
      if (!res.ok) throw new Error("Fetch failed: " + res.status)
      return res.text()
    })
  }

  itemsURL(start, limit) {
    return this.itemsURLFor(this.viewMode, this.filters, start, limit)
  }

  itemsURLFor(viewMode, filters, start, limit) {
    var params = new URLSearchParams()
    params.set("start", String(Math.max(0, start || 0)))
    params.set("limit", String(Math.max(1, limit || this.chunkSize)))
    params.set("view", viewMode === "table" ? "table" : "cards")
    if (this.selectedContactId) params.set("selected", this.selectedContactId)
    filters = filters || this.filters
    if (filters.query) params.set("q", filters.query)
    if (filters.source) params.set("source", filters.source)
    if (filters.storedIn) params.set("stored_in", filters.storedIn)
    if (filters.saveTarget) params.set("save_target", filters.saveTarget)
    if (filters.activity) params.set("activity", filters.activity)
    if (filters.trash) params.set("trash", "1")
    if (filters.unresolved) params.set("unresolved", "1")
    params.set("sort_by", filters.sortBy || "updated")
    params.set("sort_order", filters.sortOrder || "desc")
    return "/contacts/items?" + params.toString()
  }

  ingestHTML(html) {
    var template = document.createElement("template")
    template.innerHTML = html
    var wrapper = template.content.firstElementChild
    if (!wrapper) return
    var total = parseInt(wrapper.dataset.totalCount)
    if (!isNaN(total)) this.totalCount = total
    if (wrapper.dataset.hasMore !== undefined) this.hasMore = wrapper.dataset.hasMore === "true"
    this.ingestRows(wrapper, false)
    this.updateHeader()
  }

  ingestRows(root, fromDOM) {
    var items = root.querySelectorAll(".mail-list-item[data-contact-id]")
    for (var i = 0; i < items.length; i++) {
      var el = items[i]
      var pos = parseInt(el.dataset.position)
      var id = el.dataset.contactId
      if (isNaN(pos) || !id) continue
      this.cache.set(pos, { id: id, html: el.outerHTML })
      this.indexById.set(id, pos)
    }
    var start = parseInt(root.dataset.windowStart)
    var end = parseInt(root.dataset.windowEnd)
    if (fromDOM && this.cache.size > 0 && (isNaN(start) || isNaN(end))) {
      var positions = Array.from(this.cache.keys())
      start = Math.min.apply(null, positions)
      end = Math.max.apply(null, positions)
    }
    if (!isNaN(start) && !isNaN(end) && end >= start) {
      this.addLoadedRange(start, end)
      if (!root.hasAttribute("data-local-view-switch")) this.queueOtherViewRows(start, end)
    }
    this.updateFrontiers()
    this.updateEffectiveCount()
  }

  updateFrontiers() {
    if (this.loadedRanges.length === 0) {
      this.frontierUp = 0
      this.frontierDown = -1
      return
    }
    this.frontierUp = this.loadedRanges[0].start
    this.frontierDown = this.loadedRanges[this.loadedRanges.length - 1].end
  }

  getLoadedMax() {
    if (this.loadedRanges.length === 0) return -1
    return this.loadedRanges[this.loadedRanges.length - 1].end
  }

  updateEffectiveCount() {
    var maxLoaded = this.getLoadedMax()
    if (maxLoaded < 0) {
      this.effectiveCount = 0
      return
    }
    var next = Math.min(this.totalCount, maxLoaded + 1)
    if (this.loadingDirection === "down" && this.pendingLoadEnd !== null) {
      next = Math.min(this.totalCount, Math.max(next, this.pendingLoadEnd + 1))
    }
    this.effectiveCount = next
  }

  addLoadedRange(start, end) {
    this.loadedRanges.push({ start: start, end: end })
    this.loadedRanges.sort(function (a, b) { return a.start - b.start })
    var merged = []
    for (var i = 0; i < this.loadedRanges.length; i++) {
      var current = this.loadedRanges[i]
      var last = merged[merged.length - 1]
      if (last && current.start <= last.end + 1) last.end = Math.max(last.end, current.end)
      else merged.push({ start: current.start, end: current.end })
    }
    this.loadedRanges = merged
  }

  syncSelectionClasses(root) {
    if (!root) return
    var active = root.querySelectorAll(".envelope-active")
    for (var i = 0; i < active.length; i++) {
      active[i].classList.remove("envelope-active")
      active[i].classList.add("envelope")
      active[i].dataset.active = "false"
    }
    if (!this.selectedContactId) return
    var main = root.querySelector('[data-contact-id="' + this.cssEscape(this.selectedContactId) + '"] > a')
    if (main) {
      main.classList.remove("envelope")
      main.classList.add("envelope-active")
      main.dataset.active = "true"
    }
  }

  cssEscape(value) {
    if (window.CSS && CSS.escape) return CSS.escape(value)
    return String(value).replace(/"/g, '\\"')
  }

  otherViewRowId(el) {
    return el.dataset.contactId
  }

  otherViewURL(viewMode, start, limit) {
    return this.itemsURLFor(viewMode, this.filters, start, limit)
  }

  otherViewEnabled() {
    return true
  }

  otherViewReplyAttrs() {
    return ""
  }

  onContactSelected(contactId) {
    this.selectedContactId = contactId
    this.syncSelectionClasses(this.itemsContainer)
    this.pushUrl()
  }

  async switchViewMode(viewMode, options) {
    viewMode = viewMode === "table" ? "table" : "cards"
    if (viewMode === this.viewMode) return
    var quiet = !!(options && options.quiet)
    var items = this.itemsContainer
    // A quiet switch (the window crossed the phone breakpoint) hides the old layout at
    // once and fades the new rows in, without the row transition.
    if (quiet && items) {
      items.style.transition = "none"
      items.style.opacity = "0"
    }
    var transition = quiet ? null : this.captureListTransition()
    var oldItemHeight = this.itemHeight
    var anchorIndex = Math.max(0, Math.floor(this.container.scrollTop / Math.max(1, oldItemHeight)))
    var anchorOffset = Math.max(0, this.container.scrollTop - anchorIndex * oldItemHeight)
    var anchorRatio = oldItemHeight > 0 ? Math.min(1, anchorOffset / oldItemHeight) : 0
    var rangeStart = Math.max(0, anchorIndex - this.overscan)
    var rangeEnd = Math.min(this.totalCount - 1, rangeStart + this.chunkSize - 1)
    // With the rows on screen fetched in this layout already, the switch is
    // made here, and the server is asked afterwards only to catch rows that
    // changed meanwhile. A quiet switch asks the server, as the mail list does.
    var firstShown = anchorIndex
    var lastShown = Math.min(this.totalCount - 1, Math.floor((this.container.scrollTop + this.container.clientHeight) / Math.max(1, oldItemHeight)))
    var local = !quiet && lastShown >= firstShown ? this.otherViewReply(viewMode, firstShown, lastShown, rangeStart, rangeEnd) : null
    if (local && local.length) {
      this.setViewMode(viewMode, false)
      for (var r = 0; r < local.length; r++) this.ingestHTML(local[r])
      this.container.scrollTop = anchorIndex * this.itemHeight + Math.round(anchorRatio * this.itemHeight)
      this.render()
      this.animateListTransition(transition, { enterFrom: -8, exitTo: 14, animateHeight: true })
      this.updateURLForState()
      var list = this
      this.fetchHTML(this.itemsURLFor(viewMode, this.filters, rangeStart, rangeEnd - rangeStart + 1)).then(function (html) {
        if (list.viewMode !== viewMode) return
        list.ingestHTML(html)
        list.prevFirst = null
        list.prevLast = null
        list.render()
      }).catch(function () {})
      return
    }
    try {
      var html = await this.fetchHTML(this.itemsURLFor(viewMode, this.filters, rangeStart, rangeEnd - rangeStart + 1))
      this.setViewMode(viewMode, false)
      this.ingestHTML(html)
      this.container.scrollTop = anchorIndex * this.itemHeight + Math.round(anchorRatio * this.itemHeight)
      this.render()
      if (!quiet) this.animateListTransition(transition, { enterFrom: -8, exitTo: 14, animateHeight: true })
      this.updateURLForState()
    } finally {
      items = this.itemsContainer
      if (quiet && items) {
        void items.offsetWidth
        items.style.transition = "opacity 140ms ease-out"
        items.style.opacity = ""
      }
    }
  }

  async applyFilters(filters) {
    var nextFilters = {
      query: (filters.query || "").trim(),
      source: (filters.source || "").trim(),
      storedIn: (filters.storedIn || "").trim(),
      saveTarget: (filters.saveTarget || "").trim(),
      activity: (filters.activity || "").trim(),
      trash: !!filters.trash,
      unresolved: !!filters.unresolved,
      sortBy: (filters.sortBy || "updated").trim(),
      sortOrder: (filters.sortOrder || "desc").trim(),
    }
    var transition = this.captureListTransition()
    var previousSelected = this.selectedContactId
    var html = await this.fetchHTML(this.itemsURLFor(this.viewMode, nextFilters, 0, this.chunkSize))
    this.filters = nextFilters
    this.dropOtherViewRows()
    this.resetRows()
    this.ingestHTML(html)
    if (previousSelected && this.indexById.has(previousSelected)) this.selectedContactId = previousSelected
    else this.selectedContactId = null
    this.render()
    this.animateListTransition(transition, { enterFrom: -8, exitTo: 14 })
    this.updateURLForState()
    this.updateFilteredSelection(previousSelected)
  }

  updateFilteredSelection(previousSelected) {
    if (this.selectedContactId && this.selectedContactId !== previousSelected && typeof htmx !== "undefined") {
      htmx.ajax("GET", "/contacts?partial=detail&contact=" + encodeURIComponent(this.selectedContactId), "#contacts-detail")
      return
    }
    if (!this.selectedContactId) this.showEmptyDetail()
  }

  // The detail pane's "Select a contact" screen, for when none is open.
  showEmptyDetail() {
    var detail = document.getElementById("contacts-detail")
    // Already showing it: drawing it again would replay its fade-in.
    if (detail && (detail.hasAttribute("data-mail-view-empty") || detail.querySelector("[data-mail-view-empty]"))) return
    if (detail) detail.innerHTML = '<div class="flex flex-col items-center justify-center h-full text-center" data-mail-view-empty><div class="space-y-4 animate-fade-in"><div class="size-20 rounded-2xl bg-card flex items-center justify-center mx-auto raised"><svg class="size-9 text-muted-foreground/30" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M15 18a3 3 0 1 0-6 0"></path><circle cx="12" cy="10" r="2"></circle><rect width="18" height="18" x="3" y="4" rx="2"></rect><path d="M8 2v4"></path><path d="M16 2v4"></path></svg></div><div><h3 class="font-semibold mb-1">' + goferT("js.contacts.none_open.title") + '</h3><p class="text-sm text-muted-foreground">' + goferT("js.contacts.none_open.detail") + '</p></div></div></div>'
  }

  // updateHeader shows the count once it is known; until then the header
  // keeps its loading pill.
  updateHeader() {
    var countEl = document.getElementById("contacts-count")
    if (!countEl || !(this.totalCount >= 0)) return
    countEl.classList.remove("animate-pulse")
    countEl.textContent = String(this.totalCount)
  }

  updateURLForState() {
    var params = new URLSearchParams()
    if (this.filters.query) params.set("q", this.filters.query)
    if (this.filters.source) params.set("source", this.filters.source)
    if (this.filters.storedIn) params.set("stored_in", this.filters.storedIn)
    if (this.filters.saveTarget) params.set("save_target", this.filters.saveTarget)
    if (this.filters.activity) params.set("activity", this.filters.activity)
    if (this.filters.trash) params.set("trash", "1")
    if (this.filters.unresolved) params.set("unresolved", "1")
    params.set("sort_by", this.filters.sortBy || "updated")
    params.set("sort_order", this.filters.sortOrder || "desc")
    if (this.viewMode !== "cards") params.set("view", this.viewMode)
    if (this.selectedContactId) params.set("contact", this.selectedContactId)
    var url = "/contacts" + (params.toString() ? "?" + params.toString() : "")
    history.replaceState({ contacts: true, contact: this.selectedContactId || null }, "", url)
  }

  pushUrl() {
    this.updateURLForState()
  }

  captureListTransition() {
    if (this.prefersReducedMotion() || !this.itemsContainer) return null
    var rows = new Map()
    for (var i = 0; i < this.itemsContainer.children.length; i++) {
      var node = this.itemsContainer.children[i]
      // Pooled shells aren't on screen (see VirtualMailList.captureRenderedLayout).
      if (node.hidden) continue
      var row = node.classList.contains("mail-list-item") ? node : node.querySelector(".mail-list-item")
      if (!row || !row.dataset.contactId) continue
      var anchor = row.querySelector("a")
      var visualRect = anchor ? anchor.getBoundingClientRect() : node.getBoundingClientRect()
      var shellRect = node.getBoundingClientRect()
      rows.set(row.dataset.contactId, {
        rect: shellRect,
        visualTopOffset: visualRect.top - shellRect.top,
        html: row.outerHTML,
        text: this.captureContactTextMetrics(row),
      })
    }
    // Where the list was, so rows can be compared with where they were in it
    // even when the list itself has moved since, as it does while the filter
    // pills open above it.
    var view = this.container.getBoundingClientRect()
    return { rows: rows, viewTop: view.top, viewLeft: view.left }
  }

  captureContactTextMetrics(row) {
    var metrics = {}
    var fields = [
      { key: "name", selector: "[data-contact-name]" },
      { key: "email", selector: "[data-contact-email]" },
    ]
    for (var i = 0; i < fields.length; i++) {
      var el = row.querySelector(fields[i].selector)
      if (!el) continue
      var style = window.getComputedStyle(el)
      metrics[fields[i].key] = {
        fontSize: style.fontSize,
        lineHeight: style.lineHeight,
      }
    }
    return metrics
  }

  animateContactTextResize(node, oldMetrics, duration, ease) {
    if (!oldMetrics) return
    var fields = [
      { key: "name", selector: "[data-contact-name]" },
      { key: "email", selector: "[data-contact-email]" },
    ]
    for (var i = 0; i < fields.length; i++) {
      var old = oldMetrics[fields[i].key]
      if (!old) continue
      var el = node.querySelector(fields[i].selector)
      if (!el) continue
      var next = window.getComputedStyle(el)
      if (old.fontSize === next.fontSize && old.lineHeight === next.lineHeight) continue
      el.style.transition = "none"
      el.style.fontSize = old.fontSize
      el.style.lineHeight = old.lineHeight
      el.offsetHeight
      el.style.transition = "font-size " + duration + "ms " + ease + ", line-height " + duration + "ms " + ease
      el.style.fontSize = next.fontSize
      el.style.lineHeight = next.lineHeight
      this.cleanupTextTransition(el, duration)
    }
  }

  cleanupTextTransition(el, duration) {
    setTimeout(function () {
      el.style.transition = ""
      el.style.fontSize = ""
      el.style.lineHeight = ""
    }, duration + 40)
  }

  prefersReducedMotion() {
    return window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches
  }

  ensureTransitionOverlay() {
    var existing = this.container.querySelector("[data-contact-list-transition-overlay]")
    if (existing) existing.remove()
    var overlay = document.createElement("div")
    overlay.setAttribute("data-contact-list-transition-overlay", "")
    overlay.style.position = "absolute"
    overlay.style.left = "0"
    overlay.style.top = "0"
    overlay.style.right = "0"
    overlay.style.pointerEvents = "none"
    overlay.style.zIndex = "30"
    overlay.style.overflow = "visible"
    if (window.getComputedStyle(this.container).position === "static") this.container.style.position = "relative"
    this.container.appendChild(overlay)
    return overlay
  }

  animateListTransition(snapshot, options) {
    if (!snapshot || !snapshot.rows || this.prefersReducedMotion()) return
    options = options || {}
    var duration = options.duration || 190
    var ease = "cubic-bezier(0.2, 0, 0, 1)"
    var before = snapshot.rows
    var afterIds = new Set()
    var entering = []
    var viewNow = this.container.getBoundingClientRect()
    var shiftY = viewNow.top - (snapshot.viewTop !== undefined ? snapshot.viewTop : viewNow.top)
    var shiftX = viewNow.left - (snapshot.viewLeft !== undefined ? snapshot.viewLeft : viewNow.left)
    for (var i = 0; i < this.itemsContainer.children.length; i++) {
      var node = this.itemsContainer.children[i]
      // A pooled shell's row has left the screen, so it leaves like one.
      if (node.hidden) continue
      var row = node.classList.contains("mail-list-item") ? node : node.querySelector(".mail-list-item")
      if (!row || !row.dataset.contactId) continue
      var id = row.dataset.contactId
      afterIds.add(id)
      var old = before.get(id)
      if (old) {
        var next = node.getBoundingClientRect()
        var nextAnchor = node.querySelector(".mail-list-item > a")
        var nextVisualRect = nextAnchor ? nextAnchor.getBoundingClientRect() : next
        var nextVisualTopOffset = nextVisualRect.top - next.top
        var dx = old.rect.left + shiftX - next.left
        var dy = (old.rect.top + shiftY + (old.visualTopOffset || 0)) - (next.top + nextVisualTopOffset)
        var finalHeight = node.style.height || (next.height + "px")
        var heightChanged = options.animateHeight && Math.abs(old.rect.height - next.height) > 0.5
        var animated = false
        if (Math.abs(dx) > 0.5 || Math.abs(dy) > 0.5 || heightChanged) {
          var base = node.style.transform || ""
          node.style.transition = "none"
          node.style.transform = base + " translate(" + dx + "px," + dy + "px)"
          if (heightChanged) {
            node.style.height = old.rect.height + "px"
            node.style.overflow = "hidden"
          }
          node.offsetHeight
          node.style.transition = "transform " + duration + "ms " + ease + (heightChanged ? ", height " + duration + "ms " + ease : "")
          node.style.transform = base
          if (heightChanged) node.style.height = finalHeight
          this.cleanupTransition(node, duration)
          animated = true
        }
        if (options.animateText) this.animateContactTextResize(node, old.text, duration, ease)
        if (!animated && options.enterExisting) entering.push(node)
      } else {
        entering.push(node)
      }
    }
    // The rows staying slide to their places, while the ones leaving fan out
    // and the new ones fan in, together; the leaving ones get a short head
    // start, as in the mail list.
    var leaving = this.fanOutLeavingRows(before, afterIds, snapshot)
    this.fanInRows(entering, leaving > 0 ? 60 : 0)
  }

  // onScreenRows are the rendered rows the reader can see, top to bottom.
  onScreenRows() {
    if (!this.itemsContainer) return []
    var view = this.container.getBoundingClientRect()
    var rows = []
    for (var i = 0; i < this.itemsContainer.children.length; i++) {
      var node = this.itemsContainer.children[i]
      var row = node.classList.contains("mail-list-item") ? node : node.querySelector(".mail-list-item")
      if (!row || !row.dataset.contactId) continue
      var rect = node.getBoundingClientRect()
      if (rect.bottom > view.top && rect.top < view.bottom) rows.push({ node: node, top: rect.top })
    }
    rows.sort(function (a, b) { return a.top - b.top })
    return rows.map(function (row) { return row.node })
  }

  // fanInRows is the mail list's fan-in: each card fades in first and then
  // drops into place from above, staggered top to bottom. The rows stay hidden
  // until the list has been drawn once, so the first cards aren't done before
  // anyone sees them.
  fanInRows(rows, delay) {
    delay = delay || 0
    var nodes = this.prefersReducedMotion() ? [] : this.onScreenRows()
    if (rows) nodes = nodes.filter(function (node) { return rows.indexOf(node) !== -1 })
    for (var i = 0; i < nodes.length; i++) nodes[i].style.opacity = "0"
    if (nodes.length === 0) return
    requestAnimationFrame(function () {
      requestAnimationFrame(function () {
        fanInElements(nodes, delay)
      })
    })
  }

  // fanOutLeavingRows fans out the rows a list change removed, from where
  // they were, top to bottom, and returns how many it shows leaving. They
  // are copies, drawn under the list so the rows arriving in their place land
  // on top of them.
  fanOutLeavingRows(before, afterIds, origin) {
    var view = this.container.getBoundingClientRect()
    // The rows were measured against where the list was then.
    var shiftY = origin ? view.top - origin.viewTop : 0
    var shiftX = origin ? view.left - origin.viewLeft : 0
    var leaving = []
    before.forEach(function (item, id) {
      if (afterIds.has(id)) return
      if (item.rect.bottom + shiftY > view.top && item.rect.top + shiftY < view.bottom) leaving.push(item)
    })
    if (leaving.length === 0 || this.prefersReducedMotion()) return 0
    leaving.sort(function (a, b) { return a.rect.top - b.rect.top })
    var overlay = this.ensureTransitionOverlay()
    overlay.style.zIndex = "0"
    this.itemsContainer.style.zIndex = "1"
    var itemsContainer = this.itemsContainer
    var scrollLeft = this.container.scrollLeft
    var scrollTop = this.container.scrollTop
    var last = null
    for (var i = 0; i < leaving.length; i++) {
      var item = leaving[i]
      var clone = document.createElement("div")
      clone.innerHTML = item.html
      clone.style.position = "absolute"
      clone.style.left = (item.rect.left + shiftX - view.left + scrollLeft) + "px"
      clone.style.top = (item.rect.top + shiftY - view.top + scrollTop) + "px"
      clone.style.width = item.rect.width + "px"
      clone.style.height = item.rect.height + "px"
      overlay.appendChild(clone)
      if (typeof clone.animate !== "function") continue
      last = fanOutElement(clone, i)
    }
    var done = function () {
      if (overlay.parentNode) overlay.remove()
      itemsContainer.style.zIndex = ""
    }
    if (last) last.finished.then(done, done)
    else done()
    return leaving.length
  }

  animateRenderedRows(options) {
    if (this.prefersReducedMotion() || !this.itemsContainer) return
    options = options || {}
    var nodes = []
    for (var i = 0; i < this.itemsContainer.children.length; i++) {
      var node = this.itemsContainer.children[i]
      var row = node.classList.contains("mail-list-item") ? node : node.querySelector(".mail-list-item")
      if (row && row.dataset.contactId) nodes.push(node)
    }
    if (nodes.length === 0) return
    var duration = options.duration || 190
    var ease = "cubic-bezier(0.2, 0, 0, 1)"
    var stagger = options.enterStagger !== undefined ? options.enterStagger : (nodes.length > 3 ? 12 : 0)
    this.animateEnteringRows(nodes, duration, ease, options.enterFrom || -8, options.enterDelay || 0, stagger)
  }

  animateEnteringRows(nodes, duration, ease, offsetY, delay, stagger) {
    slideRowsInWholePixels(nodes, duration, offsetY, delay || 0, stagger || 0)
  }

  animateExitingRows(before, afterIds, duration, ease, offsetY, stagger) {
    if (!before || before.size === 0) return
    stagger = stagger || 0
    var overlay = null
    var containerRect = this.container.getBoundingClientRect()
    var exitIndex = 0
    // All the leaving rows' copies are placed before the page is laid out
    // once, rather than once per copy, and then fade out together.
    var clones = []
    var scrollLeft = this.container.scrollLeft
    var scrollTop = this.container.scrollTop
    before.forEach(function (item, id) {
      if (afterIds.has(id)) return
      if (!overlay) overlay = this.ensureTransitionOverlay()
      var delay = Math.min(140, exitIndex * stagger)
      exitIndex++
      var clone = document.createElement("div")
      clone.innerHTML = item.html
      clone.style.position = "absolute"
      clone.style.left = (item.rect.left - containerRect.left + scrollLeft) + "px"
      clone.style.top = (item.rect.top - containerRect.top + scrollTop) + "px"
      clone.style.width = item.rect.width + "px"
      clone.style.height = item.rect.height + "px"
      clone.style.transition = "transform " + duration + "ms " + ease + " " + delay + "ms, opacity " + duration + "ms ease-out " + delay + "ms"
      clone.style.willChange = "transform, opacity"
      overlay.appendChild(clone)
      clones.push(clone)
      setTimeout(function () { clone.remove() }, duration + delay + 40)
    }, this)
    if (overlay) overlay.offsetHeight
    for (var c = 0; c < clones.length; c++) {
      clones[c].style.opacity = "0"
      clones[c].style.transform = "translateY(" + offsetY + "px)"
    }
    if (overlay) setTimeout(function () { if (overlay.parentNode) overlay.remove() }, duration + Math.min(140, Math.max(0, exitIndex - 1) * stagger) + 80)
  }

  cleanupTransition(node, duration) {
    setTimeout(function () {
      node.style.transition = ""
      node.style.opacity = ""
      node.style.willChange = ""
      node.style.overflow = ""
    }, duration + 40)
  }
}

// contactCardSkeletonHTML is a contact card while it loads, as ContactListCard
// in contacts.templ draws it: every field in its default zone, so the card
// layout moves and hides them as it does a card's. index varies the widths
// and which optional fields show, row to row.
function contactCardSkeletonHTML(index) {
  var bar = function (field, width, height, extra) {
    return '<span data-mail-card-field="' + field + '" class="block ' + (height || "h-3") + ' rounded bg-muted animate-pulse' + (extra ? " " + extra : "") + '" style="width:' + width + '"></span>'
  }
  var i = index % 4
  var nameWidths = ["7rem", "9rem", "5.5rem", "8rem"]
  var emailWidths = ["10rem", "8rem", "11rem", "7rem"]
  return '<div class="mail-list-item" aria-hidden="true"><div class="contact-list-item contact-card mail-list-card h-full px-3.5 rounded-lg envelope" data-contact-card-layout-scope data-contact-card-skeleton>' +
    '<div class="mail-list-card-zone mail-list-card-zone-rail-top" data-mail-card-zone="railTop"><span data-mail-card-field="avatar" class="size-8 rounded-full bg-muted animate-pulse"></span></div>' +
    '<div class="contact-card-line" data-contact-card-line="1">' +
      '<div class="mail-list-card-zone mail-list-card-zone-header" data-mail-card-zone="header">' + bar("name", nameWidths[i], "h-3.5") +
        (i % 2 === 0 ? bar("organization", "4.5rem") : "") + (i === 1 ? bar("title", "3.5rem") : "") + '</div>' +
      '<div class="mail-list-card-zone mail-list-card-zone-header-end" data-mail-card-zone="headerEnd"></div>' +
      '<div class="mail-list-card-zone mail-list-card-zone-meta" data-mail-card-zone="meta">' + (i % 3 === 0 ? bar("messages", "1.5rem") : "") + '<span data-mail-card-field="sync" class="inline-flex size-3.5 shrink-0 rounded bg-muted animate-pulse"></span></div>' +
    '</div>' +
    '<div class="contact-card-line" data-contact-card-line="2">' +
      '<div class="mail-list-card-zone mail-list-card-zone-body" data-mail-card-zone="body">' + bar("email", emailWidths[i]) +
        (i % 2 === 1 ? bar("phone", "5rem") : "") + (i === 2 ? bar("notes", "6rem") : "") + '</div>' +
      '<div class="mail-list-card-zone mail-list-card-zone-body-end" data-mail-card-zone="bodyEnd">' +
        '<span data-mail-card-field="home" class="h-4 w-16 rounded-lg border border-border bg-background animate-pulse"></span>' + bar("date", "3rem") + bar("created", "3rem") + bar("edited", "3rem") + '</div>' +
      '<div class="mail-list-card-zone mail-list-card-zone-status" data-mail-card-zone="status"></div>' +
    '</div>' +
    '<div class="hidden" data-mail-card-zone="hidden"></div>' +
  '</div></div>'
}
window.contactCardSkeletonHTML = contactCardSkeletonHTML

Object.assign(VirtualMailList.prototype, otherViewRowsMethods)
Object.assign(VirtualContactsList.prototype, otherViewRowsMethods)
window.VirtualMailList = VirtualMailList
window.VirtualContactsList = VirtualContactsList

// mailListPopState is where the open mail list goes for an address back or
// forward lands on, when that is the list itself: its own address, or one of
// its messages under the same filters. The list then closes or opens the
// message in place; anything else is for the router (navigation.js), which
// loads the mail page again. Going back from a message used to do that, and
// waited for the whole page on a phone.
function mailListPopState(href) {
  var container = document.getElementById("mail-list-scroll")
  var vml = container && container.isConnected && container._virtualMailList
  if (!vml || vml.searchScope) return null
  var url = new URL(href, window.location.href)
  if (url.origin !== window.location.origin) return null
  if (vml.listAddress && url.pathname + url.search === vml.listAddress) return { folder: vml.folderID, email: null }
  var message = /^\/folder\/([^/]+)\/([^/]+)$/.exec(url.pathname)
  if (!message || decodeURIComponent(message[1]) !== vml.folderID) return null
  if (url.search.replace(/^\?/, "") !== vml.filterQueryString()) return null
  return { folder: vml.folderID, email: decodeURIComponent(message[2]) }
}

window.addEventListener("popstate", function (e) {
  var inPlace = mailListPopState(window.location.href)
  if (inPlace) {
    moveMailListTo(inPlace)
    return
  }
  if (!e.state) return
  // Pages the app's router knows (navigation.js) are its to move between.
  // Listeners on the window run in the order they were added, and this one
  // comes first, so it can't wait for the router to stop it.
  if (window.GoferNavigation && window.GoferNavigation.route(window.location.href)) return

  if (e.state.settingsTab) {
    if (typeof htmx !== "undefined") {
      htmx.ajax("GET", "/settings/" + e.state.settingsTab, {target: "#main-content", swap: "outerHTML"})
    }
    return
  }

  var currentMail = document.getElementById("mail-list-scroll")
  var wasSearch = currentMail && currentMail._virtualMailList && currentMail._virtualMailList.searchScope
  if (window.location.pathname === "/mail/search" || window.location.pathname === "/search" || (wasSearch && /^\/folder\/[^/]+/.test(window.location.pathname))) {
    var target = window.location.pathname
    if (/^\/folder\//.test(target)) target = "/folder/" + target.split("/")[2] + "/full"
    var search = window.location.search
    if (typeof syncSidebarTagLinks === "function") syncSidebarTagLinks()
    // Let all history listeners advance request ownership before starting
    // this navigation, so its own response isn't mistaken for a stale page.
    // Moving into or out of search clears the old list first.
    var leaving = currentMail && currentMail._virtualMailList
    setTimeout(function () {
      if (leaving && window.GoferMailSearch) {
        window.GoferMailSearch.replaceList(leaving, target + search).catch(function () {
          leaving.cancelTransitionClear()
          if (typeof htmx !== "undefined") htmx.ajax("GET", target + search, {target: "#main-content", swap: "outerHTML"})
        })
      } else if (typeof htmx !== "undefined") {
        htmx.ajax("GET", target + search, {target: "#main-content", swap: "outerHTML"})
      }
    }, 0)
    return
  }

  if (e.state.contacts || window.location.pathname === "/contacts") {
    if (typeof htmx !== "undefined") {
      htmx.ajax("GET", window.location.pathname + window.location.search, {target: "#main-content", swap: "outerHTML"})
    }
    var contactsLink = document.querySelector("[data-sidebar-contacts-link]")
    var folderLinks = document.querySelectorAll("aside a[hx-get^='/folder/'], aside a[data-sidebar-tag-filter]")
    for (var c = 0; c < folderLinks.length; c++) {
      folderLinks[c].classList.remove("bg-sidebar-accent", "text-sidebar-primary", "font-medium")
      folderLinks[c].classList.add("text-sidebar-foreground", "hover:bg-sidebar-accent/60", "hover:text-sidebar-accent-foreground")
    }
    if (contactsLink) {
      contactsLink.classList.add("bg-sidebar-accent", "text-sidebar-primary", "font-medium")
      contactsLink.classList.remove("text-sidebar-foreground")
    }
    return
  }

  if (!e.state.folder) return
  moveMailListTo(e.state)
})

// moveMailListTo shows a mail history state: another folder, other filters,
// or a message opened or closed in the same list.
function moveMailListTo(state) {
  var container = document.getElementById("mail-list-scroll")
  if (!container || !container._virtualMailList) {
    if (typeof htmx !== "undefined") {
      htmx.ajax("GET", "/folder/" + state.folder + "/full" + window.location.search, {target: "#main-content", swap: "outerHTML"})
    }
    return
  }

  var vml = container._virtualMailList
  var folderID = state.folder
  var oldNavigationState = JSON.stringify({ filters: vml.filters || {}, tag: vml.sidebarTag || {} })
  vml.filters = vml.readFiltersFromURL()
  vml.syncFilterInputs()
  vml.setSidebarTag(vml.readSidebarTagFromURL())
  var navigationStateChanged = oldNavigationState !== JSON.stringify({ filters: vml.filters || {}, tag: vml.sidebarTag || {} })
  var sidebarTag = vml.sidebarTag || vml.emptySidebarTag()
  var updateSidebarActive = function () {
    var sidebar = document.querySelector("aside")
    if (!sidebar) return
    var sidebarLinks = sidebar.querySelectorAll("a[hx-get^='/folder/'], a[data-sidebar-tag-filter]")
    for (var i = 0; i < sidebarLinks.length; i++) {
      sidebarLinks[i].classList.remove(
        "bg-sidebar-accent",
        "text-sidebar-primary",
        "font-medium"
      )
      sidebarLinks[i].classList.add("text-sidebar-foreground", "hover:bg-sidebar-accent/60", "hover:text-sidebar-accent-foreground")
      var badge = sidebarLinks[i].querySelector("[data-folder-unread]")
      if (badge) {
        badge.classList.remove("bg-sidebar-primary/20", "text-sidebar-primary")
        badge.classList.add("bg-sidebar-accent", "text-sidebar-foreground")
      }
    }
    var folderRows = sidebar.querySelectorAll("[data-sidebar-folder-row]")
    for (var r = 0; r < folderRows.length; r++) {
      folderRows[r].classList.remove("bg-sidebar-accent", "text-sidebar-primary", "font-medium")
      folderRows[r].classList.add("text-sidebar-foreground", "hover:bg-sidebar-accent/60", "hover:text-sidebar-accent-foreground")
      var rowBadge = folderRows[r].querySelector("[data-folder-unread]")
      if (rowBadge) {
        rowBadge.classList.remove("bg-sidebar-primary/20", "text-sidebar-primary")
        rowBadge.classList.add("bg-sidebar-accent", "text-sidebar-foreground")
      }
    }
    var activeLink = null
    var tagGroups = sidebar.querySelectorAll("[data-sidebar-tag-group]")
    for (var g = 0; g < tagGroups.length; g++) tagGroups[g].removeAttribute("data-sidebar-tag-active")
    var folderGroups = sidebar.querySelectorAll("[data-sidebar-folder]")
    for (var f = 0; f < folderGroups.length; f++) folderGroups[f].removeAttribute("data-sidebar-folder-active")
    if (sidebarTag.label) {
      var tagLinks = sidebar.querySelectorAll("a[data-sidebar-tag-filter]")
      for (var t = 0; t < tagLinks.length; t++) {
        if ((tagLinks[t].dataset.sidebarTagLabel || "") === sidebarTag.label && (tagLinks[t].dataset.sidebarTagAccount || "") === sidebarTag.accountId) {
          activeLink = tagLinks[t]
          break
        }
      }
    }
    if (!activeLink) activeLink = sidebar.querySelector('a[hx-get="/folder/' + folderID + '"]')
    if (activeLink) {
      activeLink.classList.add("bg-sidebar-accent", "text-sidebar-primary", "font-medium")
      activeLink.classList.remove("text-sidebar-foreground", "hover:bg-sidebar-accent/60", "hover:text-sidebar-accent-foreground")
      var activeRow = activeLink.closest("[data-sidebar-folder-row]")
      if (activeRow) {
        activeRow.classList.add("bg-sidebar-accent")
        activeRow.classList.remove("hover:bg-sidebar-accent/60")
      }
      var activeBadge = activeLink.querySelector("[data-folder-unread]")
      if (activeBadge) {
        activeBadge.classList.remove("bg-sidebar-accent", "text-sidebar-foreground")
        activeBadge.classList.add("bg-sidebar-primary/20", "text-sidebar-primary")
      }
      if (activeLink.hasAttribute("data-sidebar-tag-filter")) {
        var activeGroup = activeLink.closest("[data-sidebar-tag-group]")
        if (activeGroup) {
          activeGroup.setAttribute("data-sidebar-tag-active", "")
          activeGroup.setAttribute("data-sidebar-tag-collapsed", "false")
          var toggle = activeGroup.querySelector("[data-sidebar-tag-toggle]")
          if (toggle) toggle.setAttribute("aria-expanded", "true")
        }
      } else {
        var folderGroup = activeLink.closest("[data-sidebar-folder]")
        while (folderGroup) {
          folderGroup.setAttribute("data-sidebar-folder-active", "")
          folderGroup.setAttribute("data-sidebar-folder-collapsed", "false")
          var folderToggle = folderGroup.querySelector("[data-sidebar-folder-toggle]")
          if (folderToggle) folderToggle.setAttribute("aria-expanded", "true")
          folderGroup = folderGroup.parentElement && folderGroup.parentElement.closest ? folderGroup.parentElement.closest("[data-sidebar-folder]") : null
        }
      }
    }
  }
  if (folderID && folderID !== vml.folderID) {
    vml.switchFolder(folderID, false)
    updateSidebarActive()
  } else if (navigationStateChanged) {
    vml.refreshCurrentFolder({ rebase: true }).catch(function () {})
    updateSidebarActive()
  } else if (!state.email && vml.selectedEmailId) {
    var closedEmailId = vml.selectedEmailId
    vml.selectedEmailId = null
    vml.syncSelectionClasses(vml.itemsContainer)
    if (typeof setMailViewEmpty === "function") setMailViewEmpty()
    document.dispatchEvent(new CustomEvent("gofer:mail-view-closed", { detail: { emailId: closedEmailId } }))
  } else if (state.email && state.email !== vml.selectedEmailId) {
    vml.selectedEmailId = state.email
    vml.prevFirst = null
    vml.prevLast = null
    vml.render()
    if (typeof htmx !== "undefined") {
      if (typeof showMailViewLoading === "function") showMailViewLoading()
      htmx.ajax("GET", typeof mailViewRequestURL === "function" ? mailViewRequestURL(state.email) : "/email/" + state.email, "#mail-view")
    }
  }
}
