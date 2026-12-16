const assert = require('node:assert/strict')
const fs = require('node:fs')
const vm = require('node:vm')
const loadI18n = require('./i18n-test-helper.cjs')
const path = require('node:path')
const source = fs.readFileSync(path.join(__dirname, '../assets/js/app.js'), 'utf8')
// page is 'calendar' (the Calendar page) or 'mail' (Mail, with the calendar
// sidebar on screen).
function fixture(page = 'calendar') {
 const handlers = {}, timers = new Map(), opens = [], lost = [], toasts = [], aborts = [], microtasks = []
 let timerID = 0, root = null, visible = true, sidebarOnScreen = page === 'mail'
 const calendar = {dataset: {calendarPeriod: 'month:2026-10'}, hasAttribute() {return false}}
 function flush() {while (microtasks.length) microtasks.shift()()}
 // A v2 dialog: its popup carries the id, and its declaration, the element
 // holding the portal, stands for it in the page.
 function makeRoot() {
  const listeners = {}, title = {textContent: ''}
  const declaration = {title, remove() {dialog.isConnected = false;if (root === this) root = null}}
  const portal = {parentElement: declaration}
  const dialog = {isConnected: true, open: false, mounted: false, attrs: new Map([['aria-busy','true']]),
   matches(selector) {return selector === '[data-slot="dialog-content"]'},
   closest(selector) {return selector === '[data-base-ui-portal]' ? portal : null},
   hasAttribute(name) {return this.attrs.has(name)}, removeAttribute(name) {this.attrs.delete(name)},
   querySelector() {return title}, addEventListener(name, fn) {(listeners[name] ||= []).push(fn)},
   emit(name, detail) {for (const fn of listeners[name] || []) fn({target: this, detail})},
   // A scripted close sends only dialog-close, once the dialog is gone.
   close() {this.open = false;this.emit('dialog-close')},
  }
  declaration.dialog = dialog
  // v2 takes a new dialog in from its MutationObserver, or on the spot when
  // it is opened first.
  microtasks.push(() => {dialog.mounted = true})
  return declaration
 }
 const target = {replaceChildren() {if (root) root.remove();root = makeRoot()}, querySelector(selector) {return selector === '#calendar-event-details-dialog' && root ? root.dialog : null}}
 const template = {content: {cloneNode() {return {}}}}
 const context = vm.createContext({
  document: {body: {addEventListener(type,fn) {(handlers[type] ||= []).push(fn)}},
   getElementById(id) {return {'calendar-main':page === 'calendar' ? calendar : null,'calendar-event-loading':template,'app-pane-dialogs':target,'calendar-event-details-dialog':root}[id]},
   querySelector(selector) {return selector === '#main-content [data-mail-calendar-shell]' && sidebarOnScreen ? {} : null}},
  window: {templ: {dialog: {open(id) {if (root && root.dialog.isConnected && id === 'calendar-event-details-dialog') {opens.push(id);root.dialog.mounted = true;root.dialog.open = true} else lost.push(id)},
   isOpen(dialog) {return dialog.mounted && dialog.open}}}, htmx: {trigger(trigger,name) {aborts.push(name);fire('htmx:sendAbort',{elt:trigger,xhr:context._calendarEventRequestForTest})}}},
  DOMParser: class {parseFromString(html) {return {querySelector() {return html === 'details' ? {} : null}}}},
  queueMicrotask(fn) {microtasks.push(fn)},
  _calendarSourceIsVisible() {return visible}, showGoferToast(toast) {toasts.push(toast)},
  setTimeout(fn,delay) {assert.equal(delay,250);timers.set(++timerID,fn);return timerID}, clearTimeout(id) {timers.delete(id)},
 })
 loadI18n(context)
 vm.runInContext(source.slice(source.indexOf('var _calendarEventRequest = null'), source.indexOf('var _calendarCreateDialogRequest = null')), context)
 function fire(type,detail) {for (const fn of handlers[type] || []) fn({detail})}
 function begin(title = 'Planning <b>literal title</b>') {
  const trigger = {dataset:{calendarSourceId:'source'},attrs:new Map(),closest(selector){return page === 'mail' && selector === '[data-mail-calendar-shell]' ? {} : null},hasAttribute(name){return name==='data-calendar-event-trigger'},setAttribute(name,value){this.attrs.set(name,value)},removeAttribute(name){this.attrs.delete(name)},querySelector(){return {textContent:title}}}
  const detail = {xhr:{status:200},elt:trigger,target}
  fire('htmx:beforeRequest',detail)
  context._calendarEventRequestForTest=detail.xhr
  return detail
 }
 function delayed() {const callbacks=[...timers.values()];timers.clear();for(const fn of callbacks) fn();flush()}
 function response(detail,successful=true,html='details') {
  const swap={...detail,shouldSwap:successful,isError:!successful,serverResponse:html}
  fire('htmx:beforeSwap',swap)
  if(swap.shouldSwap) {
   // Without a loading dialog the whole dialog goes into the pane.
   if(swap.target===target) target.replaceChildren()
   fire('htmx:afterSwap',swap)
  }
  fire('htmx:afterRequest',{...detail,successful})
  flush()
  return swap
 }
 return {context,calendar,opens,lost,toasts,aborts,timers,begin,delayed,response,fire,get root(){return root},setVisible(value){visible=value},leaveMail(){sidebarOnScreen=false}}
}
let f=fixture(), req=f.begin()
assert.equal(f.opens.length,0)
assert.equal(f.root,null,'Normal loads must not show placeholders')
f.response(req)
assert.equal(f.opens.length,1)
assert.deepEqual(f.lost,[],'The swapped-in dialog opens')
assert.equal(f.timers.size,0)
f.delayed();assert.equal(f.opens.length,1,'Completed fast request cannot flash a loader')

