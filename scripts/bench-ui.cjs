#!/usr/bin/env node
// Measures how hard the browser works in Gofer's main screens, so a change
// to the UI can be compared with the code before it.
//
// It builds Gofer and scripts/benchdemo from this checkout, starts the demo
// servers and a separate Gofer (open sign-in, its own data folder, 127.0.0.1
// only), adds the demo account, contacts and calendar, and then drives
// headless Chromium through each scenario at desktop and phone size with
// the CPU slowed down. Your own Gofer and its data are not touched.
//
// For each scenario it reports the median over the runs of: time until the
// screen was done (wall), main-thread busy time (task) and its parts
// (script, style, layout), how many style and layout passes ran, and the
// long tasks (over 50 ms) that froze the page.
//
//   node scripts/bench-ui.cjs [options]
//
//   --go PATH          go binary (default: go)
//   --chrome PATH      Chromium or Chrome binary (default: the first found)
//   --cpu N            CPU slow-down factor (default: 4)
//   --runs N           measured runs per scenario (default: 3)
//   --warmup N         unmeasured runs first, to fill caches (default: 1)
//   --profiles LIST    desktop,phone (default: both)
//   --only LIST        scenarios to run (default: all): scroll, thread,
//                      apps, calendar, compose, menus
//   --flicks N         flicks (desktop) or finger drags (phone) through the
//                      mail list in the scroll scenario (default: 40)
//   --out FILE         also write the results as JSON
//   --compare FILE     show the change from an earlier --out file
//   --dir DIR          keep the demo data in DIR and reuse it next time
//                      (default: a temporary folder, removed at the end)
//   --serve            set up, print the address and keep it running until
//                      Ctrl+C, without measuring, to try the demo by hand
//
// Headless frame timing isn't reliable, so frames per second are not
// reported; main-thread time and long tasks are what show a change.
// Scripts are served unminified, as in development.

"use strict"

const { spawn, execFileSync } = require("node:child_process")
const fs = require("node:fs")
const net = require("node:net")
const os = require("node:os")
const path = require("node:path")

const repo = path.resolve(__dirname, "..")
const scenarios = ["scroll", "thread", "apps", "calendar", "compose", "menus"]
const metricNames = ["wallMs", "taskMs", "scriptMs", "styleMs", "layoutMs", "styleCount", "layoutCount", "longTasks", "longTaskMs", "maxLongTaskMs"]

const options = parseArgs(process.argv.slice(2))
const children = []
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

function parseArgs(argv) {
  const o = { go: "go", chrome: "", cpu: 4, runs: 3, warmup: 1, profiles: ["desktop", "phone"], only: scenarios, flicks: 40, out: "", compare: "", dir: "", serve: false }
  for (let i = 0; i < argv.length; i++) {
    const flag = argv[i]
    const value = () => {
      if (i + 1 >= argv.length) fail(flag + " needs a value")
      return argv[++i]
    }
    switch (flag) {
      case "--go": o.go = value(); break
      case "--chrome": o.chrome = value(); break
      case "--cpu": o.cpu = Number(value()); break
      case "--runs": o.runs = Number(value()); break
      case "--warmup": o.warmup = Number(value()); break
      case "--profiles": o.profiles = value().split(","); break
      case "--only": o.only = value().split(","); break
      case "--flicks": o.flicks = Number(value()); break
      case "--out": o.out = path.resolve(value()); break
      case "--compare": o.compare = path.resolve(value()); break
      case "--dir": o.dir = path.resolve(value()); break
      case "--serve": o.serve = true; break
      case "-h": case "--help":
        console.log(fs.readFileSync(__filename, "utf8").split("\n").slice(1, 37).map((l) => l.replace(/^\/\/ ?/, "")).join("\n"))
        process.exit(0)
      default: fail("unknown option " + flag)
    }
  }
  for (const s of o.only) if (!scenarios.includes(s)) fail("unknown scenario " + s)
  for (const p of o.profiles) if (p !== "desktop" && p !== "phone") fail("unknown profile " + p)
  return o
}

function fail(message) {
  console.error("bench-ui: " + message)
  process.exit(2)
}

function log(message) {
  process.stderr.write(message + "\n")
}

