// Which steps back the open mail list takes in place, without loading a page.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const test = require('node:test')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/virtual-scroll.js'), 'utf8')

function open(folderID) {
  const location = { origin: 'http://localhost', pathname: '/', search: '' }
  const go = (state, address) => {
    const url = new URL(address, location.origin)
    Object.assign(location, { pathname: url.pathname, search: url.search })
    history.state = state
  }
  const history = { state: null, pushState: (state, _, address) => go(state, address), replaceState: (state, _, address) => go(state, address) }
  const window = { location, addEventListener() {} }
  Object.defineProperty(location, 'href', { get: () => location.origin + location.pathname + location.search })
  const container = { isConnected: true }
  const context = vm.createContext({ window, history, URL, URLSearchParams, document: { getElementById: () => container } })
  vm.runInContext(source, context)
  const list = container._virtualMailList = Object.assign(Object.create(window.VirtualMailList.prototype), {
    folderID, selectedEmailId: null, searchScope: null, filterQueryString: () => 'sort_by=date',
  })
  list.replaceUrl()
  return {
    show(change) { Object.assign(list, change); list.pushUrl() },
    // An object from the page's own context, as plain data.
    back(address) { return JSON.parse(JSON.stringify(context.mailListPopState(address))) },
  }
}

test('back from a message closes it in place', () => {
  const page = open('inbox')
  page.show({ selectedEmailId: '7' })
  assert.deepEqual(page.back('/folder/inbox?sort_by=date'), { folder: 'inbox', email: null })
})

test('back to the folder opened first loads it', () => {
  const page = open('inbox')
  page.show({ folderID: 'projects' })
  assert.equal(page.back('/folder/inbox?sort_by=date'), null)
})

test('back from a message in the second folder closes it in place, then the first folder loads', () => {
  const page = open('inbox')
  page.show({ folderID: 'projects' })
  page.show({ selectedEmailId: '7' })
  assert.deepEqual(page.back('/folder/projects?sort_by=date'), { folder: 'projects', email: null })
  assert.equal(page.back('/folder/inbox?sort_by=date'), null)
})

test('back to a message of the folder before loads it', () => {
  const page = open('inbox')
  page.show({ selectedEmailId: '7' })
  page.show({ folderID: 'projects', selectedEmailId: null })
  assert.equal(page.back('/folder/inbox/7?sort_by=date'), null)
  assert.equal(page.back('/folder/inbox?sort_by=date'), null)
})
