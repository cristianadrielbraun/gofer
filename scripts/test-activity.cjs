const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// activity.js: requests a page makes while the person has left it alone
// are marked, so they don't keep the session from idling. Requests that
// follow something the person did aren't.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/activity.js'), 'utf8')

// run loads the script and returns the page with the fetch it installed.
function run() {
  const listeners = {}
  const fetched = []
  const clock = { now: 1_000_000 }
  const window = {
    location: { href: 'https://gofer.example/mail/inbox', origin: 'https://gofer.example' },
    fetch(input, init) {
      fetched.push({ input, init })
      return Promise.resolve('answered')
    },
  }
  vm.runInNewContext(source, {
    document: {
      addEventListener(type, listener, options) {
        ;(listeners[type] = listeners[type] || []).push({ listener, options })
      },
    },
    window,
    Date: { now: () => clock.now },
    URL,
    Headers,
  })
  const fire = (type, event = {}) => {
    for (const { listener } of listeners[type] || []) listener(event)
    return event
  }
  return {
    clock,
    fetched,
    listeners,
    fetch: (...args) => window.fetch(...args),
    fire,
    htmxHeaders: () => fire('htmx:configRequest', { detail: { headers: {} } }).detail.headers,
  }
}

function marked(request) {
  const headers = request.init && request.init.headers
  return Boolean(headers && typeof headers.get === 'function' && headers.get('X-Gofer-Background') === '1')
}

async function main() {
  const tab = run()

  // What the person does is watched before anything else on the page sees
  // it, without slowing scrolling down.
  for (const type of ['pointerdown', 'keydown', 'wheel', 'touchstart']) {
    assert.ok(tab.listeners[type], type)
    assert.equal(JSON.stringify(tab.listeners[type][0].options), JSON.stringify({ capture: true, passive: true }))
  }

  // Right after the page loads, its requests are the person's.
  assert.deepEqual(tab.htmxHeaders(), {})
  assert.equal(await tab.fetch('/api/folders'), 'answered')
  assert.equal(tab.fetched.length, 1)
  assert.equal(tab.fetched[0].init, undefined)

  // A minute later with nothing done, they're the page's own.
  tab.clock.now += 61 * 1000
  assert.deepEqual(tab.htmxHeaders(), { 'X-Gofer-Background': '1' })
  await tab.fetch('/api/folders', { method: 'POST', headers: { 'X-CSRF-Token': 'csrf-value' }, body: 'a=1' })
  let sent = tab.fetched.at(-1)
  assert.ok(marked(sent))
  assert.equal(sent.init.headers.get('X-CSRF-Token'), 'csrf-value')
  assert.equal(sent.init.method, 'POST')
  assert.equal(sent.init.body, 'a=1')
  await tab.fetch('https://gofer.example/api/events/state')
  assert.ok(marked(tab.fetched.at(-1)))
  // A request object keeps its own headers.
  const request = { url: 'https://gofer.example/api/calendar', headers: new Headers({ Accept: 'application/json' }) }
  await tab.fetch(request)
  sent = tab.fetched.at(-1)
  assert.equal(sent.input, request)
  assert.ok(marked(sent))
  assert.equal(sent.init.headers.get('Accept'), 'application/json')

  // Another site's address hears nothing about it.
  const elsewhere = { mode: 'cors' }
  await tab.fetch('https://avatars.example/alex.png', elsewhere)
  sent = tab.fetched.at(-1)
  assert.equal(sent.init, elsewhere)
  assert.equal(sent.init.headers, undefined)

  // Anything the person does makes the next requests theirs again.
  for (const type of ['pointerdown', 'keydown', 'wheel', 'touchstart']) {
    tab.clock.now += 61 * 1000
    tab.fire(type)
    tab.clock.now += 30 * 1000
    assert.deepEqual(tab.htmxHeaders(), {}, type)
    await tab.fetch('/api/folders')
    assert.equal(marked(tab.fetched.at(-1)), false, type)
  }

  console.log('activity tests passed')
}

main().catch((error) => {
  console.error(error)
  process.exit(1)
})
