// Checks components/baseui/lifecycle.js: init and destroy run exactly once
// for each part as it enters and leaves the page, portaled parts live as long
// as their owner, and a change only searches the nodes it added.
//
// Run with a path to check another copy, such as shadcn-templ's original:
//   node scripts/test-component-lifecycle.cjs path/to/lifecycle.js
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const file = process.argv[2] || path.join(__dirname, '../components/baseui/lifecycle.js')
const source = fs.readFileSync(file, 'utf8')

// A small DOM: elements with attributes and children, attribute selectors
// ("[data-x]", ":scope > [data-x]"), and a MutationObserver that reports
// added and removed nodes after the current task, as browsers do.
let observer = null
let pending = []
let documentSearches = 0

function queue(record) {
  if (!observer) return
  pending.push(record)
}

function matchesSimple(el, selector) {
  const m = /^\[([\w-]+)\]$/.exec(selector)
  if (!m) throw new Error('unsupported selector ' + selector)
  return el.attributes.has(m[1])
}

class Element {
  constructor(attrs = []) {
    this.nodeType = 1
    this.attributes = new Set(attrs)
    this.children = []
    this.parentElement = null
  }
  get isConnected() {
    let node = this
    while (node.parentElement) node = node.parentElement
    return node === documentElement
  }
  hasAttribute(name) { return this.attributes.has(name) }
  matches(selector) { return matchesSimple(this, selector) }
  contains(other) {
    for (let node = other; node; node = node.parentElement) if (node === this) return true
    return false
  }
  descendants() {
    const out = []
    for (const child of this.children) out.push(child, ...child.descendants())
    return out
  }
  querySelectorAll(selector) { return this.descendants().filter((el) => matchesSimple(el, selector)) }
  querySelector(selector) {
    const scoped = /^:scope > (.+)$/.exec(selector)
    if (scoped) return this.children.find((el) => matchesSimple(el, scoped[1])) || null
    return this.querySelectorAll(selector)[0] || null
  }
  appendChild(child) {
    if (child.parentElement) child.remove()
    child.parentElement = this
    this.children.push(child)
    queue({ addedNodes: [child], removedNodes: [] })
    return child
  }
  remove() {
    const parent = this.parentElement
    if (!parent) return
    parent.children.splice(parent.children.indexOf(this), 1)
    this.parentElement = null
    queue({ addedNodes: [], removedNodes: [this] })
  }
}

const documentElement = new Element()
const body = documentElement.appendChild(new Element())
const document = {
  readyState: 'complete',
  documentElement,
  body,
  addEventListener() {},
  querySelectorAll(selector) {
    documentSearches++
    return documentElement.querySelectorAll(selector)
  },
}

class MutationObserver {
  constructor(callback) { this.callback = callback }
  observe() { observer = this }
}

async function settle() {
  await new Promise((resolve) => setImmediate(resolve))
  if (!pending.length) return
  const records = pending
  pending = []
  observer.callback(records)
}

const window = {}
vm.runInContext(source, vm.createContext({ window, document, MutationObserver }))
const { register } = window.templ.lifecycle

const log = []
function track(name, selector) {
  const counts = new Map()
  register(selector, {
    init(el) { counts.set(el, (counts.get(el) || 0) + 1); log.push(['init', name, el]) },
    destroy(el) { counts.set(el, (counts.get(el) || 0) - 1); log.push(['destroy', name, el]) },
  })
  return counts
}
const events = (kind, name) => log.filter((entry) => entry[0] === kind && entry[1] === name).map((entry) => entry[2])

async function main() {
  // Parts already on the page mount when the component registers.
  const early = body.appendChild(new Element(['data-part']))
  await settle()
  const parts = track('part', '[data-part]')
  track('other', '[data-other]')
  assert.deepEqual(events('init', 'part'), [early])

  // A nested subtree mounts each of its parts once, the root included.
  log.length = 0
  const root = new Element(['data-part'])
  const middle = root.appendChild(new Element())
  const inner = middle.appendChild(new Element(['data-part']))
  const otherInside = middle.appendChild(new Element(['data-other']))
  body.appendChild(root)
  documentSearches = 0
  await settle()
  assert.deepEqual(new Set(events('init', 'part')), new Set([root, inner]))
  assert.equal(events('init', 'part').length, 2, 'each part mounts once')
  assert.deepEqual(events('init', 'other'), [otherInside])
  const searches = documentSearches

  // Moving a part within the page keeps it mounted.
  log.length = 0
  const elsewhere = body.appendChild(new Element())
  elsewhere.appendChild(root)
  await settle()
  assert.deepEqual(log, [], 'a move neither destroys nor inits')

  // Removing a subtree unmounts each of its parts once.
  root.remove()
  await settle()
  assert.deepEqual(new Set(events('destroy', 'part')), new Set([root, inner]))
  assert.equal(events('destroy', 'part').length, 2)
  assert.deepEqual(events('destroy', 'other'), [otherInside])
  assert.equal(parts.get(root), 0)
  assert.equal(parts.get(inner), 0)

  // Added and removed again before the observer runs: nothing happens.
  log.length = 0
  const flash = body.appendChild(new Element(['data-part']))
  flash.remove()
  await settle()
  assert.deepEqual(log, [])

  // A portaled part lives as long as its owner, wherever it was moved.
  log.length = 0
  const owner = body.appendChild(new Element())
  const portal = owner.appendChild(new Element(['data-base-ui-portal']))
  const popup = portal.appendChild(new Element(['data-part']))
  await settle()
  assert.deepEqual(events('init', 'part'), [popup])
  portal._templPortalOwner = owner
  body.appendChild(portal)
  await settle()
  assert.equal(events('init', 'part').length, 1, 'portaling does not remount')
  assert.equal(events('destroy', 'part').length, 0)

  owner.remove()
  await settle()
  assert.deepEqual(events('destroy', 'part'), [popup], 'the owner leaving unmounts the portaled part')

  body.appendChild(owner)
  await settle()
  assert.deepEqual(events('init', 'part'), [popup, popup], 'the owner coming back mounts it again')

  // A re-render that declares a new portal node in the owner unmounts the
  // one portaled before and mounts the new one.
  log.length = 0
  const fresh = owner.appendChild(new Element(['data-base-ui-portal']))
  const freshPopup = fresh.appendChild(new Element(['data-part']))
  await settle()
  assert.deepEqual(events('destroy', 'part'), [popup])
  assert.deepEqual(events('init', 'part'), [freshPopup])

  assert.equal(searches, 0, 'a change must not search the whole document; it did ' + searches + ' times')
  console.log('component lifecycle ok')
}

main().catch((error) => {
  console.error(error)
  process.exitCode = 1
})