function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer()
    server.on("error", reject)
    server.listen(0, "127.0.0.1", () => {
      const port = server.address().port
      server.close(() => resolve(port))
    })
  })
}

function start(name, command, args, spawnOptions) {
  const child = spawn(command, args, spawnOptions)
  child.benchName = name
  children.push(child)
  child.on("exit", (code, signal) => {
    if (!child.stopping) log(name + " stopped unexpectedly (" + (signal || code) + ")")
  })
  return child
}

async function stop(child) {
  if (!child || child.exitCode !== null || child.signalCode !== null) return
  child.stopping = true
  const exited = new Promise((resolve) => child.once("exit", resolve))
  child.kill("SIGTERM")
  await Promise.race([exited, sleep(10000)])
  if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL")
}

async function stopAll() {
  for (const child of children.slice().reverse()) await stop(child)
}

function findChrome() {
  if (options.chrome) return options.chrome
  for (const name of ["chromium-browser", "chromium", "google-chrome", "google-chrome-stable"]) {
    try {
      return execFileSync("which", [name], { encoding: "utf8" }).trim()
    } catch (_) {}
  }
  fail("no Chromium or Chrome found; pass --chrome")
}

// --- Setup -----------------------------------------------------------------

async function build(dir) {
  log("Building Gofer and the demo servers…")
  const env = { ...process.env }
  try {
    execFileSync(options.go, ["build", "-o", path.join(dir, "gofer"), "."], { cwd: repo, env, stdio: ["ignore", "inherit", "inherit"] })
    execFileSync(options.go, ["build", "-o", path.join(dir, "benchdemo"), "./scripts/benchdemo"], { cwd: repo, env, stdio: ["ignore", "inherit", "inherit"] })
  } catch (_) {
    fail("the build failed (if your go is too old for go.mod, pass --go)")
  }
}

async function startDemo(dir, state) {
  const args = state ? ["-imap-port", String(state.imapPort), "-http-port", String(state.httpPort)] : []
  const child = start("benchdemo", path.join(dir, "benchdemo"), args, { stdio: ["ignore", "pipe", "inherit"] })
  const line = await new Promise((resolve, reject) => {
    let buffer = ""
    child.stdout.on("data", (chunk) => {
      buffer += chunk
      const end = buffer.indexOf("\n")
      if (end >= 0) resolve(buffer.slice(0, end))
    })
    child.once("exit", () => reject(new Error("benchdemo did not start")))
  })
  return JSON.parse(line)
}

async function startGofer(dir, port) {
  const base = "http://127.0.0.1:" + port
  const env = {
    HOME: os.homedir(),
    PATH: process.env.PATH,
    TZ: "UTC",
    GOFER_AUTH_MODE: "open",
    GOFER_ADDR: "127.0.0.1:" + port,
    GOFER_BASE_URL: base,
    GOFER_DB_PATH: path.join(dir, "data", "gofer.db"),
  }
  const logFile = fs.openSync(path.join(dir, "gofer.log"), "a")
  const child = start("gofer", path.join(dir, "gofer"), [], { cwd: dir, env, stdio: ["ignore", logFile, logFile] })
  for (let i = 0; i < 120; i++) {
    try {
      await fetch(base + "/", { redirect: "manual" })
      return child
    } catch (_) {}
    if (child.exitCode !== null) break
    await sleep(250)
  }
  fail("Gofer did not start; see " + path.join(dir, "gofer.log"))
}

