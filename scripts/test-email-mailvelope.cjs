// An encrypted message is shown in Mailvelope's frame on the page, in place of
// the sandboxed message frame, when Mailvelope's API is there. These tests run
// showEmailInMailvelope from assets/js/app.js with a pretend page.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const start = source.indexOf('function showEmailInMailvelope(')
const end = source.indexOf('// A body that loaded but never reported its height')
assert.ok(start > 0 && end > start, 'showEmailInMailvelope is found in app.js')
const armored = '-----BEGIN PGP MESSAGE-----\n\nhQEMA0xh\n-----END PGP MESSAGE-----'

function classes(...initial) {
  const set = new Set(initial)
  return {
    add(name) { set.add(name) }, remove(name) { set.delete(name) }, contains(name) { return set.has(name) },
    toggle(name, force) { if (force) set.add(name); else set.delete(name) },
  }
}

function page({mailvelope, status = 200, display = () => Promise.resolve({})}) {
  const requests = [], displays = [], listeners = {}
  const container = {id: 'email-mailvelope-7', classList: classes('hidden'), textContent: ''}
  const notice = {classList: classes('hidden')}
  const tools = [{classList: classes()}, {classList: classes()}]
  const iframe = {isConnected: true, classList: classes(), _bodyReported: true, getAttribute(name) { return name === 'data-email-id' ? '7' : null }}
  iframe.parentNode = {
    querySelector(selector) {
      return {'[data-email-mailvelope="7"]': container, '[data-email-mailvelope-error="7"]': notice}[selector] || null
    },
  }
  const window = {addEventListener(type, callback) { listeners[type] = callback }}
  if (mailvelope) {
    window.mailvelope = {createDisplayContainer(selector, text) { displays.push({selector, text}); return display() }}
  }
  const context = vm.createContext({
    window,
    document: {
      querySelectorAll(selector) {
        if (selector === '[data-email-translation-shell="7"], [data-email-body-tools="7"]') return tools
        if (selector === '[data-email-body-frame]') return [iframe]
        return []
      },
    },
    fetch(url) {
      requests.push(url)
      return Promise.resolve({status, ok: status >= 200 && status < 300, text: () => Promise.resolve(status === 200 ? armored : '')})
    },
  })
  vm.runInContext(source.slice(start, end), context)
  return {context, window, iframe, container, notice, tools, requests, displays, listeners}
}

const shown = p => !p.container.classList.contains('hidden')

const settle = () => new Promise(resolve => setTimeout(resolve, 0))

;(async () => {
  {
    const p = page({mailvelope: false})
    p.context.showEmailInMailvelope(p.iframe)
    await settle()
    assert.equal(p.requests.length, 0, 'without Mailvelope nothing is asked for')
    assert.equal(shown(p), false)
  }
  {
    const p = page({mailvelope: true})
    p.context.showEmailInMailvelope(p.iframe)
    p.context.showEmailInMailvelope(p.iframe)
    await settle()
    assert.deepEqual(p.requests, ['/api/messages/7/pgp'], 'a message is checked once')
    assert.deepEqual(p.displays.map(d => ({...d})), [{selector: '#email-mailvelope-7', text: armored}], 'Mailvelope fills the container with the armored message')
    assert.equal(shown(p), true, 'the container is shown')
    assert.equal(p.iframe.classList.contains('hidden'), true, 'the message frame is hidden')
    assert.ok(p.tools.every(t => t.classList.contains('hidden')), 'the style and translation controls are hidden')
    assert.equal(p.notice.classList.contains('hidden'), true, 'no notice')
  }
  {
    const p = page({mailvelope: true, status: 204})
    p.context.showEmailInMailvelope(p.iframe)
    await settle()
    assert.equal(p.displays.length, 0, 'a message that is not encrypted stays as it is')
    assert.equal(shown(p), false)
    assert.equal(p.iframe.classList.contains('hidden'), false)
    assert.equal(p.notice.classList.contains('hidden'), true, 'and gets no notice')
  }
  for (const [label, options] of [
    ['the encrypted message cannot be read', {status: 503}],
    ['Mailvelope cannot start', {display: () => Promise.reject(new Error('no port'))}],
  ]) {
    const p = page({mailvelope: true, ...options})
    p.context.showEmailInMailvelope(p.iframe)
    await settle()
    await settle()
    assert.equal(shown(p), false, label + ': the container is hidden')
    assert.equal(p.iframe.classList.contains('hidden'), false, label + ': the message frame is shown')
    assert.ok(p.tools.every(t => !t.classList.contains('hidden')), label + ': the controls are shown')
    assert.equal(p.notice.classList.contains('hidden'), false, label + ': a notice says so')
  }
  {
    // Mailvelope's API arrives after the message has been shown.
    const p = page({mailvelope: false})
    p.context.showEmailInMailvelope(p.iframe)
    p.window.mailvelope = {createDisplayContainer(selector, text) { p.displays.push({selector, text}); return Promise.resolve({}) }}
    p.listeners.mailvelope()
    await settle()
    assert.equal(p.displays.length, 1, 'a message already open is shown once the API is there')
  }
  console.log('email mailvelope tests passed')
})().catch(error => { console.error(error); process.exit(1) })
