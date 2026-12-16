// Checks that components/dialog/dialog.js opens a dialog that was put in
// the page in the same task, before the lifecycle observer took it up (an
// htmx swap followed by templ.dialog.open), and that it still ignores a
// dialog that is no longer in the page.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../components/dialog/dialog.js'), 'utf8')

function element(attrs = {}) {
  return {
    attrs: { ...attrs },
    isConnected: true,
    hidden: false,
    style: { setProperty() {}, removeProperty() {} },
    parentElement: null,
    events: [],
    matches(selector) {
      return selector.includes('[data-templ-modal]') && 'data-templ-modal' in this.attrs
    },
    closest() { return null },
    querySelector() { return null },
    querySelectorAll() { return [] },
    getAttribute(name) { return name in this.attrs ? this.attrs[name] : null },
    hasAttribute(name) { return name in this.attrs },
    setAttribute(name, value) { this.attrs[name] = String(value) },
    removeAttribute(name) { delete this.attrs[name] },
    toggleAttribute(name, on) { if (on) this.attrs[name] = ''; else delete this.attrs[name] },
    prepend() {},
    dispatchEvent(event) { this.events.push(event.type); return true },
  }
}

function setup() {
  const byId = {}
  const opened = []
  const window = {
    templ: {
      lifecycle: { register() {} },
      portal: { render() {}, remove() {} },
      transition: { open(parts) { opened.push(parts[0]) }, close() {}, reset() {} },
      scrollLock: { acquire: () => () => {} },
      focusManager: { useFloatingFocusManager: () => ({ open() {}, close() {}, unmount() {} }) },
      dismiss: { useDismiss: () => () => {} },
      click: { useClick: () => () => {} },
    },
  }
  const document = {
    getElementById: (id) => byId[id] || null,
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener() {},
    createElement: () => element(),
  }
  class CustomEvent { constructor(type, init = {}) { this.type = type; Object.assign(this, init) } }
  vm.runInNewContext(source, { window, document, CustomEvent, Element: Object })

  function insert(id) {
    const root = element({ 'data-base-ui-portal': '', hidden: '' })
    const popup = element({ role: 'dialog', 'data-templ-modal': '', id })
    popup.id = id
    popup.parentElement = root
    byId[id] = popup
    return popup
  }
  return { api: window.templ.dialog, insert, opened }
}

{
  const { api, insert, opened } = setup()
  const popup = insert('mail-move-dialog')
  api.open('mail-move-dialog')
  assert.equal(api.isOpen('mail-move-dialog'), true, 'a just-inserted dialog opens')
  assert.deepEqual(opened, [popup])
}

{
  const { api, insert } = setup()
  const popup = insert('contact-new-dialog')
  popup.isConnected = false
  api.open('contact-new-dialog')
  assert.equal(api.isOpen('contact-new-dialog'), false, 'a dialog no longer in the page stays closed')
}

console.log('dialog open-inserted tests passed')
