const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// A named policy's setting chosen with checkboxes, such as the ways to
// sign in: checking or unchecking an option chooses "Only these"
// (admin.js).
const source = fs.readFileSync(path.join(__dirname, '../assets/js/admin.js'), 'utf8')
const start = source.indexOf("// A named policy's setting chosen with checkboxes")
const end = source.indexOf('\n})', start) + 3
assert(start > 0 && end > start, 'Missing the policy options hook')

const listeners = []
vm.runInNewContext(source.slice(start, end), {
  document: { addEventListener(name, callback) { if (name === 'change') listeners.push(callback) } },
})
assert.equal(listeners.length, 1, 'The hook listens for changes')

function radio(value) {
  return { value, checked: value === '' }
}
function dialog() {
  const unset = radio('')
  const only = radio('set')
  const fieldset = {
    querySelector(selector) {
      assert.equal(selector, 'input[type="radio"][value="set"]')
      return only
    },
  }
  const box = {
    matches(selector) { return selector === '[data-admin-policy-only] [data-admin-policy-options] input[type="checkbox"]' },
    closest(selector) { assert.equal(selector, '[data-admin-policy-only]'); return fieldset },
  }
  return { unset, only, box }
}

const named = dialog()
listeners[0]({ target: named.box })
assert.equal(named.only.checked, true, 'Checking an option chooses "Only these"')

const other = dialog()
listeners[0]({ target: { matches() { return false }, closest() { throw new Error('looked further') } } })
listeners[0]({ target: null })
assert.equal(other.only.checked, false, 'Other changes leave the choice alone')

console.log('Admin policy options: an option checked under "Not set" chooses "Only these"; other changes are left alone.')
