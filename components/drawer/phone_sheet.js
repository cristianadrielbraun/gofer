// Gofer: at phone width, a popover, menu or select whose popup has the
// mobile-sheet class opens in the phone sheet (drawer.PhoneSheet) instead of
// next to its trigger. The popup itself moves into the sheet, and back into
// its positioner once the sheet has closed, so its items and the page's
// handlers on them stay as the page rendered them. The component itself
// stays closed meanwhile; its API (isOpen, close) asks the sheet through
// window.templ.phoneSheet.
(function () {
  "use strict";

  const SHEET = "phone-sheet";
  const phone = window.matchMedia("(max-width: 1023.98px)");
  const POPUPS = '[data-slot="popover-content"], [data-slot="dropdown-menu-content"], [data-slot="select-content"]';

  // What the sheet shows: the popup, the comment that keeps its place in the
  // positioner, and the trigger it was opened from.
  let shown = null;

  function sheetPopup() {
    return document.getElementById(SHEET);
  }

  function bodyOf(popup) {
    return popup?.querySelector("[data-phone-sheet-body]");
  }

  function portalOf(popup) {
    return popup?.closest('[data-slot="drawer-portal"]');
  }

  // The control the user last pressed or typed on. A popup a page opens
  // from its own button's handler (the phone toolbar's Filters, for one) is
  // not opened through its trigger, so the sheet goes by what was pressed.
  let pressed = null;
  let pressedAt = 0;
  function remember(el) {
    pressed = el?.closest?.('button, a, [role="button"], [role="combobox"], [tabindex]') || null;
    pressedAt = Date.now();
  }
  document.addEventListener("pointerdown", (e) => remember(e.target), true);
  document.addEventListener("keydown", (e) => {
    if (e.key === "Enter" || e.key === " " || e.key === "ArrowDown" || e.key === "ArrowUp") remember(document.activeElement);
  }, true);

  function triggerOf(popup) {
    if (pressed?.isConnected && Date.now() - pressedAt < 1000 && !popup.contains(pressed) && !pressed.closest("[data-phone-sheet-body]")) return pressed;
    return popup.id ? document.querySelector('[data-templ-controls="' + CSS.escape(popup.id) + '"]') : null;
  }

  function labelOf(trigger) {
    if (!trigger) return "";
    return trigger.getAttribute("aria-label") || trigger.getAttribute("title") || trigger.textContent.replace(/\s+/g, " ").trim();
  }

  function setTriggerOpen(trigger, open) {
    if (!trigger) return;
    trigger.setAttribute("aria-expanded", open ? "true" : "false");
    trigger.toggleAttribute("data-popup-open", open);
  }

  // Puts the shown popup back where it was rendered.
  function release() {
    if (!shown) return;
    const { popup, placeholder, trigger, focusedBefore } = shown;
    // The trigger takes focus back, as it does when its own popup closes,
    // unless an item moved it somewhere else (a dialog it opened). The
    // sheet's focus manager is one for every open, so it would return focus
    // to what had it before the sheet first opened: the trigger takes it
    // after that.
    const active = shown.focusAtClose || document.activeElement;
    const takeBack = !active || active === document.body || active === focusedBefore || !!portalOf(sheetPopup())?.contains(active);
    shown = null;
    setTriggerOpen(trigger, false);
    if (placeholder.isConnected) placeholder.replaceWith(popup);
    else popup.remove();
    if (takeBack && trigger?.isConnected) {
      setTimeout(() => {
        if (trigger.isConnected) trigger.focus({ preventScroll: true });
      }, 0);
    }
  }

  // take opens the sheet with the popup of a positioner that is asked to
  // open. It reports whether it did: false leaves the component to open as
  // it does on wider screens.
  function take(positioner) {
    if (!phone.matches || !positioner) return false;
    const popup = positioner.querySelector(":scope > :is(" + POPUPS + ")");
    if (!popup || !popup.classList.contains("mobile-sheet")) return false;
    if (shown?.popup === popup) return true;
    const sheet = sheetPopup();
    const body = bodyOf(sheet);
    if (!body || !window.templ.drawer) return false;
    const focusedBefore = shown ? shown.focusedBefore : document.activeElement;
    if (shown) release();
    body.replaceChildren();
    const placeholder = document.createComment("phone-sheet");
    popup.before(placeholder);
    body.append(popup);
    const trigger = triggerOf(popup);
    shown = { popup, positioner, placeholder, trigger, focusedBefore };
    sheet.setAttribute("aria-label", labelOf(trigger));
    setTriggerOpen(trigger, true);
    // Inside a modal dialog, which makes everything outside it inert, the
    // sheet opens in the dialog. It shows in the top layer, over the dialog
    // and over popovers opened before it.
    const dialog = positioner.closest("dialog[open]");
    window.templ.drawer.open(SHEET, dialog?.matches(":modal") ? dialog : undefined);
    const portal = portalOf(sheet);
    if (portal && !portal.hasAttribute("popover")) portal.setAttribute("popover", "manual");
    if (portal && !portal.matches(":popover-open")) portal.showPopover?.();
    return true;
  }

  function close() {
    if (!shown || shown.closing) return;
    shown.closing = true;
    shown.focusAtClose ??= document.activeElement;
    setTriggerOpen(shown.trigger, false);
    if (window.templ.drawer?.isOpen(SHEET)) window.templ.drawer.close(SHEET);
    else release();
  }

  // holds tells whether target (an id, a positioner, a popup or something
  // in it) is what the sheet shows.
  function holds(target) {
    if (!shown || !target) return false;
    if (typeof target === "string") return target === shown.popup.id || target === shown.positioner.id;
    return target === shown.positioner || (target instanceof Node && shown.popup.contains(target));
  }

  ["popover-open-change", "dropdownmenu-open-change", "select-open-change"].forEach((type) => {
    document.addEventListener(type, (e) => {
      if (e.detail?.open && take(e.target)) e.preventDefault();
    }, true);
  });

  // The sheet closing on its own (a swipe, a press outside, Escape).
  document.addEventListener("drawer-open-change", (e) => {
    if (!shown || e.detail?.open || !e.target.contains(sheetPopup())) return;
    shown.closing = true;
    shown.focusAtClose ??= document.activeElement;
    setTriggerOpen(shown.trigger, false);
  });

  // Pressing an item does what it does on a wider screen: a select takes
  // its value, and the item closes the sheet unless it keeps its menu open.
  document.addEventListener("click", (e) => {
    if (!shown || !(e.target instanceof Element) || !shown.popup.contains(e.target)) return;
    const item = e.target.closest('[data-slot="dropdown-menu-item"], [data-slot="select-item"]');
    if (!item || item.hasAttribute("data-disabled") || item.getAttribute("aria-disabled") === "true") return;
    if (item.matches('[data-slot="select-item"]')) {
      const trigger = shown.trigger;
      const value = item.getAttribute("data-templ-value") || "";
      if (trigger && trigger.getAttribute("aria-readonly") !== "true") {
        const accepted = trigger.dispatchEvent(new CustomEvent("select-change", {
          bubbles: true,
          cancelable: true,
          detail: { value, label: item.getAttribute("data-templ-label") || (item.firstElementChild || item).textContent.trim() },
        }));
        if (accepted && !trigger.hasAttribute("data-templ-value")) window.templ.select?.setValue(trigger, value);
      }
      close();
      return;
    }
    if (item.getAttribute("data-templ-close-on-click") === "false") return;
    // After the page's own handlers for the press, unless one of them opened
    // another popup in the sheet (Send later in compose's More menu).
    const popup = shown.popup;
    setTimeout(() => {
      if (shown?.popup === popup) close();
    }, 0);
  });

  // The sheet's portal, which opens in a modal dialog when its popup is in
  // one, and comes back to <body> once closed.
  let sheetPortal = null;

  function rehome() {
    if (sheetPortal?.matches?.(":popover-open")) sheetPortal.hidePopover();
    if (sheetPortal && sheetPortal.parentNode !== document.body) document.body.append(sheetPortal);
  }

  // Once the sheet is gone from the screen its popup goes back; also when
  // its positioner left the page, or the screen grew past phone width.
  function watch() {
    const portal = portalOf(sheetPopup());
    if (!portal || portal === sheetPortal) return;
    sheetPortal = portal;
    new MutationObserver(() => {
      if (!portal.hidden || portal !== sheetPortal) return;
      release();
      rehome();
    }).observe(portal, { attributes: true, attributeFilter: ["hidden"] });
  }

  // The dialog the sheet opened in closed or left the page under it, such as
  // through an item that closes compose: the sheet comes back to <body> and
  // closes there.
  function dialogGone() {
    if (!shown) return;
    release();
    rehome();
    window.templ.drawer?.close(SHEET);
  }

  new MutationObserver(() => {
    if (sheetPortal && !sheetPortal.isConnected) dialogGone();
    watch();
    if (shown && !shown.placeholder.isConnected) close();
  }).observe(document.documentElement, { childList: true, subtree: true });
  document.addEventListener("close", (e) => {
    if (sheetPortal && e.target.contains?.(sheetPortal)) dialogGone();
  }, true);
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", watch);
  else watch();

  phone.addEventListener("change", () => {
    if (!phone.matches) close();
  });

  window.templ = window.templ || {};
  window.templ.phoneSheet = { take, close, holds, isOpen: () => !!shown };
})();
