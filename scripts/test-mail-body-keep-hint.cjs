// When a message can't be downloaded because the mail server can't be
// reached, and keeping the account's mail on this server would have shown
// it, the error card says so and opens the Keep mail dialog.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const from = source.indexOf('function showEmailBodyError(')
const to = source.indexOf('function clearEmailBodyError(', from)
assert.ok(from >= 0 && to > from, 'found showEmailBodyError')

function element(tag) {
  return {
    tag, attributes: {}, childNodes: [], listeners: {}, className: '', textContent: '',
    classList: {add() {}},
    setAttribute(name, value) { this.attributes[name] = value },
    appendChild(child) { this.childNodes.push(child); return child },
    addEventListener(type, fn) { this.listeners[type] = fn },
  }
}

let inserted = null
const iframe = element('iframe')
iframe.isConnected = true
iframe.parentNode = {insertBefore(card) { inserted = card }}
const requests = []
const context = vm.createContext({
  document: {
    createElement: element,
    querySelector: () => null,
  },
  window: {},
  htmx: {ajax: (method, url, options) => requests.push([method, url, options.target])},
  goferT: key => key,
  clearEmailBodyError() {},
  markAccountNeedsReconnect() {},
  applyEmailBodyTheme() {},
  mailViewRequestURL: id => '/mail/' + id,
  accountsNeedingReconnect: {},
})
context.window.htmx = context.htmx
vm.runInContext(source.slice(from, to), context)

const texts = node => [node.textContent, ...node.childNodes.flatMap(texts)].filter(Boolean)
const find = (node, text) => node.textContent === text ? node : node.childNodes.map(child => find(child, text)).find(Boolean)

context.showEmailBodyError({emailId: '42', kind: 'unavailable', message: 'down'}, iframe, true)
assert.equal(iframe.hidden, true, 'a reported error replaces the message body')
assert.ok(!texts(inserted).includes('js.mail.body.keep_hint'), 'no hint unless the server offers it')

context.showEmailBodyError({emailId: '42', kind: 'unavailable', message: 'down', keepAccountId: 'acct 1'}, iframe, true)
assert.ok(texts(inserted).includes('js.mail.body.keep_hint'))
const button = find(inserted, 'js.mail.body.keep_mail')
assert.ok(button, 'the card offers the Keep mail dialog')
assert.ok(find(inserted, 'js.mail.body.retry'), 'Try again stays')
button.listeners.click()
assert.deepEqual(requests, [['GET', '/api/accounts/acct%201/keep-content/manage', '#edit-account-container']])

console.log('Mail body keep hint tests passed')
