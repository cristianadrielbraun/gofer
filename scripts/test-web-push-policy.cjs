// When the policies don't allow Web Push, Auto notifications fall back to
// the browser tab without signing the browser up with its push service, and
// the device stays set up on the server for when it's allowed again. When
// push fails for another reason, the device is removed as before.
const assert = require('assert')
const fs = require('fs')
const path = require('path')
const vm = require('vm')

const source = fs.readFileSync(path.join(__dirname, '..', 'assets', 'js', 'app.js'), 'utf8')
function slice(from, to) {
  const start = source.indexOf('  function ' + from + '(')
  const end = source.indexOf('  function ' + to + '(', start)
  assert(start >= 0 && end > start, 'app.js lacks ' + from)
  return source.slice(start, end)
}

async function run(keyResponse) {
  const calls = { deleted: 0, subscribed: 0, method: '' }
  const context = vm.createContext({
    Error, Promise, JSON,
    window: { isSecureContext: true, PushManager: function () {}, Notification: {} },
    navigator: {
      serviceWorker: {
        register: function () {
          return Promise.resolve({
            active: { state: 'activated' },
            pushManager: {
              getSubscription: function () { return Promise.resolve(null) },
              subscribe: function () { calls.subscribed++; return Promise.resolve({}) },
            },
          })
        },
      },
    },
    goferT: function (key) { return key },
    notificationsEnabled: function () { return true },
    notificationMode: function () { return 'auto' },
    requestNotificationPermission: function () { return Promise.resolve('granted') },
    setNotificationActiveMethod: function (method) { calls.method = method },
    deleteWebPushSubscription: function () { calls.deleted++; return Promise.resolve() },
    base64URLToUint8Array: function () { return new Uint8Array(0) },
    waitForNotificationWorker: function (registration) { return Promise.resolve(registration) },
    fetch: function (url) {
      if (url === '/api/push/vapid-public-key') return Promise.resolve({ ok: true, json: function () { return Promise.resolve(keyResponse) } })
      return Promise.resolve({ ok: true })
    },
  })
  vm.runInContext(slice('configureNotificationMethod', 'disableClientNotifications'), context)
  vm.runInContext(slice('ensureWebPushSubscription', 'deleteWebPushSubscription'), context)
  context.webPushSupported = function () { return true }
  await context.configureNotificationMethod({})
  return calls
}

;(async function () {
  const notAllowed = await run({ public_key: '', not_allowed: true })
  assert.strictEqual(notAllowed.method, 'browser_tab')
  assert.strictEqual(notAllowed.subscribed, 0, 'signed the browser up with its push service')
  assert.strictEqual(notAllowed.deleted, 0, 'removed the device while push isn\'t allowed')

  const notConfigured = await run({ public_key: '' })
  assert.strictEqual(notConfigured.method, 'browser_tab')
  assert.strictEqual(notConfigured.deleted, 1, 'kept the device when push isn\'t set up on the server')

  const allowed = await run({ public_key: 'synthetic-key' })
  assert.strictEqual(allowed.method, 'web_push')
  assert.strictEqual(allowed.subscribed, 1)
  console.log('web push policy: ok')
})().catch(function (err) { console.error(err); process.exitCode = 1 })
