const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/settings-search.js'), 'utf8')

// A page with the parts the script looks for, by selector.
function page(address = 'https://gofer.test/settings/accounts') {
  const nodes = {}, documentListeners = {}, windowListeners = {}, replaced = []
  const location = new URL(address)
  const window = {location, innerHeight: 800, getComputedStyle: node => node.computed, matchMedia: () => ({matches: false}), addEventListener: (name, listener, capture) => { if (capture !== true) windowListeners[name] = listener }}
  const document = {
    readyState: 'complete', body: {}, activeElement: null,
    addEventListener: (name, listener) => { documentListeners[name] = listener },
    querySelector: selector => nodes[selector] || null,
    querySelectorAll: selector => [nodes[selector]].flat().filter(Boolean),
    getElementById: id => nodes['#' + id] || null,
  }
  const context = vm.createContext({window, document, Date, setTimeout: () => 0, clearTimeout() {}, history: {state: null, replaceState: (...args) => replaced.push(args[2])}})
  vm.runInContext(source, context)
  return {nodes, documentListeners, windowListeners, replaced, document, window, search: window.GoferSettingsSearch}
}
const plain = value => JSON.parse(JSON.stringify(value))

// Matching.
{
  const {search} = page()
  const entry = (title, place = '', words = '', description = '') => ({title: search.fold(title).text, place: search.fold(place).text, words: search.fold(words).text, description: search.fold(description).text})
  const entries = [
    entry('Accounts', '', 'mailbox, Gmail'),
    entry('Color Mode', 'Appearance', 'dark mode, night'),
    entry('Message style', 'Appearance', '', 'Dark and Light recolor every message'),
    entry('Timezone', 'Regional', 'time zone, UTC'),
    entry('Time format', 'Regional', '', 'A 12- or 24-hour clock.'),
    entry('Unified folders', 'Sync'),
    entry('Configuración regional', 'Región'),
    entry('颜色模式', '外观', '深色模式, 夜间模式'),
    entry('GOFER_TRUSTED_PROXY_CIDRS', 'Configuration'),
    entry('Proxies', 'Security', 'proxy, SOCKS'),
  ]
  const find = query => plain(search.find(entries, query))
  assert.deepEqual(find('dark'), [1, 2], 'another name counts before a description')
  assert.deepEqual(find('time'), [3, 4], 'equal matches keep the order of the pages')
  assert.deepEqual(find('time zone'), [3], 'every word has to match')
  assert.deepEqual(find('FOLDER'), [5])
  assert.deepEqual(find('configuracion'), [6], 'accents and capitals make no difference')
  assert.deepEqual(find('appearance'), [1, 2], 'a section finds its settings')
  assert.deepEqual(find('夜间'), [7], 'Chinese has no spaces between words')
  assert.deepEqual(find('ight'), [], 'a description matches from the start of a word')
  assert.deepEqual(find('proxy'), [9, 8], "a server setting's name comes after plain words")
  assert.deepEqual(find('gofer_trusted'), [8])
  assert.deepEqual(find('  '), [])
  assert.deepEqual(plain(search.ranges('Date format', 'format da')), [[0, 2], [5, 11]])
  assert.deepEqual(plain(search.ranges('Configuración', 'cion')), [[9, 13]], 'the mark falls on the accented letters')
  assert.deepEqual(plain(search.ranges('Timezone', 'time timezone')), [[0, 8]], 'overlapping words are marked once')
}

const element = (attributes = {}) => ({
  attributes, dataset: {}, clicks: 0, scrolled: 0, focused: 0, classList: {toggle() {}},
  getAttribute(name) { return name in this.attributes ? this.attributes[name] : null },
  setAttribute(name, value) { this.attributes[name] = value },
  removeAttribute(name) { delete this.attributes[name] },
  hasAttribute(name) { return name in this.attributes },
  closest() { return null },
  contains(node) { return !!node && node === this.field },
  computed: {paddingTop: '20px', paddingBottom: '0px'},
  style: {setProperty(name, value) { this[name] = value }, removeProperty(name) { delete this[name] }},
  click() { this.clicks++ }, scrollIntoView() { this.scrolled++ }, focus() { this.focused++ },
})
// A sidebar with its search field, or another place that has one.
const searchRoot = (attributes = {}) => {
  const parts = {'[data-settings-search-input]': Object.assign(element(), {value: ''}), '[data-settings-search-panel]': element()}
  const root = Object.assign(element(attributes), {parts, querySelector: selector => parts[selector] || null, querySelectorAll: () => []})
  parts['[data-settings-search-input]'].closest = () => root
  return root
}
const result = (section, anchor, pathname = '/settings/' + section, root = searchRoot()) => Object.assign(element(), {pathname, closest: () => root, dataset: {settingsSearchSection: section, settingsSearchAnchor: anchor}})
const link = section => '[data-settings-sidebar-link][data-settings-sidebar-value="' + section + '"]'
const setting = anchor => '#main-content [data-setting-anchor="' + anchor + '"]'

