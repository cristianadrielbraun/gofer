const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const nav = fs.readFileSync(path.join(__dirname, '../assets/js/mobile-nav.js'), 'utf8')
const appRoot = process.argv[2] || path.join(__dirname, '..')
const app = fs.readFileSync(path.join(appRoot, 'assets/js/app.js'), 'utf8')
const closeStart = app.indexOf('function setMailViewEmpty()')
const closeEnd = app.indexOf('function setMailViewEmptyNow()', closeStart)
assert.ok(closeStart >= 0 && closeEnd > closeStart)

function animation(animationName) {
  let finish, cancel
  const finished = new Promise((resolve, reject) => { finish = resolve; cancel = reject })
  return { animationName, finished, finish, cancel }
}

function readerFixture({ reducedMotion = false, slide = true, contacts = false } = {}) {
  const attrs = new Map()
  const root = {
    hasAttribute: name => attrs.has(name),
    getAttribute: name => attrs.get(name) ?? null,
    setAttribute: (name, value) => attrs.set(name, value),
    removeAttribute: name => attrs.delete(name),
  }
  const motion = animation('pane-push-out')
  const descendantMotion = animation('animate-pulse')
  const content = { busy: false, hasAttribute(name) { return name === 'aria-busy' && this.busy } }
  const reader = {
    id: 'mail-view',
    isConnected: true,
    firstElementChild: content,
    querySelector: () => reader.firstElementChild,
    getAnimations: () => slide ? [descendantMotion, motion] : [],
  }
  let observe
  let timers = 0
  let clears = 0
  const context = vm.createContext({
    window: {
      matchMedia: query => ({
        matches: reducedMotion && query === '(prefers-reduced-motion: reduce)',
        addEventListener() {},
      }),
      addEventListener() {},
    },
    document: {
      documentElement: root,
      body: {},
      addEventListener() {},
      getElementById: id => id === 'mail-list-scroll' && !contacts ? {} : null,
      querySelector: query => query.endsWith(':not([data-mail-view-empty])') ? reader.firstElementChild : reader,
    },
    MutationObserver: class {
      constructor(callback) { observe = callback }
      observe() {}
    },
    requestAnimationFrame: () => 1,
    setTimeout: () => { timers++; return timers },
    clearTimeout() {},
    setMailViewEmptyNow() { clears++; reader.firstElementChild = null },
  })
  vm.runInContext(nav, context)
  vm.runInContext(app.slice(closeStart, closeEnd), context)
  observe()
  return {
    reader, content, motion, descendantMotion, observe,
    close: context.setMailViewEmpty,
    get phase() { return attrs.get('data-pane-anim') },
    get clears() { return clears },
    get timers() { return timers },
  }
}

async function run() {
  const ordinary = readerFixture()
  ordinary.close()
  ordinary.close()
  assert.equal(ordinary.phase, 'closing')
  assert.equal(ordinary.reader.firstElementChild, ordinary.content, 'retain the body during the slide')
  ordinary.descendantMotion.finish()
  await Promise.resolve()
  assert.equal(ordinary.clears, 0, 'unrelated animations cannot finish the close')
  ordinary.motion.finish()
  await Promise.resolve()
  assert.equal(ordinary.clears, 1, 'clear once after the reader has left')
  ordinary.observe()
  assert.equal(ordinary.phase, undefined, 'the list does not animate a second time')
  assert.equal(ordinary.timers, 0, 'mobile close does not depend on timers')

  const replaced = readerFixture()
  replaced.close()
  const newContent = {}
  replaced.reader.firstElementChild = newContent
  replaced.observe()
  assert.equal(replaced.phase, undefined, 'replacement leaves closing state immediately')
  replaced.motion.cancel()
  await Promise.resolve()
  assert.equal(replaced.reader.firstElementChild, newContent, 'past navigation cannot clear the new reader')

  const reopening = readerFixture()
  reopening.close()
  reopening.content.busy = true
  reopening.observe()
  reopening.motion.finish()
  await Promise.resolve()
  assert.equal(reopening.phase, undefined)
  assert.equal(reopening.clears, 0, 'a new request reusing the reader cancels its old close')

  const contacts = readerFixture({ contacts: true })
  contacts.close()
  assert.equal(contacts.clears, 0, 'Contacts retains the details during the slide')
  contacts.motion.finish()
  await Promise.resolve()
  assert.equal(contacts.clears, 1, 'Contacts clears once the slide has ended')
  assert.equal(contacts.timers, 0, 'Contacts closes like Mail, without timers')

  const cancelled = readerFixture()
  cancelled.close()
  cancelled.motion.cancel()
  await Promise.resolve()
  assert.equal(cancelled.clears, 1, 'a cancelled animation still completes the close')
  assert.equal(cancelled.phase, undefined)

  for (const options of [{ reducedMotion: true }, { slide: false }]) {
    const immediate = readerFixture(options)
    immediate.close()
    assert.equal(immediate.clears, 1, 'the reader closes immediately without motion')
    assert.equal(immediate.phase, undefined)
    assert.equal(immediate.timers, 0)
  }
  console.log('Mobile Back transition tests passed')
}

run().catch(error => { console.error(error); process.exitCode = 1 })
