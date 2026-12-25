const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// The add account wizard's steps for mail: Next, Enter and the sidebar go on
// when the account has what it needs, and otherwise show the field that is
// missing, on the step it is on.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/settings-page.js'), 'utf8')
function between(start, end) {
  const first = source.indexOf(start), last = source.indexOf(end, first)
  assert(first >= 0 && last > first, `${start} is missing`)
  return source.slice(first, last)
}
const wizardSource = between('function wizardSkipSending(', 'function addStepContentReady(')

function fixture({slide = '0.3s', service = ''} = {}) {
  const log = [], timers = [], listeners = {}
  let now = 1000
  const field = (name, step, value) => ({
    name, value, willValidate: true, offsetParent: {},
    get validity() { return {valid: !!this.value} },
    closest: selector => selector === '[data-wizard-step]' ? {dataset: {wizardStep: String(step)}} : null,
    matches: selector => selector === '#account-form input',
    reportValidity() { log.push('missing ' + name) },
    focus() { log.push('focus ' + name) },
    blur() {},
  })
  const fields = {
    email: field('email', 0, 'alex@example.com'), imap: field('imap', 1, 'imap.example.com'),
    password: field('password', 1, 'invented'), smtp: field('smtp', 2, 'smtp.example.com'),
  }
  // Buttons and hidden fields are never missing.
  const form = {elements: [{willValidate: false}, ...Object.values(fields)]}
  const track = {style: {}}, root = {dataset: service ? {mailService: service} : {}, querySelectorAll: () => []}
  const context = vm.createContext({
    _wizStep: 0,
    Date: {now: () => now},
    window: {clearTimeout: id => { timers[id - 1] = null }, setTimeout: (run, wait) => timers.push({run, wait}), getComputedStyle: () => ({transitionDuration: slide})},
    document: {
      getElementById: id => ({'account-form': form, 'wizard-track': track, 'add-account-dialog': root})[id],
      querySelectorAll: selector => Object.values(fields).filter(f => selector.includes(`"${f.closest('[data-wizard-step]').dataset.wizardStep}"`)),
      addEventListener: (type, run) => { listeners[type] = run },
    },
    syncAddContactStep() {}, setWizardFooter() {},
    addAccountCreated: () => false,
    addAccountTest: {run: () => log.push('test')},
  })
  vm.runInContext(wizardSource, context)
  const done = () => { const got = log.splice(0); return [context._wizStep, ...got] }
  return {
    context, fields, done,
    // The steps have stopped sliding.
    settle() { now += 1000; timers.splice(0).forEach(timer => timer && timer.run()) },
    enter(target) {
      let prevented = false
      listeners.keydown({key: 'Enter', target, preventDefault: () => { prevented = true }})
      return prevented
    },
  }
}

// Next stays on a step that misses something and says what.
const next = fixture()
next.fields.password.value = ''
next.context.wizardNext(1)
assert.deepEqual(next.done(), [1])
next.settle()
next.context.wizardNext(2)
assert.deepEqual(next.done(), [1, 'missing password'])
next.fields.password.value = 'invented'
next.context.wizardNext(2)
next.settle()
next.context.wizardNext(3)
assert.deepEqual(next.done(), [3, 'test'])

// The sidebar's test step opens the step that misses something, and the field
// is shown once that step has slid in. One click never shows it twice.
const sidebar = fixture()
sidebar.fields.password.value = ''
sidebar.context.wizardGo(2)
sidebar.settle()
sidebar.context.wizardGo(3)
sidebar.context.wizardGo(3)
assert.deepEqual(sidebar.done(), [1])
sidebar.settle()
assert.deepEqual(sidebar.done(), [1, 'missing password'])
// Moving on before that leaves the field alone.
sidebar.context.wizardGo(2)
sidebar.settle()
sidebar.context.wizardGo(3)
sidebar.context.wizardGo(0)
sidebar.settle()
assert.deepEqual(sidebar.done(), [0])

// Express turns the page at once, so the field is shown at once too.
const plain = fixture({slide: '0s'})
plain.fields.email.value = ''
plain.context.wizardGo(3)
assert.deepEqual(plain.done(), [0, 'missing email'])

// Enter goes on like Next, to the next step's first field, and never creates
// the account from here, which is what the browser would do with it.
const enter = fixture()
assert.equal(enter.enter(enter.fields.email), true)
enter.settle()
assert.deepEqual(enter.done(), [1, 'focus imap'])
enter.fields.password.value = ''
assert.equal(enter.enter(enter.fields.imap), true)
assert.deepEqual(enter.done(), [1, 'missing password'])

// iCloud and JMAP accounts have no sending step.
const icloud = fixture({service: 'icloud'})
icloud.context.wizardGo(1)
icloud.settle()
icloud.context.wizardNext(2)
assert.deepEqual(icloud.done(), [3, 'test'])
console.log('account wizard next tests passed')
