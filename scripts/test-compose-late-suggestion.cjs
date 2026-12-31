const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
const slice = (start, end) => source.slice(source.indexOf(start), source.indexOf(end))

// A search for contacts that is still on its way when an address is complete
// must not open its list: the next click or Enter would add someone nobody chose.
let timers = []
let searches = []
let shown = []
const box = {hidden: true, innerHTML: ''}
const field = {dataset: {}, querySelector: () => box}
const input = {textContent: '', closest: () => field}
const context = vm.createContext({
  setTimeout: run => timers.push(run),
  clearTimeout: id => { timers[id - 1] = null },
  fetch: url => new Promise((resolve, reject) => searches.push({
    q: decodeURIComponent(url.split('q=')[1]),
    answer: async results => { resolve({ok: true, json: async () => ({results})}); await settle() },
    fail: async () => { reject(new Error('offline')); await settle() },
  })),
  render: (_, results) => { shown.push(results.map(item => item.email)); box.hidden = !results.length },
  _composeRecipientEmail: value => value,
  _composeRecipientValues: () => [],
  _splitComposeRecipients: value => [value],
  _composeFormFrom: () => null,
  _markComposeDirty() {},
  renderComposeRecipientField() { input.textContent = '' },
})
vm.runInContext(
  slice('var _composeRecipientSuggestTimer', 'function _composeRecipientInitials(')
  + slice('function _hideComposeRecipientSuggestions(', 'function _activeComposeRecipientSuggestion(')
  + slice('function _scheduleComposeRecipientSuggestions(', 'function focusComposeRecipientField(')
  + slice('function finalizeComposeRecipientInput(', 'function handleComposeRecipientKeydown(')
  + '\nvar _renderComposeRecipientSuggestions = render', context)

const settle = () => new Promise(resolve => setImmediate(resolve))
const type = text => { input.textContent = text; context._scheduleComposeRecipientSuggestions(input) }
const wait = () => { const due = timers; timers = timers.map(() => null); due.forEach(run => run && run()) }
const start = () => { timers = []; searches = []; shown = []; box.hidden = true }
const sam = [{email: 'sam.other@example.com'}]

;(async () => {
  // The rest of the address is typed before the search starts.
  start()
  type('sam')
  type('sam@example.com')
  wait()
  assert.equal(searches.length, 0, 'a complete address still started a search')

  // It is typed while the search runs.
  start()
  type('sam')
  wait()
  type('sam@example.com')
  await searches[0].answer(sam)
  assert.deepEqual(shown, [], 'a late list opened under a complete address')

  // Tab or a comma finishes what was typed while the search runs.
  start()
  type('sam')
  wait()
  context.finalizeComposeRecipientInput(input)
  await searches[0].answer(sam)
  assert.deepEqual(shown, [], 'a late list opened after the recipient was added')

  // A name still gets its list, also when an older search fails after it.
  start()
  type('sa')
  wait()
  type('sam')
  wait()
  await searches[1].answer(sam)
  await searches[0].fail()
  assert.deepEqual(shown, [['sam.other@example.com']])
  assert.equal(box.hidden, false, 'the failure of an older search closed the list')
})().catch(error => { console.error(error); process.exitCode = 1 })
