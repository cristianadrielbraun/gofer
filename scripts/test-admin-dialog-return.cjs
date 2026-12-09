const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// Closing a dialog opened at its own address puts the page's address back
// in the bar, so a reload doesn't open the dialog again.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/admin.js'), 'utf8')
const start = source.indexOf('  // A dialog opened at an address of its own')
const end = source.indexOf('\n  }, true)', start) + 11
assert(start > 0 && end > start, 'Missing the dialog address hook')

function page(location, returnAddress) {
  const listeners = {}
  const replaced = []
  let attribute = returnAddress
  const main = {
    getAttribute(name) { assert.equal(name, 'data-admin-dialog-return'); return attribute },
    removeAttribute(name) { assert.equal(name, 'data-admin-dialog-return'); attribute = null },
  }
  const context = {
    document: {
      addEventListener(name, callback, capture) {
        assert.equal(capture, true, 'close is caught on its way down')
        listeners[name] = callback
      },
      querySelector(selector) {
        assert.equal(selector, '[data-admin-dialog-return]')
        return attribute === null ? null : main
      },
    },
    window: {
      location: { pathname: location.split('?')[0], search: location.includes('?') ? '?' + location.split('?')[1] : '' },
      history: { state: { kept: true }, replaceState(state, title, address) { replaced.push([state, address]) } },
    },
  }
  vm.runInNewContext(source.slice(start, end), context)
  return { close: (tagName = 'DIALOG') => listeners.close({ target: { tagName } }), replaced }
}

let tab = page('/admin/service-accounts/sa-1/delete', '/admin/service-accounts/sa-1')
tab.close('DIV')
assert.deepEqual(tab.replaced, [], 'Only a dialog closing counts')
tab.close()
assert.deepEqual(tab.replaced, [[{ kept: true }, '/admin/service-accounts/sa-1']], 'The page gets its address back')
tab.close()
assert.equal(tab.replaced.length, 1, 'Later dialogs leave the address alone')

tab = page('/admin/groups/g-1', null)
tab.close()
assert.deepEqual(tab.replaced, [], 'A page at its own address changes nothing')

tab = page('/admin/users?page=2', '/admin/users?page=2')
tab.close()
assert.deepEqual(tab.replaced, [], 'An address already right is left as it is')

for (const odd of ['https://example.com/admin', '//example.com/admin', '']) {
  tab = page('/admin/users/u-1/delete', odd)
  tab.close()
  assert.deepEqual(tab.replaced, [], `Only an address on this server is used: ${odd}`)
}

console.log('Admin dialog addresses: closing gives the page its address back once; other addresses are left alone.')