// allowDemoServers lets accounts reach the demo servers, which are on
// 127.0.0.1 and unencrypted, through the Default policy's server
// exceptions, as an administrator would add them.
function allowDemoServers(dir, demo) {
  const { DatabaseSync } = require("node:sqlite")
  const db = new DatabaseSync(path.join(dir, "data", "gofer.db"))
  try {
    let row = db.prepare("SELECT id FROM policies WHERE is_default = 1").get()
    if (!row) {
      db.prepare(`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, created_by, updated_at, updated_by, version)
        VALUES ('default', 'Default policy', 'default policy', 1, NULL, CURRENT_TIMESTAMP, '', CURRENT_TIMESTAMP, '', 1)`).run()
      row = { id: "default" }
    }
    const servers = ["imap://127.0.0.1:" + demo.imapPort, "smtp://127.0.0.1:" + demo.smtpPort, "http://127.0.0.1:" + demo.httpPort]
    for (const key of ["mail.private_servers", "mail.unencrypted_servers"]) {
      const existing = db.prepare("SELECT value_json FROM policy_values WHERE policy_id = ? AND setting_key = ?").get(row.id, key)
      const list = new Set(existing ? JSON.parse(existing.value_json) : [])
      for (const server of servers) list.add(server)
      db.prepare("DELETE FROM policy_values WHERE policy_id = ? AND setting_key = ?").run(row.id, key)
      db.prepare(`INSERT INTO policy_values (policy_id, setting_key, value_json, locked, enforced, updated_at, updated_by)
        VALUES (?, ?, ?, 0, 0, CURRENT_TIMESTAMP, '')`).run(row.id, key, JSON.stringify([...list]))
    }
  } finally {
    db.close()
  }
}

function client(base) {
  const headers = { Origin: base }
  return {
    async text(pathname) {
      const res = await fetch(base + pathname, { headers })
      if (!res.ok) throw new Error("GET " + pathname + ": " + res.status)
      return res.text()
    },
    async post(pathname, body, extra) {
      const res = await fetch(base + pathname, { method: "POST", headers: { ...headers, ...extra }, body })
      const text = await res.text()
      if (!res.ok) throw new Error("POST " + pathname + ": " + res.status + " " + text.slice(0, 200))
      return text
    },
  }
}

async function inboxFolder(api) {
  for (let i = 0; i < 120; i++) {
    const match = /data-folder-id="([^"]+)"/.exec(await api.text("/"))
    if (match) return match[1]
    await sleep(1000)
  }
  throw new Error("the inbox did not appear")
}

async function listTotal(api, folder) {
  const html = await api.text("/mail/folder/" + encodeURIComponent(folder) + "/items?start=0&limit=1&view=cards")
  const match = /data-total-count="(\d+)"/.exec(html)
  return match ? Number(match[1]) : 0
}