f=fixture();req=f.begin();f.delayed()
assert.equal(f.opens.length,1)
assert.deepEqual(f.lost,[],'The loading dialog opens once v2 has taken it in')
assert.equal(f.root.title.textContent,'Planning <b>literal title</b>','The clicked title must be plain text')
const nativeDialog=f.root.dialog
const swap=f.response(req)
assert.equal(swap.target,nativeDialog)
assert.equal(swap.swapOverride,'innerHTML')
assert.equal(swap.selectOverride,'#calendar-event-details-dialog > [data-slot="dialog-panel"]')
assert.equal(f.root.dialog,nativeDialog,'Loading handoff keeps the native modal open')
assert.equal(nativeDialog.hasAttribute('aria-busy'),false)
assert.equal(f.opens.length,1,'Details must not reopen or animate the backdrop a second time')
assert.equal(f.toasts.length,0)

// Escape, the close button and the backdrop ask to close; a scripted close
// only says it closed; and a dialog closing is no longer open.
for(const close of ['dismiss','close','closing']) {
 f=fixture();req=f.begin();f.delayed()
 const dialog=f.root.dialog
 if(close==='dismiss') dialog.emit('dialog-open-change',{open:false})
 if(close==='close') dialog.close()
 if(close==='closing') dialog.open=false
 assert.equal(f.response(req).shouldSwap,false,'A dismissed dialog rejects late details: '+close)
 assert.equal(f.opens.length,1,'Dismissed dialog must stay closed')
 assert.equal(f.toasts.length,0,'Cancellation must not be reported as a loading error')
}

for(const invalid of ['period','hidden','removed','replaced','abort']) {
 f=fixture();req=f.begin();f.delayed()
 const oldDialog=f.root.dialog
 if(invalid==='period') f.calendar.dataset.calendarPeriod='month:2026-11'
 if(invalid==='hidden') f.setVisible(false)
 if(invalid==='removed') oldDialog.isConnected=false
 if(invalid==='replaced') f.begin('Different event')
 if(invalid==='abort') f.fire('htmx:sendAbort',req)
 assert.equal(f.response(req).shouldSwap,false,'Reject stale loading responses: '+invalid)
 assert.ok(!oldDialog.isConnected || !oldDialog.open, "Stale modal must be closed or detached: " + invalid)
 assert.equal(f.toasts.length,0)
}
f=fixture();req=f.begin();f.calendar.dataset.calendarPeriod='month:2026-11';f.delayed()
assert.equal(f.opens.length,0,'Navigation before the delay must not open a loader')
for(const slow of [false,true]) {
 f=fixture();req=f.begin();if(slow)f.delayed();req.xhr.status=404
 f.response(req,false)
 assert.equal(f.timers.size,0)
 assert.equal(f.root,null,'Failed detail requests must not strand a modal')
 assert.equal(f.toasts.length,1);assert.match(f.toasts[0].description,/no longer available/)
}
f=fixture();req=f.begin();f.delayed();f.response(req,true,'malformed response')
assert.equal(f.root,null);assert.equal(f.toasts.length,1,'A response without the details panel cannot strand a loader')
// Events in the calendar sidebar open the same dialog in Mail, where there's
// no Calendar page, quickly or after the loading delay.
f=fixture('mail');req=f.begin();f.response(req)
assert.equal(f.opens.length,1,'An event from the calendar sidebar opens its dialog in Mail')
f=fixture('mail');req=f.begin();f.delayed()
assert.equal(f.opens.length,1,'A slow one shows the same loading dialog')
assert.equal(f.response(req).shouldSwap,true)
assert.equal(f.toasts.length,0)
f=fixture('mail');req=f.begin();f.setVisible(false);f.response(req)
assert.equal(f.opens.length,1,'The Calendar page\'s calendar toggles don\'t apply to the sidebar')
f=fixture('mail');req=f.begin();f.delayed();f.leaveMail()
assert.equal(f.response(req).shouldSwap,false,'Leaving Mail drops a dialog still loading')
console.log('Calendar event dialog: no fast-load flash, delayed loading, same-modal handoff, dismissal, stale responses, aborts, failures, and events from the calendar sidebar in Mail passed')
