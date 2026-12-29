const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const read = name => fs.readFileSync(path.join(__dirname, '../assets/js', name), 'utf8')
const app = read('app.js'), navigation = read('navigation.js')
// The real code that fills the panes, marks a section's tab and picks up a
// section put back.
const markStart = app.indexOf('  function setSidebarAppNavMode(')
const markEnd = app.indexOf('\n  }\n', markStart) + 4
const restoredStart = app.indexOf('    restored: function () {')
const restoredEnd = app.indexOf('\n    },\n', restoredStart) + 7
const replaceStart = app.indexOf('function replaceAppPaneContents(')
const replaceEnd = app.indexOf('\n}\n', replaceStart) + 3
assert(markStart >= 0 && markEnd > markStart && restoredStart >= 0 && restoredEnd > restoredStart && replaceStart >= 0 && replaceEnd > replaceStart)

class Element {
  constructor(tag, attributes = {}, children = []) {
    this.tagName = tag.toUpperCase()
    this.values = {}
    this.style = {}
    this.dataset = {}
    for (const [name, value] of Object.entries(attributes)) this.setAttribute(name, value)
    this.classList = {toggle() {}}
    this.listeners = {}
    this.childNodes = []
    this.replaceChildren(...children)
  }
  get id() { return this.values.id || '' }
  get attributes() { return Object.entries(this.values).map(([name, value]) => ({name, value})) }
  get isConnected() { return this === body || !!this.parent && this.parent.isConnected }
  get all() { return this.childNodes.flatMap(child => [child, ...child.all]) }
  hasAttribute(name) { return Object.hasOwn(this.values, name) }
  getAttribute(name) { return this.values[name] ?? null }
  setAttribute(name, value) {
    this.values[name] = value
    if (name.startsWith('data-')) this.dataset[name.slice(5).replace(/-(.)/g, (_, letter) => letter.toUpperCase())] = value
  }
  removeAttribute(name) { delete this.values[name] }
  cloneNode(deep) { return new Element(this.tagName, this.values, deep ? this.childNodes.map(child => child.cloneNode(true)) : []) }
  replaceChildren(...children) {
    this.childNodes.forEach(child => { child.parent = null })
    this.childNodes = []
    children.forEach(child => this.appendChild(child))
  }
  appendChild(child) { child.remove(); child.parent = this; this.childNodes.push(child) }
  remove() {
    if (this.parent) this.parent.childNodes = this.parent.childNodes.filter(child => child !== this)
    this.parent = null
  }
  replaceWith(node) {
    const parent = this.parent, at = parent.childNodes.indexOf(this)
    node.remove()
    parent.childNodes[at] = node
    node.parent = parent
    this.parent = null
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null }
  querySelectorAll(selector) {
    if (selector === '*') return this.all
    // What keepSection looks for in a section that is still loading.
    if (selector.startsWith('[aria-busy="true"]')) return this.all.filter(node => node.getAttribute('aria-busy') === 'true')
    if (selector.startsWith('#')) return this.all.filter(node => node.id === selector.slice(1))
    const attribute = /^\[([\w-]+)\]$/.exec(selector)
    return attribute ? this.all.filter(node => node.hasAttribute(attribute[1])) : []
  }
  addEventListener(type, listener) { this.listeners[type] = listener }
}
const element = (tag, attributes, ...children) => new Element(tag, attributes, children)

const tabs = ['mail', 'contacts', 'calendar'].map(mode => element('a', {'data-sidebar-app-button': mode}))
const grid = element('div', {id: 'calendar-main'})
const main = element('main', {id: 'main-content'}, element('div', {id: 'mail-list'}, grid))
const aside = element('aside', {'data-app-sidebar': ''},
  element('nav', {'data-sidebar-app-nav': ''}, ...tabs),
  element('div', {id: 'sidebar-app-body', 'data-sidebar-app-body': 'calendar'}))
const body = element('body', {}, aside, main)

const templates = Object.fromEntries(['settings-sidebar', 'mail-cards', 'contacts-cards'].map(name =>
  ['app-navigation-' + name, {content: element('template', {}, element('div', {id: 'mail-calendar-sidebar-slot'}))}]))
const windowListeners = {}, documentListeners = {}, timers = [], toasts = [], requests = []
const document = {
  title: 'Team calendar',
  body,
  documentElement: element('html'),
  createElement: tag => element(tag),
  getElementById: id => templates[id] || body.querySelector('#' + id),
  querySelector: selector => selector === '#app-shell > aside' ? aside : body.querySelector(selector),
  addEventListener(type, listener) { (documentListeners[type] ||= []).push(listener) },
}
const window = {
  location: new URL('https://gofer.test/calendar'),
  addEventListener(type, listener) { windowListeners[type] = listener },
  matchMedia: () => ({matches: false}),
}
const go = (state, _, address) => { window.location = new URL(address, window.location) }
window.htmx = {
  trigger() {},
  ajax(verb, address, {source}) {
    const xhr = {}
    source.listeners['htmx:beforeRequest']({detail: {xhr}})
    return new Promise((_, reject) => requests.push({source, xhr, reject}))
  },
}
const context = vm.createContext({
  window, document, URL, htmx: window.htmx, Date,
  get location() { return window.location },
  history: {state: null, pushState: go, replaceState: go},
  goferT: key => key,
  showGoferToast: toast => toasts.push(toast.title),
  initializeCalendarDaySelection() {}, endAppSwitching() {}, initVirtualScroll() {},
  setTimeout(callback) { timers.push(callback); return timers.length },
  clearTimeout(id) { if (id) timers[id - 1] = null },
})
vm.runInContext('var virtualMailList, virtualContactsList\n' + app.slice(replaceStart, replaceEnd) +
  app.slice(markStart, markEnd) +
  '\nwindow.GoferAppNavigation = {\n' + app.slice(restoredStart, restoredEnd) + '}', context)