async function seed(base, demo) {
  const api = client(base)
  log("Adding the demo account…")
  const form = new URLSearchParams({
    provider: "imap", display_name: demo.name, email_address: demo.address, username: demo.address, password: demo.password, auth_method: "plain",
    imap_host: "127.0.0.1", imap_port: String(demo.imapPort), imap_tls_mode: "plaintext",
    smtp_host: "127.0.0.1", smtp_port: String(demo.smtpPort), smtp_tls_mode: "plaintext",
  })
  const answer = await api.post("/api/accounts", form, { "HX-Request": "true" })
  if (/Failed|could not|couldn't/i.test(answer) && !/data-account/i.test(answer)) log("  the account form answered: " + answer.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ").slice(0, 300))

  log("Waiting for the inbox to sync…")
  const folder = await inboxFolder(api)
  let last = -1
  let steady = 0
  for (let i = 0; i < 600 && steady < 15; i++) {
    const total = await listTotal(api, folder)
    if (total >= demo.inboxThreads) break
    steady = total > 0 && total === last ? steady + 1 : 0
    last = total
    await sleep(1000)
  }
  const total = await listTotal(api, folder)
  log("  " + total + " rows in the list")

  log("Fetching message bodies for the list previews…")
  const ids = []
  for (let start = 0; start < total; start += 200) {
    const html = await api.text("/mail/folder/" + encodeURIComponent(folder) + "/items?start=" + start + "&limit=200&view=cards")
    for (const match of html.matchAll(/data-email-id="([^"]+)"/g)) if (!ids.includes(match[1])) ids.push(match[1])
  }
  let next = 0
  await Promise.all(Array.from({ length: 8 }, async () => {
    while (next < ids.length) {
      const id = ids[next++]
      await api.post("/api/messages/" + encodeURIComponent(id) + "/prefetch-body", "").catch(() => {})
    }
  }))

  log("Importing the demo contacts…")
  const vcards = await (await fetch("http://127.0.0.1:" + demo.httpPort + "/contacts.vcf")).blob()
  const upload = new FormData()
  upload.set("vcard", vcards, "contacts.vcf")
  upload.set("store_in", "local")
  await api.post("/api/contacts/import", upload)

  log("Subscribing to the demo calendar…")
  await api.post("/api/calendar/subscriptions", JSON.stringify({ url: "http://127.0.0.1:" + demo.httpPort + "/calendar.ics", name: "Team" }), { "Content-Type": "application/json" })
  for (let i = 0; i < 60; i++) {
    if ((await api.text("/calendar")).includes("data-calendar-month-event")) return
    await sleep(1000)
  }
  log("  the calendar shows no events yet; the calendar scenario may be light")
}

// --- Browser ---------------------------------------------------------------

async function openBrowser(dir) {
  const port = await freePort()
  const chrome = start("chromium", findChrome(), [
    "--headless=new", "--remote-debugging-port=" + port, "--user-data-dir=" + path.join(dir, "chrome"),
    "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--disable-background-networking", "about:blank",
  ], { stdio: "ignore" })
  let url
  for (let i = 0; i < 100 && !url; i++) {
    try {
      const targets = await (await fetch("http://127.0.0.1:" + port + "/json")).json()
      url = targets.find((t) => t.type === "page")?.webSocketDebuggerUrl
    } catch (_) {}
    if (!url) await sleep(200)
  }
  if (!url) fail("Chromium did not start")
  const ws = new WebSocket(url)
  await new Promise((resolve, reject) => { ws.onopen = resolve; ws.onerror = reject })
  let id = 0
  const pending = new Map()
  const send = (method, params = {}) => new Promise((resolve, reject) => {
    const n = ++id
    pending.set(n, { resolve, reject, method })
    ws.send(JSON.stringify({ id: n, method, params }))
  })
  ws.onmessage = (message) => {
    const data = JSON.parse(message.data)
    if (data.id && pending.has(data.id)) {
      const p = pending.get(data.id)
      pending.delete(data.id)
      if (data.error) p.reject(new Error(p.method + ": " + data.error.message))
      else p.resolve(data.result)
    } else if (data.method === "Page.javascriptDialogOpening") {
      // A "leave this page?" question from an open compose window.
      send("Page.handleJavaScriptDialog", { accept: true }).catch(() => {})
    }
  }
  const page = {
    chrome,
    send,
    async eval(expression) {
      const result = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true })
      if (result.exceptionDetails) throw new Error(result.exceptionDetails.exception?.description || result.exceptionDetails.text)
      return result.result.value
    },
  }
  await send("Page.enable")
  await send("Runtime.enable")
  await send("Performance.enable")
  await send("Emulation.setTimezoneOverride", { timezoneId: "UTC" })
  await send("Emulation.setLocaleOverride", { locale: "en-US" })
  await send("Page.addScriptToEvaluateOnNewDocument", { source: pageHelpers })
  return page
}

// Runs in the page before its own scripts: records long tasks and htmx
// settles, and finds visible elements.
const pageHelpers = `
window.__bench = { longTasks: [], settles: 0 };
try {
  new PerformanceObserver((list) => {
    for (const e of list.getEntries()) window.__bench.longTasks.push([e.startTime, e.duration]);
  }).observe({ type: "longtask", buffered: true });
} catch (_) {}
document.addEventListener("htmx:afterSettle", () => window.__bench.settles++);
window.__benchVisible = (selector, text) => {
  for (const el of document.querySelectorAll(selector)) {
    if (text && !el.textContent.includes(text)) continue;
    const box = el.getBoundingClientRect();
    if (box.width > 0 && box.height > 0 && (el.checkVisibility ? el.checkVisibility({ visibilityProperty: true, opacityProperty: true }) : true)) return el;
  }
  return null;
};
`

const profiles = {
  desktop: { width: 1440, height: 900, deviceScaleFactor: 1.33, mobile: false, touch: false },
  phone: { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true, touch: true },
}
const phoneAgent = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36"

async function useProfile(page, name) {
  const p = profiles[name]
  await page.send("Emulation.setDeviceMetricsOverride", { width: p.width, height: p.height, deviceScaleFactor: p.deviceScaleFactor, mobile: p.mobile })
  await page.send("Emulation.setTouchEmulationEnabled", { enabled: p.touch, maxTouchPoints: p.touch ? 5 : 1 })
  await page.send("Emulation.setUserAgentOverride", { userAgent: p.mobile ? phoneAgent : "" })
  page.profile = name
}

