// A conversation split between a mail account and Local folders shows whole,
// but what is done to it as a whole reaches only the part it was opened from.
// The other part's messages, marked data-thread-other-part, must not look
// picked, read or starred along with it.
const test = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => {
  const from = source.indexOf(start)
  const to = source.indexOf(end, from)
  assert.ok(from >= 0 && to > from, 'found ' + start)
  return source.slice(from, to)
}
const plain = value => JSON.parse(JSON.stringify(value))

function setupList() {
  const row = { dataset: { emailId: '3', accountId: 'work' } }
  const slot = { querySelector: () => row, querySelectorAll: () => subs }
  const sub = (id, other) => ({ dataset: other ? { subEmailId: id, threadOtherPart: other } : { subEmailId: id }, closest: () => slot })
  const subs = [sub('1', 'local'), sub('2'), sub('3')]
  const context = vm.createContext({
    selectedMailIds: new Set(), selectedMailThreads: new Map(), selectedMailAccounts: new Map(), mailThreadSubIds: new Map(),
    mailSelectAllMatching: null, keepMailSelectionModeWhenEmpty: false, mobileMailList: { matches: false },
    setMailSelectionMode() {}, syncMailSelectionControls() {},
    setMailSelected(id, on) { on ? context.selectedMailIds.add(id) : context.selectedMailIds.delete(id) },
  })
  vm.runInContext(slice('function mailThreadSelectionState(', 'function seedMailSelectionFromActive('), context)
  return {
    context, subs, picked: () => [...context.selectedMailIds].sort(),
    toggle: id => context.toggleMailThreadSubSelected(subs.find(s => s.dataset.subEmailId === id)),
  }
}

test('picking the row does not take in the other part', () => {
  const { context, toggle, picked } = setupList()
  context.toggleMailRowSelected('3')
  // Taking one message out splits the row's selection into its own messages.
  toggle('2')
  assert.deepEqual(picked(), ['3'])
  toggle('2')
  assert.equal(context.mailThreadSelectionState('3'), 'all')
  assert.ok(!context.selectedMailIds.has('1'))
})

test("the other part's messages are picked one by one, in their own account", () => {
  const { context, toggle, picked } = setupList()
  toggle('1')
  assert.deepEqual(picked(), ['1'])
  assert.equal(context.selectedMailAccounts.get('1'), 'local')
  assert.equal(context.selectedMailThreads.get('1'), false)
  assert.equal(context.mailThreadSelectionState('3'), 'none')
  // The row keeps its whole conversation when one of them is picked too.
  context.toggleMailRowSelected('3')
  assert.deepEqual(picked(), ['1', '3'])
  assert.equal(context.mailThreadSelectionState('3'), 'all')
  toggle('1')
  assert.deepEqual(picked(), ['3'])
})

test('reading and starring the conversation leaves the other part as it is', () => {
  // Buttons of the pane: two of its own messages, one of the other part, and
  // the toolbar's. Selectors are matched as the browser does.
  for (const state of ['read', 'star']) {
    const button = (kind, other) => ({ kind, other })
    const buttons = [button('email'), button('email', true), button('thread')]
    const context = vm.createContext({})
    vm.runInContext(slice('function _threadPartButtons(', "// The reader's thread read toggle shows"), context)
    const found = context._threadPartButtons(state).split(/,\s+/).flatMap(selector => {
      const kind = selector.match(new RegExp('\\[data-' + state + '-(email|thread)\\]'))[1]
      return buttons.filter(b => b.kind === kind && !(b.other && selector.includes(':not([data-thread-other-part] *)')))
    })
    assert.deepEqual(plain(found), plain([buttons[0], buttons[2]]))
  }
  // The toolbar's own state skips it too.
  assert.match(slice('function syncThreadReadButtons(', 'function toggleRead('), /\[data-is-read="false"\]:not\(\[data-thread-other-part\] \*\)/)
  assert.match(slice('function syncThreadStarButtons(', 'function toggleStar('), /\[data-star-email\]:not\(\[data-thread-other-part\] \*\)/)
})