Object.assign(window.GoferAppNavigation, {
  busy: () => false, cancel() {}, remember() {}, bindSidebar() {}, loaded() {}, requestURL: (mode, address) => address,
  // The new section's empty sidebar and list, with its tab marked at once.
  // Like the app, it fills the panes on the page in place.
  prepare(mode) {
    context.replaceAppPaneContents(document.getElementById('sidebar-app-body'), element('div', {id: 'sidebar-app-body', 'data-sidebar-app-body': mode}))
    context.replaceAppPaneContents(document.getElementById('mail-list'), element('div', {id: 'mail-list'}, element('div', {id: mode + '-loading'})))
    context.setSidebarAppNavMode(mode)
  },
})
vm.runInContext(navigation, context)

const shown = () => ({
  path: window.location.pathname,
  tab: tabs.filter(tab => tab.hasAttribute('aria-current')).map(tab => tab.dataset.sidebarAppButton).join(),
  sidebar: document.getElementById('sidebar-app-body').dataset.sidebarAppBody,
  calendar: grid.isConnected,
})
const calendar = {path: '/calendar', tab: 'calendar', sidebar: 'calendar', calendar: true}
const loadingMail = {path: '/folder/inbox', tab: 'mail', sidebar: 'mail', calendar: false}
// HTMX reports a failed request with an event, then by rejecting its promise.
async function fail() {
  const {source, xhr, reject} = requests.at(-1)
  source.listeners['htmx:afterRequest']({detail: {xhr, successful: false}})
  reject()
  await new Promise(resolve => setImmediate(resolve))
}
const waits = () => timers.filter(Boolean)

;(async () => {
  assert.equal(window.GoferNavigation.navigate('/folder/inbox'), true)
  assert.deepEqual(shown(), loadingMail)
  await fail()
  assert.deepEqual(shown(), calendar, 'A section put back after a failed switch has its own tab marked')
  assert.equal(document.title, 'Team calendar', 'It keeps its own page title')
  assert.deepEqual(toasts, ['js.app.page_failed'], 'A failed switch is reported once')

  window.GoferNavigation.navigate('/folder/inbox')
  windowListeners.beforeunload()
  await fail()
  assert.deepEqual(shown(), loadingMail, 'A page being refreshed does not show the last section again')
  assert.equal(toasts.length, 1)
  assert.equal(waits().length, 1)
  waits()[0]()
  assert.deepEqual(shown(), calendar, 'A refresh that was stopped still undoes the failed switch')
  assert.equal(toasts.length, 2)
  timers.length = 0

  window.GoferNavigation.navigate('/folder/inbox')
  windowListeners.beforeunload()
  await fail()
  window.GoferNavigation.navigate('/contacts')
  assert.equal(waits().length, 0, 'A section chosen meanwhile ends the wait')
  await fail()
  assert.deepEqual(shown(), calendar, 'Its own failure is undone at once')

  window.GoferNavigation.navigate('/folder/inbox')
  windowListeners.beforeunload()
  windowListeners.pageshow()
  await fail()
  assert.deepEqual(shown(), calendar, 'A page the browser had kept is no longer being left')

  // A section still loading a part isn't kept for later, but a failed switch
  // puts it back all the same.
  timers.length = 0
  const loadingPart = element('i', {'aria-busy': 'true'})
  grid.appendChild(loadingPart)
  window.GoferNavigation.navigate('/folder/inbox')
  assert.deepEqual(shown(), loadingMail)
  await fail()
  assert.deepEqual(shown(), calendar, 'A section that was still loading is put back, not the one that failed')
  loadingPart.remove()

  // Back and Forward change the address before the switch begins.
  go(null, '', '/folder/inbox')
  windowListeners.popstate({stopImmediatePropagation() {}})
  assert.deepEqual(shown(), loadingMail)
  await fail()
  assert.deepEqual(shown(), calendar, 'A failed Back puts the section and its address back')

  // A section that has just arrived goes back under its own address, even
  // when the next switch starts before HTMX has settled it.
  window.GoferNavigation.navigate('/contacts')
  const arrived = requests.at(-1)
  documentListeners['htmx:afterSwap'].forEach(listener => listener({target: {id: 'mail-list'}, detail: {xhr: arrived.xhr}}))
  window.GoferNavigation.navigate('/folder/inbox')
  await fail()
  assert.deepEqual(shown(), {path: '/contacts', tab: 'contacts', sidebar: 'contacts', calendar: false}, 'A section that just arrived has its own address back')

  console.log('Failed section switch: tab, title, refresh, stopped refresh, next section, a section still loading, Back and one that just arrived passed.')
})().catch(error => { console.error(error); process.exitCode = 1 })