async function waitFor(page, expression, what, timeout = 30000) {
  const end = Date.now() + timeout
  while (Date.now() < end) {
    if (await page.eval(expression).catch(() => false)) return
    await sleep(100)
  }
  throw new Error("timed out waiting for " + what)
}

const visible = (selector, text) => "!!window.__benchVisible(" + JSON.stringify(selector) + (text ? ", " + JSON.stringify(text) : "") + ")"

async function center(page, selector, text) {
  const box = await page.eval(`(() => {
    const el = window.__benchVisible(${JSON.stringify(selector)}${text ? ", " + JSON.stringify(text) : ""});
    if (!el) return null;
    let b = el.getBoundingClientRect();
    if (b.top < 0 || b.bottom > innerHeight) { el.scrollIntoView({ block: "center" }); b = el.getBoundingClientRect(); }
    const x = b.left + Math.min(b.width / 2, 160), y = b.top + b.height / 2;
    const hit = document.elementFromPoint(x, y);
    if (!hit || !(el === hit || el.contains(hit))) return { covered: true };
    return { x, y };
  })()`)
  const what = selector + (text ? " with " + JSON.stringify(text) : "")
  if (!box) throw new Error("nothing visible for " + what)
  if (box.covered) throw new Error("something covers " + what)
  return box
}

async function click(page, selector, text, button = "left") {
  const { x, y } = await center(page, selector, text)
  if (page.profile === "phone" && button === "left") {
    await page.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x, y }] })
    await page.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] })
    return
  }
  await page.send("Input.dispatchMouseEvent", { type: "mouseMoved", x, y })
  await page.send("Input.dispatchMouseEvent", { type: "mousePressed", x, y, button, clickCount: 1 })
  await page.send("Input.dispatchMouseEvent", { type: "mouseReleased", x, y, button, clickCount: 1 })
}

// drag moves a finger from y to toY in 30 px steps, about 60 frames a
// second; a synthesized touch gesture doesn't scroll the phone's list.
async function drag(page, x, y, toY) {
  await page.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x, y }] })
  for (let at = y - 30; at > toY; at -= 30) {
    await page.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: [{ x, y: at }] })
    await sleep(16)
  }
  await page.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] })
}

async function press(page, key, code, keyCode) {
  await page.send("Input.dispatchKeyEvent", { type: "keyDown", key, code, windowsVirtualKeyCode: keyCode })
  await page.send("Input.dispatchKeyEvent", { type: "keyUp", key, code, windowsVirtualKeyCode: keyCode })
}

// clickInSidebar opens the phone's side menu first when the target is in it.
async function clickInSidebar(page, selector) {
  if (!(await page.eval(visible(selector))) && (await page.eval(visible("[data-mobile-nav-toggle]")))) {
    await click(page, "[data-mobile-nav-toggle]")
    await waitFor(page, visible(selector), selector)
    await sleep(400)
  }
  await click(page, selector)
}

async function load(page, base, pathname, ready) {
  await page.send("Emulation.setCPUThrottlingRate", { rate: 1 })
  await page.send("Page.navigate", { url: base + pathname })
  await waitFor(page, visible(ready), ready, 60000)
  // Let late requests and the first animations finish before measuring.
  await sleep(2500)
}

async function measure(page, action) {
  const metrics = async () => Object.fromEntries((await page.send("Performance.getMetrics")).metrics.map((m) => [m.name, m.value]))
  await page.send("Emulation.setCPUThrottlingRate", { rate: options.cpu })
  const pageStart = await page.eval("performance.now()")
  const before = await metrics()
  const started = Date.now()
  await action()
  const wallMs = Date.now() - started
  // Trailing work (late swaps, animations) counts, without adding to wall.
  await sleep(1500)
  const after = await metrics()
  await page.send("Emulation.setCPUThrottlingRate", { rate: 1 })
  const tasks = (await page.eval("window.__bench.longTasks")).filter(([at]) => at >= pageStart).map(([, duration]) => duration)
  const ms = (name) => Math.round(((after[name] || 0) - (before[name] || 0)) * 1000)
  return {
    wallMs,
    taskMs: ms("TaskDuration"),
    scriptMs: ms("ScriptDuration"),
    styleMs: ms("RecalcStyleDuration"),
    layoutMs: ms("LayoutDuration"),
    styleCount: (after.RecalcStyleCount || 0) - (before.RecalcStyleCount || 0),
    layoutCount: (after.LayoutCount || 0) - (before.LayoutCount || 0),
    longTasks: tasks.length,
    longTaskMs: Math.round(tasks.reduce((a, b) => a + b, 0)),
    maxLongTaskMs: Math.round(Math.max(0, ...tasks)),
  }
}

