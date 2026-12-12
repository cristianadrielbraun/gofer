const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// passkey-registration.js: the security page's form and the reset page's
// "Add a passkey instead" button make a passkey the same way, the button
// with the reset token typed beside it instead of a signed-in session.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/passkey-registration.js'), 'utf8')

const settle = async () => {
  for (let i = 0; i < 10; i++) await new Promise((resolve) => setTimeout(resolve, 0))
}

function response(ok, payload) {
  return { ok, json: async () => payload }
}

// page runs the script over forms and reset buttons, answering fetches
// from responses in order and making passkeys with create.
function page({ forms = [], resets = [], responses = [], create }) {
  const calls = { fetch: [], create: [], assigned: [] }
  class FormData {
    constructor(form) { this.fields = form.fields }
    [Symbol.iterator]() { return this.fields[Symbol.iterator]() }
  }
  vm.runInNewContext(source, {
    document: {
      readyState: 'complete',
      addEventListener() {},
      querySelectorAll(selector) {
        if (selector === '[data-passkey-registration]') return forms
        if (selector === '[data-passkey-reset]') return resets
        return []
      },
    },
    window: {
      PublicKeyCredential: { parseCreationOptionsFromJSON: (options) => ({ parsed: options }) },
      location: { assign: (url) => calls.assigned.push(url) },
    },
    navigator: {
      credentials: {
        create: async (options) => {
          calls.create.push(options)
          return create()
        },
      },
    },
    fetch: async (url, options) => {
      calls.fetch.push({ url, options })
      return responses.shift()
    },
    goferT: (key) => key,
    URLSearchParams,
    FormData,
    JSON,
  })
  return calls
}

const madePasskey = () => ({ toJSON: () => ({ id: 'new-passkey' }) })

function resetButton(tokenValue) {
  const token = { value: tokenValue, reportValidity() { return this.value !== '' } }
  const status = { textContent: '' }
  const form = {
    elements: { namedItem: (name) => (name === 'token' ? token : null) },
    querySelector: (selector) => (selector === '[data-passkey-status]' ? status : null),
  }
  const button = {
    dataset: { startPath: '/account/redeem/passkey/start', finishPath: '/account/redeem/passkey/finish' },
    form,
    disabled: false,
    addEventListener(name, listener) { if (name === 'click') this.click = listener },
  }
  return { button, status }
}

async function main() {
  // The reset button sends the token alone, then the passkey, and goes where
  // the server says.
  {
    const { button } = resetButton('reset-secret')
    const calls = page({
      resets: [button],
      responses: [
        response(true, { publicKey: { challenge: 'creation-challenge' } }),
        response(true, { redirect: '/account/redeem/complete?with=passkey' }),
      ],
      create: madePasskey,
    })
    button.click()
    await settle()
    assert.equal(calls.fetch.length, 2, 'It starts and finishes')
    const [start, finish] = calls.fetch
    assert.equal(start.url, '/account/redeem/passkey/start')
    assert.equal(start.options.body.toString(), 'token=reset-secret', 'It sends only the token')
    assert.equal(start.options.headers['X-CSRF-Token'], undefined, 'The public page has no CSRF token to send')
    assert.equal(JSON.stringify(calls.create[0]), '{"publicKey":{"parsed":{"challenge":"creation-challenge"}}}', 'The browser gets the server\'s options')
    assert.equal(finish.url, '/account/redeem/passkey/finish')
    assert.equal(finish.options.body, '{"id":"new-passkey"}', 'It sends the passkey the browser made')
    assert.equal(finish.options.headers['X-CSRF-Token'], undefined)
    assert.deepEqual(calls.assigned, ['/account/redeem/complete?with=passkey'], 'It goes to the done page')
  }

  // Without a token it asks for one and sends nothing.
  {
    const { button } = resetButton('')
    const calls = page({ resets: [button], create: madePasskey })
    button.click()
    await settle()
    assert.equal(calls.fetch.length, 0, 'An empty token sends nothing')
    assert.equal(button.disabled, false)
  }

  // A refused token or a cancelled passkey says so and lets them try again.
  {
    const { button, status } = resetButton('used-secret')
    const calls = page({
      resets: [button],
      responses: [response(false, { error: 'That reset token is invalid or no longer active.' })],
      create: madePasskey,
    })
    button.click()
    await settle()
    assert.equal(status.textContent, 'That reset token is invalid or no longer active.', 'The server\'s refusal is shown')
    assert.equal(calls.create.length, 0, 'No passkey is made for a refused token')
    assert.equal(button.disabled, false, 'They can try again')
  }
  {
    const { button, status } = resetButton('reset-secret')
    const calls = page({
      resets: [button],
      responses: [response(true, { publicKey: { challenge: 'creation-challenge' } })],
      create: () => { throw Object.assign(new Error('cancelled'), { name: 'NotAllowedError' }) },
    })
    button.click()
    await settle()
    assert.equal(status.textContent, 'js.settings.passkey.cancelled')
    assert.equal(calls.fetch.length, 1, 'Nothing is sent to finish')
    assert.equal(button.disabled, false)
  }

  // The security page's form still sends its fields and CSRF tokens.
  {
    const status = { textContent: '' }
    const submit = { disabled: false }
    const form = {
      dataset: {
        startPath: '/settings/security/passkeys/start', finishPath: '/settings/security/passkeys/finish',
        startCsrf: 'start-csrf', finishCsrf: 'finish-csrf',
      },
      fields: [['name', 'Work laptop']],
      querySelector: (selector) => (selector === '[data-passkey-status]' ? status : submit),
      addEventListener(name, listener) { if (name === 'submit') this.submit = listener },
    }
    const calls = page({
      forms: [form],
      responses: [response(true, { publicKey: {} }), response(true, {})],
      create: madePasskey,
    })
    let prevented = false
    form.submit({ preventDefault: () => { prevented = true } })
    await settle()
    assert.equal(prevented, true)
    assert.equal(calls.fetch[0].options.body.toString(), 'name=Work+laptop')
    assert.equal(calls.fetch[0].options.headers['X-CSRF-Token'], 'start-csrf')
    assert.equal(calls.fetch[1].options.headers['X-CSRF-Token'], 'finish-csrf')
    assert.deepEqual(calls.assigned, ['/settings/security?passkey_added=1'], 'Without an answer it goes back to the security page')
  }

  console.log('Passkey registration: the reset button sends only the token and goes to the done page; the security form keeps its CSRF tokens.')
}

main().catch((error) => {
  console.error(error)
  process.exit(1)
})
