// The contact dialogs on v2's dialog: a click on the backdrop finds the
// dialog beside it, a used new contact dialog is replaced as a whole, and
// saving with Gofer Sync to set up turns the open edit dialog into the setup.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')

// A top-level function, or one nested in a setup function at the given indent.
function fn(name, indent = '') {
  const start = source.indexOf(indent + 'function ' + name + '(')
  const end = source.indexOf('\n' + indent + '}', start)
  assert(start >= 0 && end > start, 'Missing ' + name)
  return source.slice(start, end + indent.length + 2)
}

const V2 = '[data-slot="dialog-content"]'

// A v2 dialog as the page holds it: the declaration holds the portal until
// the dialog first opens, then the portal moves to <body> and remembers it.
function v2Dialog(id, opened) {
  const declaration = {replaced: null, isConnected: true, replaceWith(node) { this.replaced = node }}
  const portal = {parentElement: opened ? {tagName: 'BODY'} : declaration}
  if (opened) portal._templPortalOwner = declaration
  const popup = {id, tagName: 'DIV', matches(selector) { return selector === V2 }, closest(selector) { return selector === '[data-base-ui-portal]' ? portal : null }}
  const overlay = {tagName: 'DIV', parentElement: {querySelector(selector) { return selector === ':scope > ' + V2 ? popup : null }}, matches(selector) { return selector === '[data-slot="dialog-overlay"]' }}
  return {declaration, portal, popup, overlay}
}

const helpers = vm.createContext({})
vm.runInContext(['dialogDeclaration', 'dialogOfBackdrop'].map(name => fn(name)).join('\n'), helpers)

{
  const shown = v2Dialog('contact-edit-1', true)
  assert.equal(helpers.dialogOfBackdrop(shown.overlay), shown.popup, 'A click on the backdrop belongs to the dialog beside it')
  assert.equal(helpers.dialogOfBackdrop({tagName: 'BUTTON', matches() { return false }}), null, 'A click inside a dialog is not on its backdrop')
  assert.equal(helpers.dialogDeclaration(shown.popup), shown.declaration, 'An opened dialog is declared where its portal came from')
  const unopened = v2Dialog('contact-new-dialog', false)
  assert.equal(helpers.dialogDeclaration(unopened.popup), unopened.declaration, 'An unopened dialog is declared around its portal')
  assert.equal(helpers.dialogDeclaration(null), null)
}

async function testReplaceNewContactDialog() {
  const used = v2Dialog('contact-new-dialog', true)
  const fresh = v2Dialog('contact-new-dialog', false)
  const processed = []
  const context = vm.createContext({
    document: {
      getElementById(id) { return id === 'contact-new-dialog' ? used.popup : null },
      createElement() { return {set innerHTML(html) { this.html = html }, querySelector(selector) { return this.html === 'new contact' && selector === '#contact-new-dialog' ? fresh.popup : null }} },
    },
    fetch() { return Promise.resolve({ok: true, text() { return 'new contact' }}) },
    htmx: {process(node) { processed.push(node) }},
  })
  vm.runInContext(fn('dialogDeclaration'), context)
  vm.runInContext(fn('replaceNewContactDialog', '    '), context)
  context.replaceNewContactDialog()
  for (let i = 0; i < 5; i++) await Promise.resolve()
  assert.equal(used.declaration.replaced, fresh.declaration, 'The used dialog is replaced with its declaration, not only the dialog moved to <body>')
  assert.deepEqual(processed, [fresh.declaration])
}

function testMorphIntoSyncSetup() {
  const listeners = {}
  const editPanel = {querySelector() { return null }, replaceWith(node) { this.replacedWith = node }}
  const setupPanel = {}
  const edit = {
    className: 'edit-classes', style: {transitionProperty: ''}, children: [],
    matches(selector) { return selector === V2 },
    querySelector(selector) { return selector === ':scope > [data-slot="dialog-panel"]' ? editPanel : null },
    getBoundingClientRect() { return {width: 600, height: 400} },
    appendChild(node) { this.children.push(node) },
    addEventListener(name, listener) { listeners[name] = listener },
  }
  const setup = {className: 'setup-classes', querySelector(selector) { return selector === ':scope > [data-slot="dialog-panel"]' ? setupPanel : null }}
  const context = vm.createContext({
    window: {templ: {dialog: {isOpen(dialog) { return dialog === edit }}}},
    document: {
      querySelector() { return null },
      createElement() { return {children: [], setAttribute(name, value) { this[name] = value }, appendChild(node) { this.children.push(node) }} },
      createComment(text) { return {text} },
    },
    DOMParser: class { parseFromString(html) { return {getElementById(id) { return html === 'setup' && id === 'contact-sync-setup-dialog' ? setup : null }} } },
    flipDialogResize() { return false },
    startContactSyncSetupSearch() {},
  })
  vm.runInContext(['contactSyncSetupMorph', 'morphIntoContactSyncSetup', 'contactSyncSetupResize'].map(name => fn(name, '    ')).join('\n'), context)
  assert.equal(context.morphIntoContactSyncSetup(edit, 'setup'), true, 'The open edit dialog turns into the setup')
  assert.equal(edit.className, 'setup-classes', 'The dialog takes the setup\'s look')
  const wrapper = edit.children[0]
  assert.equal(wrapper.id, 'contact-sync-setup-dialog')
  assert.deepEqual(wrapper.children, [setupPanel])
  assert.equal(editPanel.replacedWith.text, 'contact form', 'The contact form waits outside the dialog')
  assert.equal(typeof listeners['dialog-close'], 'function', 'Closing the dialog puts the contact form back')
  assert.equal(context.morphIntoContactSyncSetup({...edit, matches() { return false }}, 'setup'), false, 'Only a v2 dialog is turned into the setup')
}

// A closed avatar preview lets go of the picture it showed.
function testAvatarPreviewClose() {
  const start = source.indexOf("  document.addEventListener('dialog-close', function (event) {")
  const end = source.indexOf('\n  }, true)', start)
  assert(start >= 0 && end > start, 'Missing the avatar preview close listener')
  const listeners = {}
  const context = vm.createContext({document: {addEventListener(type, listener, capture) { listeners[type] = {listener, capture} }}})
  vm.runInContext(source.slice(start, end + 11), context)
  assert(listeners['dialog-close'] && listeners['dialog-close'].capture, 'v2 dialogs say they closed with dialog-close')
  const preview = {src: 'avatar.png', removeAttribute(name) { delete this[name] }}
  const popup = {matches(selector) { return selector === V2 }, querySelector(selector) { return selector === '[data-contact-avatar-preview-image]' ? preview : null }}
  listeners['dialog-close'].listener({target: popup})
  assert.equal(preview.src, undefined)
}

testAvatarPreviewClose()
testMorphIntoSyncSetup()
testReplaceNewContactDialog().then(() => {
  console.log('Contact dialogs: backdrop clicks, new contact dialog replacement, the Gofer Sync setup in the edit dialog, and the avatar preview closing passed')
}, error => { console.error(error); process.exitCode = 1 })