// --- Scenarios ---------------------------------------------------------------

const listRow = "#mail-list-scroll [data-email-id]"

const run = {
  // Scrolls down the mail list with a fixed number of moves, so every run
  // does the same work: quick wheel flicks on desktop, finger drags on the
  // phone, each followed by a short pause. rowsScrolled says how far the
  // list got, which depends on how fast its rows load.
  async scroll(page, base) {
    await load(page, base, "/", listRow)
    const geometry = await page.eval(`(() => {
      const rows = [...document.querySelectorAll(${JSON.stringify(listRow)})].map((r) => r.getBoundingClientRect().top).sort((a, b) => a - b);
      const list = document.getElementById("mail-list-scroll").getBoundingClientRect();
      return { row: rows[1] - rows[0], x: list.left + list.width / 2, top: list.top, bottom: list.bottom };
    })()`)
    const result = await measure(page, async () => {
      for (let i = 0; i < options.flicks; i++) {
        if (page.profile === "phone") await drag(page, geometry.x, geometry.bottom - 60, geometry.top + 60)
        else await page.send("Input.synthesizeScrollGesture", { x: geometry.x, y: (geometry.top + geometry.bottom) / 2, yDistance: -1500, speed: 4000, gestureSourceType: "mouse" })
        await sleep(200)
      }
    })
    result.rowsScrolled = Math.round((await page.eval(`document.getElementById("mail-list-scroll").scrollTop`)) / geometry.row)
    return result
  },

  // Opens the 100-message conversation from the list.
  async thread(page, base, demo) {
    await load(page, base, "/", listRow)
    const subject = demo.longThreadSubject + " 0"
    await waitFor(page, visible(listRow, subject), "the long conversation's row")
    return measure(page, async () => {
      await click(page, listRow, subject)
      await waitFor(page, `document.querySelectorAll("#mail-view [data-thread-card]").length >= 100`, "the conversation's messages")
      await waitFor(page, `(() => {
        const card = document.querySelector("#mail-view [data-thread-selected]")?.closest("[data-thread-card]");
        const frame = card && card.querySelector("[data-email-body-frame]");
        return !!frame && !frame.classList.contains("opacity-0");
      })()`, "the open message's body")
    })
  },

  // Mail → Contacts → Calendar → Mail with the sidebar's buttons.
  async apps(page, base) {
    await load(page, base, "/", listRow)
    return measure(page, async () => {
      await clickInSidebar(page, '[data-sidebar-app-button="contacts"]')
      await waitFor(page, visible("[data-contact-id]"), "the contacts list")
      await sleep(500)
      await clickInSidebar(page, '[data-sidebar-app-button="calendar"]')
      await waitFor(page, visible('[data-calendar-navigate="1"]'), "the calendar")
      await sleep(500)
      await clickInSidebar(page, '[data-sidebar-app-button="mail"]')
      await waitFor(page, visible(listRow), "the mail list")
    })
  },

  // Ten presses of the calendar's Next button.
  async calendar(page, base) {
    await load(page, base, "/calendar", '[data-calendar-navigate="1"]')
    return measure(page, async () => {
      for (let i = 0; i < 10; i++) {
        const settled = await page.eval("window.__bench.settles")
        const address = await page.eval("location.href")
        await click(page, '[data-calendar-navigate="1"]')
        await waitFor(page, `window.__bench.settles > ${settled} && location.href !== ${JSON.stringify(address)} && !!window.__benchVisible('[data-calendar-navigate="1"]')`, "the next calendar page")
        // The page slides in; until the old one has gone, a click can land
        // on its button and do nothing.
        await waitFor(page, `document.querySelectorAll('[data-calendar-navigate="1"]').length === 1 && !document.getAnimations().some((a) => a.playState === "running" && isFinite(a.effect?.getComputedTiming().endTime))`, "the calendar's slide to end", 10000)
        await sleep(200)
      }
    })
  },

  // Opens a new message and types two sentences into it.
  async compose(page, base) {
    await load(page, base, "/", listRow)
    const opener = page.profile === "phone" ? ".mobile-compose-fab" : "#sidebar-compose-btn"
    const text = "Hi Maya, thanks for the notes from Friday. I'll send the updated plan tomorrow morning, before the call."
    return measure(page, async () => {
      await click(page, opener)
      await waitFor(page, visible("[data-compose-editor]"), "the compose window")
      await sleep(300)
      await click(page, "[data-compose-editor]")
      for (const char of text) {
        await page.send("Input.dispatchKeyEvent", { type: "keyDown", key: char, text: char })
        await page.send("Input.dispatchKeyEvent", { type: "keyUp", key: char })
        await sleep(30)
      }
    })
  },

  // The message menu, the Move dialog and the filters panel. Desktop only:
  // phones have no right-click, and their filters button is under the list
  // until the search bar is pulled down.
  async menus(page, base) {
    if (page.profile === "phone") return { skipped: "desktop only" }
    await load(page, base, "/", listRow)
    return measure(page, async () => {
      await click(page, listRow, "", "right")
      await waitFor(page, visible('[data-mail-context-action="move"]'), "the message menu")
      await sleep(200)
      await click(page, '[data-mail-context-action="move"]')
      await waitFor(page, visible("[data-mail-move-list]"), "the Move dialog")
      await sleep(300)
      await press(page, "Escape", "Escape", 27)
      await waitFor(page, "!" + visible("[data-mail-move-list]"), "the Move dialog to close")
      await sleep(300)
      await click(page, "[data-mail-filter-button]")
      await waitFor(page, visible("[data-mail-filter-panel]"), "the filters panel")
      await sleep(300)
      await press(page, "Escape", "Escape", 27)
      await waitFor(page, "!" + visible("[data-mail-filter-panel]"), "the filters panel to close")
    })
  },
}