// A setting of the open section is shown at once.
{
  const {nodes, search} = page('https://gofer.test/settings/regional')
  const target = nodes[setting('week-start')] = element()
  nodes[link('regional')] = element({'aria-current': ''})
  assert.equal(search.open(result('regional', 'week-start')), true)
  assert.equal(nodes[link('regional')].clicks, 0, 'the section is not loaded again')
  assert.equal(target.scrolled, 1)
  assert.equal(target.focused, 1, 'Tab goes on from the setting')
  assert(target.hasAttribute('data-setting-found'))
  assert.equal(target.style['--setting-found-top'], '20px', "the mark starts below the row's line")
}

// Another section opens through its own link. The setting is shown at once in
// the copy of the section that's there while it loads, and again in the page
// that replaces it.
{
  const {nodes, search, documentListeners, windowListeners} = page()
  const main = nodes['#main-content'] = element({'data-navigation-pending': ''})
  nodes[link('sync')] = element()
  const empty = nodes[setting('unified-tags')] = element()
  search.open(result('sync', 'unified-tags'))
  assert.equal(nodes[link('sync')].clicks, 1)
  assert.equal(empty.scrolled, 1)
  assert.equal(empty.getAttribute('data-setting-found'), 'loading', 'the mark waits for the page')
  assert.equal(empty.focused, 0)
  delete main.attributes['data-navigation-pending']
  const target = nodes[setting('unified-tags')] = element()
  windowListeners['htmx:afterSwap']()
  assert.equal(target.scrolled, 1)
  assert.equal(target.focused, 1)
  assert.equal(target.getAttribute('data-setting-found'), '')
  delete target.style['--setting-found-top']
  documentListeners['htmx:afterSettle']()
  assert.equal(target.style['--setting-found-top'], '20px', 'the mark stays in place when HTMX resets the style')
}

// The tab a setting is in opens first.
{
  const {nodes, search, window} = page('https://gofer.test/settings/sync')
  const calls = []
  window.templ = {tabs: {setActive: (...args) => calls.push(args)}}
  const root = {}
  const target = nodes[setting('unified-tags')] = element()
  const tab = Object.assign(element({'data-templ-value': 'unified', 'data-hidden': ''}), {closest: () => root, computed: {display: 'none'}})
  target.closest = () => tab
  nodes[link('sync')] = element()
  search.open(result('sync', 'unified-tags'))
  assert.equal(calls.length, 1)
  assert.equal(calls[0][0], root)
  assert.equal(calls[0][1], 'unified')
  tab.computed.display = 'block'
  search.open(result('sync', 'unified-tags'))
  assert.equal(calls.length, 2, 'a tab that only shows is opened')
  tab.removeAttribute('data-hidden')
  search.open(result('sync', 'unified-tags'))
  assert.equal(calls.length, 2, 'an open tab is left alone')
}

// A part that loads late replaces its placeholder and is marked again, but
// scrolling on ends it.
{
  const {nodes, search, documentListeners, windowListeners} = page('https://gofer.test/settings/contacts')
  nodes[link('contacts')] = element()
  nodes[setting('suppressed-contacts')] = element()
  search.open(result('contacts', 'suppressed-contacts'))
  const loaded = nodes[setting('suppressed-contacts')] = element()
  documentListeners['htmx:afterSettle']()
  assert(loaded.hasAttribute('data-setting-found'))
  windowListeners.wheel()
  documentListeners['htmx:afterSettle']()
  assert(loaded.hasAttribute('data-setting-found'))
  assert.equal(loaded.scrolled, 1, 'the page is left where the person scrolled it')
}

