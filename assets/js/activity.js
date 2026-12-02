// activity.js: what counts as using Gofer. A request the page makes while
// the person hasn't clicked, typed, scrolled or touched it for a minute,
// such as refreshing the mail list after a live update, carries
// X-Gofer-Background, and the server doesn't count it as use. So a page
// left open doesn't keep its session signed in past the policy's
// "Sign out after inactivity". Page loads and form posts always count.
;(function () {
  'use strict'

  // How long after the person last did something a request still counts
  // as theirs: long enough for what follows a click, such as a search
  // that waits for typing to stop or a draft saving itself.
  var stillUsing = 60 * 1000
  var header = 'X-Gofer-Background'
  var lastUse = Date.now()

  function used() {
    lastUse = Date.now()
  }
  ;['pointerdown', 'keydown', 'wheel', 'touchstart'].forEach(function (type) {
    document.addEventListener(type, used, { capture: true, passive: true })
  })

  function background() {
    return Date.now() - lastUse > stillUsing
  }

  document.addEventListener('htmx:configRequest', function (event) {
    if (background()) event.detail.headers[header] = '1'
  })

  // Only Gofer's own address hears about it; other sites get the request
  // as it was.
  function sameOrigin(input) {
    var address = typeof input === 'string' ? input : input && (input.href || input.url)
    try {
      return new URL(address, window.location.href).origin === window.location.origin
    } catch (_) {
      return false
    }
  }

  var fetch = window.fetch
  if (typeof fetch !== 'function') return
  window.fetch = function (input, init) {
    if (!background() || !sameOrigin(input)) return fetch.apply(this, arguments)
    var options = Object.assign({}, init)
    var headers = new Headers(options.headers || (input && typeof input === 'object' && input.headers) || undefined)
    headers.set(header, '1')
    options.headers = headers
    return fetch.call(this, input, options)
  }
})()
