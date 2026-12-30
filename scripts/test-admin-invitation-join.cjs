const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// How an invited person joins: which fields show, the approved server of the
// typed domain, and the suggested Gofer username (admin.js).
const source = fs.readFileSync(path.join(__dirname, '../assets/js/admin.js'), 'utf8')
const start = source.indexOf('// How an invited person joins')
const end = source.indexOf('\n})()', start) + 5
assert(start > 0 && end > start, 'Missing the join hook')

const listeners = {}
vm.runInNewContext(source.slice(start, end), {
  document: { addEventListener(name, callback) { listeners[name] = callback } },
})

function element(attributes, value) {
  return {
    attributes, value: value || '', hidden: false, required: false,
    getAttribute(name) { return name in this.attributes ? this.attributes[name] : null },
    setAttribute(name, text) { this.attributes[name] = text },
    removeAttribute(name) { delete this.attributes[name] },
    matches(selector) { return selector.slice(1, -1) in this.attributes },
    closest(selector) { assert.equal(selector, 'form'); return this.form },
  }
}

function dialog(withUsername) {
  const parts = {
    choice: element({ 'data-admin-invitation-join': '' }, 'link'),
    link: element({ 'data-admin-invitation-join-when': 'link' }),
    mail: element({ 'data-admin-invitation-join-when': 'mail' }),
    address: element({ 'data-admin-invitation-address': '' }),
    error: element({ 'data-admin-invitation-address-error': '' }),
    com: element({ 'data-admin-invitation-mail-server': 'example.com' }),
    org: element({ 'data-admin-invitation-mail-server': 'example.org' }),
    none: element({ 'data-admin-invitation-no-mail-server': '' }),
    domains: element({ 'data-admin-invitation-mail-domains': '' }),
  }
  if (withUsername) parts.username = element({ 'data-admin-invitation-username': '' })
  const all = Object.values(parts)
  const form = {
    querySelectorAll(selector) { return all.filter((part) => part.matches(selector)) },
    querySelector(selector) { return this.querySelectorAll(selector)[0] || null },
  }
  all.forEach((part) => { part.form = form })
  parts.type = (address) => {
    parts.address.value = address
    listeners.input({ target: parts.address })
  }
  parts.choose = (way) => {
    parts.choice.value = way
    listeners.change({ target: parts.choice })
  }
  return parts
}

const invite = dialog(true)
invite.choose('mail')
assert.deepEqual([invite.mail.hidden, invite.link.hidden, invite.address.required], [false, true, true], 'The mail account needs an address')
invite.choose('link')
assert.deepEqual([invite.mail.hidden, invite.link.hidden, invite.address.required], [true, false, false], 'A hidden address must not stop the form')

invite.choose('mail')
invite.type('dana.ruiz')
assert.deepEqual([invite.com.hidden, invite.org.hidden, invite.none.hidden, invite.domains.hidden], [true, true, true, false])
assert.equal(invite.username.value, 'dana.ruiz')
invite.type('dana.ruiz@exam')
assert.equal(invite.none.hidden, true, 'A domain that is still being typed is not called wrong')
invite.type('Dana.Ruiz+work@Example.com ')
assert.deepEqual([invite.com.hidden, invite.org.hidden, invite.none.hidden, invite.domains.hidden], [false, true, true, true])
assert.equal(invite.username.value, 'dana.ruiz', 'The username follows the address')
invite.type('dana@example.net')
listeners.change({ target: invite.address })
assert.deepEqual([invite.com.hidden, invite.none.hidden, invite.domains.hidden], [true, false, false], 'A finished domain without a server says so')

invite.username.value = 'dana'
invite.type('someone@example.org')
assert.equal(invite.org.hidden, false)
assert.equal(invite.username.value, 'someone', 'A username equal to the suggestion still follows')
invite.username.value = 'dana.r'
invite.type('else@example.org')
assert.equal(invite.username.value, 'dana.r', 'A username someone typed stays')

const change = dialog(false)
change.address.attributes['aria-invalid'] = 'true'
change.type('dana@example.com')
assert.equal(change.error.hidden, true, 'The old error goes once the address changes')
assert.equal(change.address.getAttribute('aria-invalid'), null)

listeners.change({ target: null })
listeners.input({ target: element({}, 'elsewhere') })

console.log('Invitation: fields, approved server and suggested username follow the choice and the address.')
