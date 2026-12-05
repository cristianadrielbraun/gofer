const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// An administrator's role fields offer groups only for a role that can be
// limited to some (admin.js).
const source = fs.readFileSync(path.join(__dirname, '../assets/js/admin.js'), 'utf8')
const start = source.indexOf("// An administrator's role fields offer groups")
const end = source.indexOf('\n})', start) + 3
assert(start > 0 && end > start, 'Missing the role groups hook')

const listeners = []
vm.runInNewContext(source.slice(start, end), {
  document: { addEventListener(name, callback) { if (name === 'change') listeners.push(callback) } },
})
assert.equal(listeners.length, 1, 'The hook listens for changes')

const groups = { hidden: false }
const form = {
  querySelector(selector) {
    assert.equal(selector, '[data-admin-role-groups]')
    return groups
  },
}
function role(scopable) {
  return {
    matches(selector) { return selector === '[data-admin-role-choice] input[type="radio"]' },
    closest(selector) { assert.equal(selector, 'form'); return form },
    getAttribute(name) { assert.equal(name, 'data-admin-role-scopable'); return scopable ? 'true' : 'false' },
  }
}

listeners[0]({ target: role(false) })
assert.equal(groups.hidden, true, 'A role for everyone hides the groups')
listeners[0]({ target: role(true) })
assert.equal(groups.hidden, false, 'A role that can be limited shows them')

listeners[0]({ target: { matches() { return false }, closest() { throw new Error('looked further') } } })
listeners[0]({ target: null })
assert.equal(groups.hidden, false, 'Other changes leave the groups alone')

console.log('Admin role groups: shown for roles that can be limited to groups, hidden for the others.')
