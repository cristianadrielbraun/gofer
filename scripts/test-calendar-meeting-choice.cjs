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
  const location = {value: extra.location || ''}, summary = {value: extra.title || ''}
  const anchor = {removeAttribute() { delete anchor.href }}, panel = {hidden: true, querySelector() { return anchor }}
  const row = {
    hidden: false,
    dataset: {calendarMeetingServers: JSON.stringify([...(extra.servers || []), {name: 'Jitsi', address: 'https://meet.jit.si', eventTitle: false, offered: false}])},
    querySelector(selector) { return {'[data-calendar-room-link]': panel, '[data-calendar-meeting-input]': input, '[data-calendar-meeting-choice]': choice, '#calendar-create-meeting': trigger}[selector] },
    querySelectorAll() { return items },
  }
  const options = {querySelector(selector) { return {'[data-calendar-meeting-fixed]': extra.fixed ? {} : null, '[data-calendar-teams-toggle]': toggle}[selector] }}
  const selected = Object.assign(item('source'), {dataset: {calendarSourceProvider: provider}})
  const form = {
    row, input, choice, selected, location, summary, panel, anchor,
    listed() { return items.map(one => one.getAttribute('data-templ-value') + (one.getAttribute('data-disabled') === null ? '' : ' (off)')).join(', ') },
    lists() { return lists },
    setItems(entries) { lists++; items = entries.map(entry => items.find(one => one.getAttribute('data-templ-value') === entry[0]) || item(entry[0])) },
    querySelector(selector) {
      return {'[data-calendar-meeting-row]': row, '[data-calendar-teams-options]': options, '[data-calendar-teams-options] [data-calendar-teams-toggle]': toggle, '[data-calendar-meet-existing]': extra.existing,
        '[name="location"]': location, '[name="summary"]': summary, '[name="source_id"]': {value: 'source'}, '[data-calendar-create-source-select]': {querySelectorAll() { return [selected] }}}[selector]
    },
  }
  return form
}

let current = null
const removals = []
let bytes = 0
const context = vm.createContext({
  URL,
  window: {crypto: {getRandomValues(list) { return list.map(() => bytes++) }}, templ: {select: {setItems(trigger, entries) { current.setItems(entries) }}}},
  toggleCalendarMeetRemoval(toggle) { removals.push(toggle.checked) },
})
loadI18n(context)
vm.runInContext(['calendarOwnMeetingService', 'updateCalendarMeetingChoice', 'setCalendarMeetingChoices', 'chooseCalendarMeeting', 'calendarSelectedSource', 'calendarMeetingServers', 'showCalendarRoomLink', 'calendarRoomsIn', 'newCalendarRoomName', 'calendarRoomLink', 'chooseCalendarRoom', 'renameCalendarRoom'].map(helper).join('\n'), context)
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

// The person's servers: a room is a link in the location, in any calendar.
const work = 'https://meet.example.com', family = 'https://calls.example.org/jitsi'
const server = (address, name, more) => ({address, name, eventTitle: false, offered: true, ...more})
const jitsi = build('caldav', null, {servers: [server(work, 'Work'), server(family, 'Family')], location: 'Room 4', title: 'Lunch'})
show(jitsi)
assert.equal(jitsi.row.hidden, false)
assert.equal(jitsi.listed(), ['none', work, family].join(', '), 'Servers are listed in the order they were added')
assert.equal(jitsi.panel.hidden, true)
choose(jitsi, work)
const made1 = jitsi.location.value
assert.match(made1, /^Room 4, https:\/\/meet\.example\.com\/[a-z2-9]{16}$/, 'The room goes after the place, without the title unless asked for')
assert.equal(jitsi.input.value, work)
assert.equal(jitsi.panel.hidden, false)
assert.equal('Room 4, ' + jitsi.anchor.href, made1)
jitsi.location.value = made1 + ', second floor'
choose(jitsi, family)
assert.match(jitsi.location.value, /^Room 4, https:\/\/calls\.example\.org\/jitsi\/[a-z2-9]{16}, second floor$/, 'Another server\'s room takes the place of the first one')
assert.equal(jitsi.input.value, family)
assert.notEqual(jitsi.anchor.href.slice(-16), made1.slice(-16), 'Each server gets a room of its own')
choose(jitsi, work)
assert.equal(jitsi.location.value, made1 + ', second floor', 'Back on the first server, it is the same room')
choose(jitsi, 'none')
assert.equal(jitsi.location.value, 'Room 4, second floor', 'Only the link is taken out')
assert.equal(jitsi.input.value, 'none')
assert.equal(jitsi.panel.hidden, true)
choose(jitsi, work)
assert.equal(jitsi.location.value.slice(-16), made1.slice(-16), 'Turned back on, it is the same room')
jitsi.location.value = ''
show(jitsi)
assert.equal(jitsi.input.value, 'none', 'Erasing the link by hand turns the meeting off')

