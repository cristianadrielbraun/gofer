// The "Send invitations from" row of the event form: which account's row is
// shown, and that only that one is sent.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
function helper(name) {
  const start = source.indexOf('function ' + name + '('), end = source.indexOf('\n}', start)
  assert(start > 0 && end > start, 'Missing helper ' + name)
  return source.slice(start, end + 2)
}
const context = vm.createContext({})
vm.runInContext(helper('updateCalendarFromChoice'), context)

function row(account, fixed = false) {
  const input = {disabled: true}, trigger = {disabled: false}
  return {hidden: true, input, trigger, dataset: {calendarFromRow: account, calendarFromFixed: String(fixed)},
    querySelector(selector) { return {'[name="from"]': input, '.select-trigger': trigger}[selector] }}
}
function update(rows, guests, account, locked = false) {
  const form = {querySelector(selector) { return selector === '[name="guests"]' ? {value: guests} : null }, querySelectorAll() { return rows }}
  context.updateCalendarFromChoice(form, account === undefined ? undefined : {dataset: {calendarSourceFrom: account}}, locked)
  return rows.map(one => (one.hidden ? 'hidden' : 'shown') + (one.input.disabled ? '' : ' sent') + (one.trigger.disabled ? ' off' : '')).join(', ')
}

const rows = [row('home'), row('work')]
assert.equal(update(rows, '', 'home'), 'hidden, hidden', 'Nobody is invited yet')
assert.equal(update(rows, '  ', 'home'), 'hidden, hidden')
assert.equal(update(rows, 'alex@example.com', 'home'), 'shown sent, hidden')
assert.equal(update(rows, 'alex@example.com', 'work'), 'hidden, shown sent', 'Another calendar has its own account\'s addresses')
assert.equal(update(rows, 'alex@example.com', ''), 'hidden, hidden', 'Google, Outlook and accounts with one address have no choice')
assert.equal(update(rows, 'alex@example.com', undefined), 'hidden, hidden', 'No calendar chosen')
assert.equal(update(rows, 'alex@example.com', 'work', true), 'hidden off, shown off', 'Nothing changes while the event is being saved')
assert.equal(update(rows, '', 'work'), 'hidden, hidden', 'The last guest was removed')
assert.equal(update([row('home', true)], 'alex@example.com', 'home'), 'shown off', 'An event keeps its organizer')
console.log('Calendar From row: shown with guests, one per account, only the shown one sent, organizer fixed.')
