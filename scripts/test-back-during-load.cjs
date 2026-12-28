// Back or Forward pressed before the page's scripts have started.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/navigation.js'), 'utf8')

// Starts the router on a page loaded for one address and now at another, and
// says how often it loads the page again.
function reloads(loadedFor, address) {
  let count = 0
  const window = {
    location: Object.assign(new URL(address, 'https://gofer.test'), {reload() { count++ }}),
    performance: {getEntriesByType: type => type === 'navigation' && loadedFor ? [{name: loadedFor}] : []},
    addEventListener() {},
  }
  vm.runInNewContext(source, {window, URL, history: {state: null}, document: {body: {addEventListener() {}}, addEventListener() {}}})
  assert(window.GoferNavigation, 'The router starts')
  return count
}

assert.equal(reloads('https://gofer.test/calendar', '/folder/inbox'), 1, 'Going back to Mail while Calendar loads loads Mail')
assert.equal(reloads('https://gofer.test/folder/inbox', '/folder/projects'), 1, 'So does going back to another folder')
assert.equal(reloads('https://gofer.test/calendar?view=week', '/calendar?view=month'), 1, 'So does going back to another view')
assert.equal(reloads('https://gofer.test/calendar', '/calendar'), 0, 'A page at its own address stays')
assert.equal(reloads('https://gofer.test/folder/inbox', '/folder/inbox#top'), 0, 'A hash is not another page')
assert.equal(reloads('document', '/calendar'), 0, 'A browser that does not give the address changes nothing')
assert.equal(reloads('', '/calendar'), 0, 'Neither does one without the entry')

console.log('Back during load: other section, folder and view load again, and a page at its own address stays.')