const titled = build('caldav', null, {servers: [server(work, 'Work', {eventTitle: true}), server(family, 'Family')], title: '  Café & Kuchen: Übersicht! '})
choose(titled, work)
assert.match(titled.location.value, /^https:\/\/meet\.example\.com\/cafe-kuchen-ubersicht-[a-z2-9]{16}$/)
const room = titled.location.value.slice(-16)
titled.summary.value = 'Lunch on Friday?'
context.renameCalendarRoom(titled)
assert.equal(titled.location.value, work + '/lunch-on-friday-' + room, 'The name follows the title while the event is being made')
titled.summary.value = '午餐'
context.renameCalendarRoom(titled)
assert.equal(titled.location.value, work + '/' + room, 'A title without plain letters leaves the random part')
choose(titled, family)
titled.summary.value = 'Lunch'
context.renameCalendarRoom(titled)
assert.match(titled.location.value, /^https:\/\/calls\.example\.org\/jitsi\/[a-z2-9]{16}$/, 'Each server says whether its rooms hold the title')

const saved = build('caldav', null, {servers: [server(work, 'Work', {eventTitle: true})], title: 'Lunch', location: 'Room 4, https://meet.example.com/breakfast-abc'})
show(saved)
assert.equal(saved.input.value, work)
context.renameCalendarRoom(saved)
assert.equal(saved.location.value, 'Room 4, https://meet.example.com/breakfast-abc', 'A saved event keeps its room')
choose(saved, 'none')
assert.equal(saved.location.value, 'Room 4')
context.renameCalendarRoom(saved)
choose(saved, work)
assert.equal(saved.location.value, 'Room 4, https://meet.example.com/breakfast-abc', 'Guests may have the room already, so it comes back')

const elsewhere = build('caldav', null, {servers: [server(work, 'Work')], location: 'https://meet.jit.si/lunch-abc'})
show(elsewhere)
assert.equal(elsewhere.listed(), ['none', work, 'https://meet.jit.si'].join(', '), 'A room on a server that isn\'t offered can stay')
assert.equal(elsewhere.input.value, 'https://meet.jit.si')
choose(elsewhere, work)
assert.match(elsewhere.location.value, /^https:\/\/meet\.example\.com\/[a-z2-9]{16}$/)
choose(elsewhere, 'https://meet.jit.si')
assert.equal(elsewhere.location.value, 'https://meet.jit.si/lunch-abc', 'or be chosen back')

const notOffered = build('caldav', null, {servers: [server(work, 'Work', {offered: false})], location: work + '/lunch-abc'})
show(notOffered)
assert.equal(notOffered.row.hidden, true, 'With no server offered there is nothing to choose')

const meetToggle = available(false), both = build('gmail', meetToggle, {servers: [server(work, 'Work')]})
show(both)
assert.equal(both.listed(), 'none, google-meet, ' + work)
choose(both, work)
assert.equal(meetToggle.checked, false)
choose(both, 'google-meet')
assert.equal(meetToggle.checked, true)
assert.equal(both.location.value, '', 'Choosing one service turns the other off')
choose(both, work)
assert.equal(meetToggle.checked, false)
assert.equal(both.input.value, work)

const twice = build('caldav', null, {servers: [server(work, 'Work')], location: work + '/one, ' + work + '/two'})
choose(twice, 'none')
assert.equal(twice.location.value, '', 'No meeting takes every room out')

const servers = [server(work, 'Work'), server(work + '/team', 'Team'), {address: 'https://meet.jit.si', name: 'Jitsi'}]
for (const [link, name] of [
  [work + '/lunch', 'Work'], [work + '/other/lunch', 'Work'], [work + '/team/lunch', 'Team'], [work + '/team', 'Work'], ['https://meet.jit.si/lunch', 'Jitsi'], [work + '/lunch.', 'Work'],
  [work + '/'], [work + '/static/close.html'], [work + '/config.js'], [work + '/a/b/c'], ['http://meet.example.com/lunch'],
  ['https://meet.example.com.example.net/lunch'], ['https://meet.example.com:8443/lunch'],
]) assert.equal(context.calendarRoomsIn('At ' + link, servers)[0]?.server.name, name, link)
assert.equal(context.calendarRoomsIn('https://calls.example.org/blog/lunch', [server(family, 'Family')]).length, 0)

console.log('Online meeting dropdown checks passed')