// --- Report ----------------------------------------------------------------

function median(values) {
  const sorted = values.filter((v) => typeof v === "number").sort((a, b) => a - b)
  if (!sorted.length) return null
  const mid = Math.floor(sorted.length / 2)
  return sorted.length % 2 ? sorted[mid] : Math.round((sorted[mid - 1] + sorted[mid]) / 2)
}

function summarize(runs) {
  if (runs.length && runs.every((r) => r.skipped)) return { skipped: runs[0].skipped }
  const ok = runs.filter((r) => !r.error)
  const summary = { runs: ok.length }
  if (ok.length < runs.length) summary.errors = runs.filter((r) => r.error).map((r) => r.error)
  for (const name of [...metricNames, "rowsScrolled"]) {
    const value = median(ok.map((r) => r[name]))
    if (value !== null) summary[name] = value
  }
  return summary
}

function printTable(results, baseline) {
  const heads = ["scenario", ...metricNames]
  const rows = []
  for (const profile of Object.keys(results)) {
    for (const scenario of Object.keys(results[profile])) {
      const now = results[profile][scenario]
      if (now.skipped) continue
      const was = baseline?.results?.[profile]?.[scenario]
      const cells = [profile + " " + scenario]
      for (const name of metricNames) {
        if (now[name] === undefined) { cells.push(now.errors ? "error" : "-"); continue }
        let cell = String(now[name])
        if (was && typeof was[name] === "number") {
          const change = was[name] === 0 ? (now[name] === 0 ? 0 : 100) : Math.round(((now[name] - was[name]) / was[name]) * 100)
          cell += " (" + (change > 0 ? "+" : "") + change + "%)"
        }
        cells.push(cell)
      }
      rows.push(cells)
      if (now.errors) for (const error of now.errors) rows.push(["  " + error])
    }
  }
  const widths = heads.map((h, i) => Math.max(h.length, ...rows.filter((r) => r.length > 1).map((r) => (r[i] || "").length)))
  const line = (cells) => cells.length === 1 ? cells[0] : cells.map((c, i) => (i === 0 ? c.padEnd(widths[i]) : c.padStart(widths[i]))).join("  ")
  console.log(line(heads))
  for (const row of rows) console.log(line(row))
}

