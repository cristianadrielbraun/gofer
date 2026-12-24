(function () {
  // Constants from Base UI's popover, shadcn's reference implementation.

  // The popover's element is the positioner (shadcn's isolate z-50 wrapper,
  // no slot) around the [data-slot=popover-content] popup.
  const POPUP = '[data-slot="popover-content"]';
  // Base UI's PopoverTrigger identifier, shared with DialogTrigger; the
  // data-templ-controls target tells the two apart.
  const CLICK_TRIGGER = "[data-base-ui-click-trigger][data-templ-controls]";

  function isPositioner(el) {
    // The popup is the positioner's slotted child, next to the focus guards.
    return !!el?.querySelector?.(":scope > " + POPUP);
  }

  function allContents() {
    return [...document.querySelectorAll(POPUP)].map((p) => p.parentElement).filter(isPositioner);
  }

  // The id is the popup's, like Base UI's, which data-templ-controls on
  // the triggers names.
  function idOf(content) {
    return popupFor(content)?.id || "";
  }

  function triggersFor(content) {
    return [...document.querySelectorAll('[data-templ-controls="' + idOf(content) + '"]')];
  }

  function triggerFor(content) {
    return triggersFor(content)[0] || null;
  }

  // Base UI keeps the active trigger by the id of the element that opened
  // the popup, a trigger compares it with its own id (useBaseUiId). An
  // element that renders the trigger with an id of its own never matches:
  // that trigger renders no open state, no aria-controls and no focus
  // guards.
  // An open without a trigger (the open prop, window.templ.popover.open)
  // makes the registered trigger the active one, whatever its id.
  function isOpenedByTrigger(trigger, content) {
    return trigger.id === idOf(content) + "-trigger" || content._templProgrammaticOpen === true;
  }

  // The positioner from its popup's id, the popup or the positioner.
  function resolve(target) {
    const el = typeof target === "string" ? document.getElementById(target) : target;
    if (!el) return null;
    if (isPositioner(el)) return el;
    return el.matches?.(POPUP) && isPositioner(el.parentElement) ? el.parentElement : null;
  }

  function contentFor(trigger) {
    return resolve(trigger.getAttribute("data-templ-controls"));
  }

  // The popover trigger an event target sits in, if any.
  function triggerOf(target) {
    const trigger = target.closest && target.closest(CLICK_TRIGGER);
    return trigger && contentFor(trigger) ? trigger : null;
  }

  // The popover positioner an element sits in, if any.
  function positionerOf(target) {
    const popup = target.closest && target.closest(POPUP);
    return popup && isPositioner(popup.parentElement) ? popup.parentElement : null;
  }

  function popupFor(content) {
    return content.querySelector(":scope > " + POPUP);
  }

  // The popup renders the transition status, its positioner the open state.
  function partsOf(content) {
    return { positioner: content, parts: [popupFor(content)] };
  }

  // The positioner's parent is the portal node, which moves to <body>
  // (shadcn portals it the same way).
  function portalNodeOf(content) {
    return content.parentElement;
  }

  // PopoverPortal mounts with the popup.
  // Gofer: in place, as templUI's popover was: moved to <body>, a popover
  // opened from a modal dialog would sit outside it and be inert. Its
  // positioner shows in the top layer instead.
  function portal(content) {
    const node = portalNodeOf(content);
    node.hidden = false;
    if (node.parentElement?.matches("[data-templ-portal]")) node.parentElement.hidden = false;
    wireAria(content);
  }

  function unportal(content) {
    const node = portalNodeOf(content);
    node.hidden = true;
    if (node.parentElement?.matches("[data-templ-portal]")) node.parentElement.hidden = true;
  }

  // Gofer: what the popover is placed against, the trigger unless a script
  // opened it at another element (open's anchor). A display: contents one
  // is measured by its largest child.
  function anchorFor(content) {
    return window.templ.contentsAnchor(content._templAnchor || triggerFor(content));
  }

  function arrowOf(content) {
    return popupFor(content)?.querySelector(":scope > [data-popover-arrow]") || null;
  }

  // Base UI links Title/Description to the popup via aria-labelledby and
  // aria-describedby with generated ids.
  function wireAria(content) {
    const popup = popupFor(content);
    if (!popup) return;
    const title = popup.querySelector("[data-slot=popover-title]");
    if (title) {
      if (!title.id) title.id = idOf(content) + "-title";
      popup.setAttribute("aria-labelledby", title.id);
    }
    const description = popup.querySelector("[data-slot=popover-description]");
    if (description) {
      if (!description.id) description.id = idOf(content) + "-description";
      popup.setAttribute("aria-describedby", description.id);
    }
  }

  // PopoverPositioner: useAnchorPositioning with the popup collision
  // avoidance, while the popup is mounted.
  function startAutoPositioning(content) {
    stopAutoPositioning(content);
    const anchor = anchorFor(content);
    if (!anchor) return Promise.resolve();
    const arrow = arrowOf(content);
    const popup = popupFor(content);
    const positioning = window.templ.anchorPositioning.useAnchorPositioning({
      anchor,
      // Gofer: fixed, the positioner being in the top layer; templUI's
      // 10 px from the window's edges, and an arrow that keeps clear of the
      // popup's rounded corners.
      positionMethod: "fixed",
      collisionPadding: 10,
      arrow,
      // Without an arrow, no padding: Base UI's arrow step would otherwise
      // move a start- or end-aligned popup off a small anchor, such as a
      // menu's one-pixel point, as if it had an arrow to center.
      arrowPadding: arrow ? Math.max(5, (parseFloat(getComputedStyle(popup).borderTopLeftRadius) || 0) + 2) : 0,
      positioner: content,
      parts: [content, popup, arrow],
      side: content.getAttribute("data-templ-side") || "bottom",
      align: content.getAttribute("data-templ-align") || "center",
      sideOffset: parseFloat(content.getAttribute("data-templ-side-offset")) || 0,
      alignOffset: parseFloat(content.getAttribute("data-templ-align-offset")) || 0,
    });
    content._templPositionCleanup = positioning.cleanup;
    return positioning.positioned;
  }

  function stopAutoPositioning(content) {
    if (!content._templPositionCleanup) return;
    content._templPositionCleanup();
    content._templPositionCleanup = null;
  }

  function isOpen(content) {
    return content.hasAttribute("data-open");
  }

  function requestOpenChange(content, nextOpen, details) {
    if (!content || isOpen(content) === nextOpen) return false;
    const accepted = content.dispatchEvent(
      new CustomEvent("popover-open-change", {
        bubbles: true,
        cancelable: true,
        detail: { open: nextOpen },
      }),
    );
    if (!accepted || content.hasAttribute("data-templ-open")) return false;
    if (nextOpen) open(content);
    else close(content, details);
    return true;
  }

  // PopoverPopup's FloatingFocusManager, non modal like shadcn's popover,
  // with PopoverTrigger's focus guards around the trigger while mounted.
  function startFocusManager(content) {
    if (content._templFocus) {
      content._templFocus.open();
      return;
    }
    const trigger = triggerFor(content);
    const popup = popupFor(content);
    const onOpenChange = (open, reason, event) => requestOpenChange(content, open, { reason, event });
    content._templTriggerGuards = trigger && isOpenedByTrigger(trigger, content) ? window.templ.triggerFocusGuards.attach(trigger, {
      positioner: content,
      beforeContentFocusGuard: () => content._templFocus?.beforeGuard,
      onClose: (event) => onOpenChange(false, "focus-out", event),
    }) : null;
    content._templFocus = window.templ.focusManager.useFloatingFocusManager({
      floating: content,
      reference: trigger,
      triggers: triggersFor(content),
      modal: false,
      openInteractionType: content._templOpenMethod ?? null,
      // Gofer: focus stays where it was, as with templUI's popover, unless
      // the keyboard opened it: a click doesn't move it into a form, and a
      // script opening suggestions under a field leaves the typing there.
      initialFocus: (interactionType) => interactionType === "keyboard",
      restoreFocus: "popup",
      previousFocusableElement: trigger,
      nextFocusableElement: content._templTriggerGuards?.focusTarget,
      onOpenChange,
    });
  }

  function stopFocusManager(content) {
    content._templFocus?.unmount();
    content._templFocus = null;
    content._templTriggerGuards?.remove();
    content._templTriggerGuards = null;
  }

  function open(target) {
    const content = resolve(target);
    if (!content || isOpen(content)) return;
    // Gofer: a popover opened inside another, such as a date field's
    // calendar in the mail filters, leaves that one open.
    allContents().forEach((c) => {
      if (c !== content && !c.contains(content)) close(c);
    });
    portal(content);
    content.hidden = false;
    if (!content.matches(":popover-open")) content.showPopover?.();
    // PopoverTrigger renders aria-controls while the popup is open
    // (triggerPopupId).
    triggersFor(content).forEach((trigger) => isOpenedByTrigger(trigger, content) && trigger.setAttribute("aria-controls", idOf(content)));
    // useDismiss runs while open. Base UI's non modal popover dismisses a
    // mouse press on the click, a touch on the press.
    content._templDismiss = window.templ.dismiss.useDismiss({
      floating: content,
      reference: triggersFor(content),
      // Gofer: templUI's DisableClickAway and DisableESC.
      outsidePress: !content.hasAttribute("data-templ-disable-click-away"),
      escapeKey: !content.hasAttribute("data-templ-disable-esc"),
      outsidePressEvent: { mouse: "intentional", touch: "sloppy" },
      onOpenChange: (open, reason, event) => requestOpenChange(content, open, { reason, event }),
    });
    startFocusManager(content);

    // Positioned first, then the enter animation plays in place.
    const finish = () => {
      const popup = popupFor(content);
      if (content.hidden) return;
      window.templ.transition.open(partsOf(content));
      const trigger = triggerFor(content);
      if (trigger && isOpenedByTrigger(trigger, content)) {
        trigger.setAttribute("aria-expanded", "true");
        trigger.setAttribute("data-popup-open", "");
        // pressableTriggerOpenStateMapping: pressed only when a press opened it.
        if (!content._templProgrammaticOpen) trigger.setAttribute("data-pressed", "");
      }
    };
    startAutoPositioning(content).then(finish, finish);
  }

  // details { reason, event } of the close, for the focus manager.
  function close(target, details) {
    const content = resolve(target);
    if (!content || content.hidden) return;
    content._templProgrammaticOpen = false;
    content._templDismiss?.();
    content._templDismiss = null;
    content._templFocus?.close(details);
    // Positioned until it unmounts, like Base UI. Unmounting the focus
    // manager returns focus.
    triggersFor(content).forEach((trigger) => trigger.removeAttribute("aria-controls"));
    window.templ.transition.close(partsOf(content), popupFor(content), () => {
      stopAutoPositioning(content);
      stopFocusManager(content);
      if (content.matches(":popover-open")) content.hidePopover();
      content.hidden = true;
      content._templAnchor = null;
      unportal(content);
    });
    const trigger = triggerFor(content);
    if (trigger) {
      trigger.setAttribute("aria-expanded", "false");
      trigger.removeAttribute("data-popup-open");
      trigger.removeAttribute("data-pressed");
    }
  }

  function closeAll() {
    allContents().forEach((content) => close(content));
  }

  function closeNearest(element) {
    if (!element) return;
    const trigger = triggerOf(element);
    const inner = element.querySelector && element.querySelector(POPUP);
    const content =
      positionerOf(element) ||
      (trigger && contentFor(trigger)) ||
      (inner && isPositioner(inner.parentElement) ? inner.parentElement : null);
    if (content) requestOpenChange(content, false);
  }

  // interactionType is how the trigger opened it (useOpenInteractionType),
  // null for a programmatic open.
  function toggle(target, interactionType = null) {
    const content = resolve(target);
    if (!content) return;
    content._templOpenMethod = interactionType;
    requestOpenChange(content, !isOpen(content));
  }

  // Pointer interactions toggle and dismiss on PRESS, exactly like Base UI.
  // Click is never used for open/close, so the stray click the browser fires
  // on body when the popup ends up under the released pointer is harmless.
  // PopoverTrigger's useClick with its default click event, on every trigger
  // of the popover.
  function listenForClick(content) {
    // Gofer: anchors are placed against, never pressed.
    const cleanups = triggersFor(content).filter((trigger) => trigger.matches("[data-base-ui-click-trigger]")).map((trigger) =>
      window.templ.click.useClick(trigger, {
        isOpen: () => isOpen(content),
        onOpenChange(nextOpen, event, pointerType) {
          if (trigger.disabled) return;
          content._templOpenMethod = pointerType || "keyboard";
          requestOpenChange(content, nextOpen);
        },
      }),
    );
    return () => cleanups.forEach((cleanup) => cleanup());
  }

  // Gofer: templUI's hover popover. A mouse resting on a hover trigger opens
  // it after 100 ms; leaving both the trigger and the popup closes it after
  // 200 ms, so the mouse can cross the gap between them.
  function listenForHover(content) {
    const triggers = triggersFor(content).filter((trigger) => trigger.matches("[data-popover-open-on-hover]"));
    if (!triggers.length) return null;
    const popup = popupFor(content);
    let enter = null;
    let leave = null;
    const inside = (node) => !!node && (popup.contains(node) || triggers.some((trigger) => trigger.contains(node)));
    const onOver = (event) => {
      if (event.pointerType !== "mouse" || inside(event.relatedTarget)) return;
      clearTimeout(leave);
      if (isOpen(content)) return;
      const trigger = triggers.find((item) => item.contains(event.target));
      if (!trigger) return;
      clearTimeout(enter);
      enter = setTimeout(() => {
        content._templAnchor = trigger;
        content._templProgrammaticOpen = true;
        content._templOpenMethod = null;
        requestOpenChange(content, true);
      }, 100);
    };
    const onOut = (event) => {
      if (event.pointerType !== "mouse" || inside(event.relatedTarget)) return;
      clearTimeout(enter);
      clearTimeout(leave);
      leave = setTimeout(() => requestOpenChange(content, false), 200);
    };
    // A touch screen has no hover: a tap on the trigger opens and closes it,
    // as templUI's did. So does the keyboard, whose click has no press and a
    // detail of 0.
    let pressType = "";
    const onDown = (event) => {
      pressType = event.pointerType;
    };
    const onClick = (event) => {
      const type = pressType || (event.detail === 0 ? "keyboard" : "");
      pressType = "";
      if (!type || type === "mouse" || !triggers.some((trigger) => trigger.contains(event.target))) return;
      clearTimeout(enter);
      clearTimeout(leave);
      content._templAnchor = triggers.find((item) => item.contains(event.target));
      content._templProgrammaticOpen = true;
      content._templOpenMethod = type;
      requestOpenChange(content, !isOpen(content));
    };
    const parts = [...triggers, popup];
    parts.forEach((part) => {
      part.addEventListener("pointerover", onOver);
      part.addEventListener("pointerout", onOut);
    });
    triggers.forEach((trigger) => {
      trigger.addEventListener("pointerdown", onDown);
      trigger.addEventListener("click", onClick);
    });
    return () => {
      clearTimeout(enter);
      clearTimeout(leave);
      parts.forEach((part) => {
        part.removeEventListener("pointerover", onOver);
        part.removeEventListener("pointerout", onOut);
      });
      triggers.forEach((trigger) => {
        trigger.removeEventListener("pointerdown", onDown);
        trigger.removeEventListener("click", onClick);
      });
    };
  }

  // Content stays in its hidden portal node until it opens. It unmounts with
  // its portal owner: a portaled one is removed from <body> then.
  window.templ.lifecycle.register(POPUP, {
    init(popup) {
      const content = popup.parentElement;
      const trigger = isPositioner(content) && triggerFor(content);
      if (!trigger) return;
      content._templClickCleanup = listenForClick(content);
      // Gofer: the popup fires the positioner's toggle, as templUI's content
      // did being the popover itself, so data-on-toggle on it still runs.
      content._templToggleRelay = (event) => {
        if (event.target === content) popup.dispatchEvent(new ToggleEvent("toggle", { oldState: event.oldState, newState: event.newState }));
      };
      content.addEventListener("toggle", content._templToggleRelay);
      content._templHoverCleanup = listenForHover(content);
      // Server-side open state (Base UI open or defaultOpen).
      if (content.getAttribute("data-templ-open") === "true" || content.hasAttribute("data-templ-default-open")) {
        open(content);
      }
    },
    destroy(popup) {
      const content = popup.parentElement;
      if (!isPositioner(content)) return;
      content._templClickCleanup?.();
      content._templHoverCleanup?.();
      if (content._templToggleRelay) content.removeEventListener("toggle", content._templToggleRelay);
      content._templDismiss?.();
      stopAutoPositioning(content);
      stopFocusManager(content);
      if (content.matches(":popover-open")) content.hidePopover();
    },
  });

  window.templ = window.templ || {};
  window.templ.popover = {
    // Gofer: anchor places it at another element than its trigger, such as
    // where a menu was asked for; it moves there when already open.
    open(target, anchor = null) {
      // Gofer: on phones a mobile-sheet popover opens in the phone sheet
      // (drawer/phone_sheet.js), which the API asks about first.
      const sheet = window.templ.phoneSheet;
      if (sheet?.holds(target)) return;
      const content = resolve(target);
      if (!content || sheet?.take(content)) return;
      if (isOpen(content)) {
        if (anchor && anchor !== content._templAnchor) {
          content._templAnchor = anchor;
          startAutoPositioning(content);
        }
        return;
      }
      content._templProgrammaticOpen = true;
      content._templOpenMethod = null;
      content._templAnchor = anchor;
      open(target);
    },
    close(target, details) {
      if (window.templ.phoneSheet?.holds(target)) window.templ.phoneSheet.close();
      else close(target, details);
    },
    closeAll() {
      window.templ.phoneSheet?.close();
      closeAll();
    },
    closeNearest(element) {
      if (window.templ.phoneSheet?.holds(element)) window.templ.phoneSheet.close();
      else closeNearest(element);
    },
    toggle(target, interactionType) {
      if (window.templ.phoneSheet?.holds(target)) window.templ.phoneSheet.close();
      else toggle(target, interactionType);
    },
    // Gofer: places an open popover again, after its anchor moved.
    update(target) {
      const content = resolve(target);
      if (content && isOpen(content)) startAutoPositioning(content);
    },
    isOpen: (c) => {
      if (window.templ.phoneSheet?.holds(c)) return true;
      c = resolve(c);
      return !!c && isOpen(c);
    },
  };
})();
