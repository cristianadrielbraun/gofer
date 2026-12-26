// The title and count above the mail list, as the list keeps them up to date.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const test = require('node:test')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/virtual-scroll.js'), 'utf8')

function page(shown) {
  const attributes = { 'data-mail-folder-default-name': shown }
  const title = { textContent: shown, setAttribute(name, value) { attributes[name] = value } }
  const count = { textContent: '5' }
  const folders = { projects: ' Projects ', sent: 'Sent' }
  const tag = { dataset: { sidebarTagLabel: 'urgent', sidebarTagAccount: 'work' }, querySelector: () => ({ textContent: 'Urgent' }) }
  const document = {
    getElementById: id => ({ 'mail-folder-name': title, 'mail-folder-count': count })[id] || null,
    querySelector(selector) {
      const folder = selector.match(/hx-get="\/folder\/([^"]+)"/)
      return folder && folders[folder[1]] ? { textContent: folders[folder[1]] } : null
    },
    querySelectorAll: selector => selector.includes('data-sidebar-tag-filter') ? [tag] : [],
  }
  const window = { addEventListener() {} }
  vm.runInNewContext(source, { window, document, goferT: key => key })
  const list = (folderID, options) => Object.assign(Object.create(window.VirtualMailList.prototype), {
    folderID, displayTotalCount: 32, filters: {}, container: { isConnected: true }, syncTableColumnsPlace() {},
  }, options)
  return { title, count, list, defaultName: () => attributes['data-mail-folder-default-name'] }
}

test('the title follows the open folder, and clearing filters goes back to it', () => {
  const { title, count, list, defaultName } = page('Inbox')
  list('projects').updateHeader()
  assert.equal(title.textContent, 'Projects')
  assert.equal(count.textContent, '32')
  assert.equal(defaultName(), 'Projects')
})

test('a folder the sidebar hides keeps the name the server gave it', () => {
  const { title, list, defaultName } = page('Old lists')
  list('hidden').updateHeader()
  assert.equal(title.textContent, 'Old lists')
  assert.equal(defaultName(), 'Old lists')
})

test('a list that is off the page leaves the title and count of the open one', () => {
  const { title, count, list, defaultName } = page('Projects')
  list('sent', { container: { isConnected: false } }).updateHeader()
  assert.equal(title.textContent, 'Projects')
  assert.equal(count.textContent, '5')
  assert.equal(defaultName(), 'Projects')
})

test("search results, a contact's mail and a tag keep their own titles", () => {
  for (const [options, want] of [
    [{ searchScope: { kind: 'all' } }, 'js.mail.search_results'],
    [{ filters: { participant: 'alex@example.com' } }, 'js.mail.all_mail'],
    [{ sidebarTag: { label: 'urgent', accountId: 'work' } }, 'Urgent'],
  ]) {
    const { title, list, defaultName } = page('Inbox')
    list('projects', options).updateHeader()
    assert.equal(title.textContent, want)
    assert.equal(defaultName(), 'Projects')
  }
})