function gitDescription() {
  try {
    const commit = execFileSync("git", ["rev-parse", "--short", "HEAD"], { cwd: repo, encoding: "utf8" }).trim()
    const dirty = execFileSync("git", ["status", "--porcelain", "--untracked-files=no"], { cwd: repo, encoding: "utf8" }).trim() !== ""
    const branch = execFileSync("git", ["rev-parse", "--abbrev-ref", "HEAD"], { cwd: repo, encoding: "utf8" }).trim()
    return { commit, branch, dirty }
  } catch (_) {
    return {}
  }
}

// --- Main ------------------------------------------------------------------

async function main() {
  const baseline = options.compare ? JSON.parse(fs.readFileSync(options.compare, "utf8")) : null
  const dir = options.dir || fs.mkdtempSync(path.join(os.tmpdir(), "gofer-bench-"))
  if (!options.dir) temporaryDir = dir
  fs.mkdirSync(path.join(dir, "data"), { recursive: true })
  // Gofer reads its pages' assets from the folder it runs in.
  const assets = path.join(dir, "assets")
  if (!fs.existsSync(assets)) fs.symlinkSync(path.join(repo, "assets"), assets)
  const stateFile = path.join(dir, "state.json")
  const saved = fs.existsSync(stateFile) ? JSON.parse(fs.readFileSync(stateFile, "utf8")) : null

  await build(dir)
  const demo = await startDemo(dir, saved)
  demo.smtpPort = saved ? saved.smtpPort : await freePort()
  const goferPort = saved ? saved.goferPort : await freePort()
  const base = "http://127.0.0.1:" + goferPort
  let gofer = await startGofer(dir, goferPort)
  if (!saved) {
    // The exceptions are read when Gofer starts, so it starts again after.
    await stop(gofer)
    allowDemoServers(dir, demo)
    gofer = await startGofer(dir, goferPort)
    await seed(base, demo)
    fs.writeFileSync(stateFile, JSON.stringify({ imapPort: demo.imapPort, httpPort: demo.httpPort, smtpPort: demo.smtpPort, goferPort }, null, 2))
  }

  if (options.serve) {
    console.log("The demo Gofer is at " + base + " (data in " + dir + "). Ctrl+C stops it.")
    await new Promise(() => {})
  }

  const page = await openBrowser(dir)
  const results = {}
  for (const profile of options.profiles) {
    await useProfile(page, profile)
    results[profile] = {}
    for (const scenario of options.only) {
      const runs = []
      for (let i = 0; i < options.warmup + options.runs; i++) {
        const measured = i >= options.warmup
        log(profile + " " + scenario + (measured ? " run " + (i - options.warmup + 1) + "/" + options.runs : " warm-up"))
        let result
        try {
          result = await run[scenario](page, base, demo)
        } catch (error) {
          result = { error: error.message }
          log("  " + error.message)
        }
        if (measured) runs.push(result)
        if (result.skipped) {
          runs.push(result)
          break
        }
      }
      results[profile][scenario] = summarize(runs)
    }
  }

  const report = { date: new Date().toISOString(), git: gitDescription(), cpu: options.cpu, runs: options.runs, flicks: options.flicks, results }
  if (baseline) console.log("Compared with " + options.compare + " (" + (baseline.git?.commit || "?") + ", " + baseline.date + ")\n")
  printTable(results, baseline)
  if (options.out) {
    fs.writeFileSync(options.out, JSON.stringify(report, null, 2) + "\n")
    log("Wrote " + options.out)
  }
}

// A temporary folder is removed once everything in it has stopped.
let temporaryDir = ""
async function finish() {
  await stopAll()
  if (temporaryDir) fs.rmSync(temporaryDir, { recursive: true, force: true })
}

for (const signal of ["SIGINT", "SIGTERM"]) process.on(signal, () => { finish().finally(() => process.exit(130)) })
main()
  .catch((error) => {
    console.error("bench-ui: " + (error.stack || error.message))
    process.exitCode = 1
  })
  .finally(() => finish())
