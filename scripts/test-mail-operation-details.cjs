// Details and groups opened in the Mail operations list stay open when the
// list reloads itself, and only those.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/settings.js'), 'utf8')
const app = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
function extract(name, from = source) {
  const start = from.indexOf('function ' + name + '(')
  assert(start >= 0, name)
  return from.slice(start, from.indexOf('\n}\n', start) + 3)
}

// v2's collapsible opens a root; the panel's transition is off meanwhile,
// so a section brought back opens without its slide.
const opened = []
const window = {
  templ: {
    collapsible: {
      setOpen(root, open) {
        opened.push([root.getAttribute(Object.keys(root.attributes)[0]), root.panel.style.transition])
        if (open) { root.attributes['data-open'] = ''; delete root.attributes['data-closed'] }
      },
    },
  },
}
const context = vm.createContext({ window })
vm.runInContext(extract('openCollapsibleAtOnce', app) + 'window.goferOpenCollapsibleAtOnce = openCollapsibleAtOnce\n', context)
vm.runInContext(extract('openMailOperationIDs') + extract('reopenMailOperations'), context)

function node(attributes = {}) {
  return {
    attributes: { ...attributes },
    style: {},
    getAttribute(name) { return Object.prototype.hasOwnProperty.call(this.attributes, name) ? this.attributes[name] : null },
    hasAttribute(name) { return Object.prototype.hasOwnProperty.call(this.attributes, name) },
  }
}

// A row's Details, or a group: a collapsible root with its panel.
function details(id, state, attribute = 'data-mail-operation-details') {
  const root = node({ [attribute]: id, ['data-' + state]: '' })
  root.panel = Object.assign(node({ 'data-slot': 'collapsible-content' }), { offsetHeight: 0, closest: () => root })
  root.querySelectorAll = selector => (selector === '[data-slot="collapsible-content"]' ? [root.panel] : [])
  return root
}

function list(rows) {
  return {
    querySelectorAll(selector) {
      const open = selector.includes('[data-open]')
      const attribute = selector.match(/^\[([^\]=]+)\]/)[1]
      return rows.filter(row => row.getAttribute(attribute) !== null && (!open || row.hasAttribute('data-open')))
    },
  }
}

const before = list([
  details('message_mutation:a', 'open'),
  details('label_mutation:7', 'closed'),
  details('sent_copy:s1', 'open'),
])
const ids = context.openMailOperationIDs(before, 'data-mail-operation-details')
assert.deepEqual([...ids], ['message_mutation:a', 'sent_copy:s1'])

// After the reload one row is gone and a new one arrived, all closed.
const rows = [details('message_mutation:a', 'closed'), details('label_mutation:7', 'closed'), details('imap_draft:d2', 'closed')]
context.reopenMailOperations(list(rows), 'data-mail-operation-details', ids)
const [kept, closed, added] = rows
assert.ok(kept.hasAttribute('data-open'))
assert.deepEqual(opened, [['message_mutation:a', 'none']], 'It opened without its slide')
assert.equal(kept.panel.style.transition, '', 'and slides again afterwards')
for (const row of [closed, added]) {
  assert.ok(!row.hasAttribute('data-open'), 'Rows that were closed or new stay closed')
}

// Groups are remembered apart from Details: an open group doesn't open a
// Details that shares nothing with it, and the other way round.
{
  const group = id => details(id, 'open', 'data-mail-operation-group')
  const page = list([group('a1'), details('message_mutation:a', 'open'), details('a2', 'closed', 'data-mail-operation-group')])
  assert.deepEqual([...context.openMailOperationIDs(page, 'data-mail-operation-group')], ['a1'])
  assert.deepEqual([...context.openMailOperationIDs(page, 'data-mail-operation-details')], ['message_mutation:a'])
  const after = [details('a1', 'closed', 'data-mail-operation-group'), details('a2', 'closed', 'data-mail-operation-group')]
  context.reopenMailOperations(list(after), 'data-mail-operation-group', ['a1'])
  assert.ok(after[0].hasAttribute('data-open'))
  assert.ok(!after[1].hasAttribute('data-open'))
}

console.log('mail operation details: ok')