// A setting that's hidden until the person verifies shows what asks for it,
// and one that isn't hidden is still shown itself.
{
  const {nodes, search, document} = page('https://gofer.test/settings/security')
  const verify = nodes['#main-content [data-security-step-up]'] = element()
  const images = nodes[setting('remote-images')] = element()
  nodes[link('security')] = element()
  search.open(result('security', 'sessions'))
  assert.equal(verify.scrolled, 1)
  assert(verify.hasAttribute('data-setting-found'))
  assert.equal(verify.focused, 1)
  verify.field = document.activeElement = element()
  search.open(result('security', 'passkeys'))
  assert.equal(verify.scrolled, 2)
  assert.equal(verify.focused, 1, 'the field for the code keeps the focus')
  search.open(result('security', 'remote-images'))
  assert.equal(images.scrolled, 1)
  assert.equal(verify.scrolled, 2)
}

// A section with no link, such as one the sidebar doesn't have, is left to
// the browser.
assert.equal(page().search.open(result('diagnostics', '')), false)

// The console loads whole pages, so the browser opens a setting on another
// one. A setting of the open page is shown at once, and on a phone its results
// make room for the page.
{
  const {nodes, search} = page('https://gofer.test/admin/policies/default/')
  const row = nodes[setting('auth-mfa-required')] = Object.assign(element(), {offsetHeight: 90})
  const phone = searchRoot({'data-settings-search-closes': ''})
  phone.parts['[data-settings-search-input]'].value = 'two-factor'
  assert.equal(search.open(result('network', 'network-clients', '/admin/security/network')), false)
  assert.equal(search.open(result('policies', '', '/admin/policies/default')), false, 'a page is opened from its start')
  assert.equal(search.open(result('policies', 'auth-mfa-required', '/admin/policies/default', phone)), true)
  assert.equal(row.scrolled, 1)
  assert(row.hasAttribute('data-setting-found'))
  assert.equal(phone.parts['[data-settings-search-input]'].value, '')
  assert.equal(phone.parts['[data-settings-search-panel]'].hidden, true)
}

// The page the browser opened shows the setting at the end of its address. A
// button stays in the order of the Tab key.
{
  const {replaced, nodes, documentListeners} = page('https://gofer.test/admin/activity#security-retention')
  const button = nodes[setting('security-retention')] = Object.assign(element(), {tabIndex: 0})
  documentListeners['htmx:afterSettle']()
  assert(button.hasAttribute('data-setting-found'))
  assert.equal(button.focused, 1)
  assert.equal(button.hasAttribute('tabindex'), false)
  assert.deepEqual(replaced, ['/admin/activity'])
}

// "/" goes to the field, but not from another one; Escape empties it.
{
  const {nodes, documentListeners} = page()
  // The console has a second field, for phones, which isn't on screen here.
  const input = Object.assign(searchRoot().parts['[data-settings-search-input]'], {value: 'dark', selected: 0, select() { this.selected++ }, getClientRects: () => [1], matches: () => true})
  const phone = Object.assign(searchRoot().parts['[data-settings-search-input]'], {value: 'dark', getClientRects: () => []})
  nodes['[data-settings-search-input]'] = [phone, input]
  const press = (key, target, more = {}) => {
    const event = Object.assign({key, target, prevented: false, stopped: false, preventDefault() { this.prevented = true }, stopPropagation() { this.stopped = true }}, more)
    documentListeners.keydown(event)
    return event
  }
  assert.equal(press('/', element()).prevented, true)
  assert.equal(input.focused, 1)
  const other = element()
  other.closest = () => other
  assert.equal(press('/', other).prevented, false)
  assert.equal(press('/', element(), {ctrlKey: true}).prevented, false)
  assert.equal(press('/', input).prevented, false, 'it can be typed in the field')
  const escape = press('Escape', input)
  assert.equal(input.value, '')
  assert.equal(phone.value, 'dark')
  assert.equal(escape.stopped, true, 'the phone menu stays open')
  assert.equal(press('Escape', input).stopped, false, 'and closes with the next one')
}

// A link to one setting shows it, and leaves the plain address behind.
{
  const {replaced, nodes, documentListeners} = page('https://gofer.test/settings/regional#week-start')
  nodes[setting('week-start')] = element()
  documentListeners['htmx:afterSettle']()
  assert(nodes[setting('week-start')].hasAttribute('data-setting-found'))
  assert.deepEqual(replaced, ['/settings/regional'])
}
console.log('settings search: ok')
