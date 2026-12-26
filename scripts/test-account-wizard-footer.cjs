const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// The account wizard's buttons: when they change to the next step's, and when
// Cancel, which sits beside them, can't be used.
const source = fs.readFileSync(process.argv[2] || path.join(__dirname, '../assets/js/settings-page.js'), 'utf8')
function between(start, end) {
  const first = source.indexOf(start), last = source.indexOf(end, first)
  assert(first >= 0 && last > first, `${start} is missing`)
  return source.slice(first, last)
}
const footerSource = between('function setWizardFooter(', '// Accounts that send')
const testSource = between('function accountWizardTest(', 'function newAddAccountTest(')

function footerFixture(transitionDuration) {
  const timers = [], footer = {dataset: {}}
  footer.children = ['0', '1', null].map(step => ({
    // The last one is Cancel, which belongs to no step.
    dataset: step === null ? {} : {wizardFooterStep: step, active: String(step === '0')},
    parentElement: footer,
    hasAttribute: name => step !== null && name === 'data-wizard-footer-step',
    classList: {toggle() {}},
    remove() { assert.fail('No button is removed') },
  }))
  const root = {
    id: 'add-account-dialog',
    querySelector: selector => selector === '.account-wizard-card-footer' ? footer : null,
    querySelectorAll: () => footer.children.filter(item => item.dataset.wizardFooterStep),
  }
  const context = vm.createContext({
    _wizardFooterTimers: {},
    window: {clearTimeout() {}, setTimeout: callback => timers.push(callback), getComputedStyle: () => ({transitionDuration})},
  })
  vm.runInContext(footerSource, context)
  return {context, root, footer, timers,
    active: () => footer.children.filter(item => item.dataset.active === 'true').map(item => item.dataset.wizardFooterStep).join()}
}

// With the fade, the old step's buttons stay until they have faded out.
const fading = footerFixture('0.12s')
fading.context.setWizardFooter(fading.root, 1)
assert.equal(fading.active(), '0')
assert.equal(fading.footer.dataset.switching, 'true')
fading.timers.forEach(run => run())
assert.equal(fading.active(), '1')
assert.equal(fading.footer.dataset.switching, 'false')

// Without it (Express on desktops) they change along with the step.
const plain = footerFixture('0s')
plain.context.setWizardFooter(plain.root, 1)
assert.equal(plain.active(), '1')
assert.equal(plain.footer.dataset.switching, 'false')
assert.equal(plain.timers.length, 0)
assert.equal(plain.footer.children[2].dataset.active, undefined, 'Cancel is no step')

// While the account is being created or saved, closing the wizard would not
// stop it, so Cancel is off with the step's own buttons. It comes back when
// that failed, and for the steps that follow once it's done.
const back = {disabled: false}, cancel = {disabled: false}
const testFooter = {
  parentElement: {querySelector: selector => selector === '[data-wizard-cancel]' ? cancel : null},
  querySelector: () => null,
  querySelectorAll: selector => selector === '[data-account-test-action]' ? [back] : [],
}
const testContext = vm.createContext({document: {querySelector: () => testFooter, getElementById: () => null}})
vm.runInContext(testSource, testContext)
const test = testContext.accountWizardTest({footer: 'footer', results: 'results'})
test.saving('Creating account...')
assert.equal(back.disabled, true)
assert.equal(cancel.disabled, true)
test.saveFailed('')
assert.equal(back.disabled, false)
assert.equal(cancel.disabled, false)
test.saving('Creating account...')
test.saved('Account created.')
assert.equal(cancel.disabled, false)
console.log('account wizard footer tests passed')
