// The Online meeting dropdown of the event form: what it lists for each
// calendar, and what choosing a service turns on and off.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
function helper(name) {
  const start = source.indexOf('function ' + name + '('), end = source.indexOf('\n}', start)
  assert(start > 0 && end > start, 'Missing helper ' + name)
  return source.slice(start, end + 2)
}

function item(value) {
  const attrs = {'data-templ-value': value}
  return {
    getAttribute(name) { return name in attrs ? attrs[name] : null },
    setAttribute(name, to) { attrs[name] = to },
    removeAttribute(name) { delete attrs[name] },
    toggleAttribute(name, on) { if (on) attrs[name] = ''; else delete attrs[name] },
  }
}

// An event form with one calendar of provider, whose own service has the
// checkbox toggle.
function build(provider, toggle, extra = {}) {
  const input = {value: 'none'}, choice = {hidden: false}, trigger = {}
  let items = [item('none')], lists = 0
  const row = {
    hidden: false,
    querySelector(selector) { return {'[data-calendar-meeting-input]': input, '[data-calendar-meeting-choice]': choice, '#calendar-create-meeting': trigger}[selector] },
    querySelectorAll() { return items },
  }
  const options = {querySelector(selector) { return {'[data-calendar-meeting-fixed]': extra.fixed ? {} : null, '[data-calendar-teams-toggle]': toggle}[selector] }}
  const selected = Object.assign(item('source'), {dataset: {calendarSourceProvider: provider}})
  const form = {
    row, input, choice, selected,
    listed() { return items.map(one => one.getAttribute('data-templ-value') + (one.getAttribute('data-disabled') === null ? '' : ' (off)')).join(', ') },
    lists() { return lists },
    setItems(entries) { lists++; items = entries.map(entry => items.find(one => one.getAttribute('data-templ-value') === entry[0]) || item(entry[0])) },
    querySelector(selector) {
      return {'[data-calendar-meeting-row]': row, '[data-calendar-teams-options]': options, '[data-calendar-teams-options] [data-calendar-teams-toggle]': toggle, '[data-calendar-meet-existing]': extra.existing,
        '[name="source_id"]': {value: 'source'}, '[data-calendar-create-source-select]': {querySelectorAll() { return [selected] }}}[selector]
    },
  }
  return form
}

let current = null
const removals = []
const context = vm.createContext({
  window: {templ: {select: {setItems(trigger, entries) { current.setItems(entries) }}}},
  toggleCalendarMeetRemoval(toggle) { removals.push(toggle.checked) },
})
loadI18n(context)
vm.runInContext(['calendarOwnMeetingService', 'updateCalendarMeetingChoice', 'setCalendarMeetingChoices', 'chooseCalendarMeeting', 'calendarSelectedSource'].map(helper).join('\n'), context)
function show(form) { current = form; context.updateCalendarMeetingChoice(form, form.selected) }
function choose(form, service) { form.input.value = service; context.chooseCalendarMeeting(form, service); show(form) }
const available = checked => ({checked, dataset: {calendarTeamsAvailable: 'true'}})
const unavailable = () => ({checked: false, dataset: {calendarTeamsAvailable: 'false'}})

for (const [provider, service] of [['gmail', 'google-meet'], ['outlook', 'teams']]) {
  const toggle = available(false), form = build(provider, toggle)
  show(form)
  assert.equal(form.listed(), 'none, ' + service)
  assert.equal(form.input.value, 'none')
  choose(form, service)
  assert.equal(toggle.checked, true, 'Choosing the service turns its meeting on')
  assert.equal(form.input.value, service)
  const lists = form.lists()
  show(form)
  assert.equal(form.lists(), lists, 'Other changes to the form leave the list alone')
  choose(form, 'none')
  assert.equal(toggle.checked, false)
  assert.equal(form.input.value, 'none')
}

const checking = build('gmail', unavailable())
show(checking)
assert.equal(checking.listed(), 'none, google-meet (off)', 'A service that can\'t be used is listed but can\'t be chosen')
assert.equal(checking.row.hidden, false)

const other = build('caldav', null)
show(other)
assert.equal(other.row.hidden, true, 'Without a service there is nothing to choose')

const made = build('outlook', available(true), {fixed: true})
show(made)
assert.equal(made.row.hidden, false)
assert.equal(made.choice.hidden, true, 'A Teams meeting that exists has its own switch')

const existing = build('gmail', available(true), {existing: {}})
show(existing)
assert.equal(existing.input.value, 'google-meet')
choose(existing, 'google-meet')
assert.deepEqual(removals, [], 'Choosing what is already on changes nothing')
choose(existing, 'none')
choose(existing, 'google-meet')
assert.deepEqual(removals, [false, true], 'An existing Meet link is removed on save, or kept again')

console.log('Online meeting dropdown checks passed')
