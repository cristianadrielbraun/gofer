(function () {
  "use strict";

  const ROOT = '[data-slot="tabs"]';
  const LIST = '[data-slot="tabs-list"]';
  const TAB = '[data-slot="tabs-trigger"]';
  const PANEL = '[data-slot="tabs-content"]';

  // Parts of this root only, never those of a nested tabs.
  function partsOf(root, selector) {
    return [...root.querySelectorAll(selector)].filter((el) => el.closest(ROOT) === root);
  }

  function isDisabled(tab) {
    return tab.getAttribute("aria-disabled") === "true";
  }

  function activeValue(root) {
    const tab = partsOf(root, TAB).find((t) => t.hasAttribute("data-active"));
    return tab ? tab.getAttribute("data-templ-value") : null;
  }

  // TabsRoot's computeActivationDirection: where the new tab sits from the
  // previous one along Base UI's orientation, "none" when level or until the
  // first change. Root, list, tabs and panels render it.
  function activationDirection(root, previous, next) {
    if (!previous || !next) return "none";
    const a = previous.getBoundingClientRect();
    const b = next.getBoundingClientRect();
    if (partsOf(root, LIST)[0]?.getAttribute("data-orientation") === "vertical") {
      return b.top < a.top ? "up" : b.top > a.top ? "down" : "none";
    }
    return b.left < a.left ? "left" : b.left > a.left ? "right" : "none";
  }

  // Update tab state. Gofer: animate false places the indicator without a
  // slide, as when the tabs are set up.
  function setActiveTab(root, value, animate = true) {
    if (!root) return;
    const tabs = partsOf(root, TAB);
    const shown = partsOf(root, PANEL).find((p) => p.getAttribute("data-templ-value") === value);
    const panelChanged = !!shown && shown.classList.contains("hidden");
    const previous = tabs.find((t) => t.hasAttribute("data-active"));
    const next = tabs.find((t) => t.getAttribute("data-templ-value") === value);
    if (previous && next && previous !== next) {
      const direction = activationDirection(root, previous, next);
      [root, ...partsOf(root, LIST), ...tabs, ...partsOf(root, PANEL)].forEach((el) =>
        el.setAttribute("data-activation-direction", direction));
    }
    tabs.forEach((trigger) => {
      const isActive = trigger.getAttribute("data-templ-value") === value;
      // Base UI marks the selected tab with a bare data-active attribute;
      // the styles select on it.
      trigger.toggleAttribute("data-active", isActive);
      trigger.toggleAttribute("data-composite-item-active", isActive);
      trigger.setAttribute("aria-selected", isActive ? "true" : "false");
      // TabsTab names its panel while that is mounted, the active one.
      const panel = isActive && partsOf(root, PANEL).find((p) => p.getAttribute("data-templ-value") === value);
      if (panel) trigger.setAttribute("aria-controls", panel.id);
      else trigger.removeAttribute("aria-controls");
    });
    partsOf(root, PANEL).forEach((content) => {
      const isActive = content.getAttribute("data-templ-value") === value;
      content.toggleAttribute("data-hidden", !isActive);
      content.classList.toggle("hidden", !isActive);
      content.setAttribute("tabindex", isActive ? "0" : "-1");
    });
    showGoferState(root, tabs, value, shown, panelChanged && animate, animate);
    // TabsTab keeps the highlight on the active tab, unless the focus is in
    // the list, where it stays relative to the focused tab, and never on a
    // disabled tab.
    const list = partsOf(root, LIST)[0];
    const index = tabs.findIndex((t) => t.getAttribute("data-templ-value") === value);
    if (!list?._templComposite || index === -1 || isDisabled(tabs[index])) return;
    if (list.contains(document.activeElement)) return;
    list._templComposite.highlight(index);
  }

  function requestValueChange(root, value) {
    if (!root || activeValue(root) === value) return;
    const accepted = root.dispatchEvent(
      new CustomEvent("tabs-value-change", {
        bubbles: true,
        cancelable: true,
        detail: { value },
      }),
    );
    // Controlled: the Base UI value prop on the root, the owner commits.
    if (!accepted || root.hasAttribute("data-templ-value")) return;
    setActiveTab(root, value);
    followPath(root, value);
  }

  // ----- Gofer: templUI's tabs as Gofer had them -------------------------------

  // One box slides under the active tab of a list (data-tabs-indicator),
  // instead of each tab drawing its own active background: the themes style
  // it. The tabs themselves stay transparent above it.
  function resetTriggerChrome(trigger, isActive) {
    trigger.style.position = "relative";
    trigger.style.zIndex = "1";
    trigger.style.background = isActive ? "transparent" : "";
    trigger.style.boxShadow = "none";
    trigger.style.borderColor = "transparent";
  }

  function showGoferState(root, tabs, value, panel, animatePanel, animate) {
    tabs.forEach((trigger) => resetTriggerChrome(trigger, trigger.getAttribute("data-templ-value") === value));
    // A panel shown by a click can come in like a section of the page
    // (data-tabs-animate-content), unless motion is reduced.
    if (animatePanel && root.hasAttribute("data-tabs-animate-content") && typeof animateSectionContent === "function" &&
      !(window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches)) {
      animateSectionContent(panel);
    }
    // An indicator already on value has nowhere to go, so nothing is
    // measured; its list's ResizeObserver follows any change of size.
    const indicator = partsOf(root, LIST)[0]?.querySelector("[data-tabs-indicator]");
    if (indicator && indicator.dataset.tabsPlaced === value) return;
    queueIndicator(root, animate);
  }

  // A list's indicator is placed again whenever the list changes size: when
  // it is first shown after starting out hidden, its font loads, or the page
  // narrows. Nothing else needs to measure it.
  const listResizes =
    typeof ResizeObserver === "function"
      ? new ResizeObserver((entries) => {
          entries.forEach((entry) => {
            const root = entry.target.closest(ROOT);
            if (!root || !entry.target.isConnected) return;
            const spot = measureIndicator(root);
            if (spot) placeIndicators([spot], false);
          });
        })
      : null;

  // Whether lists without an indicator yet are statically positioned, read
  // for all of them before prepareIndicator writes to any.
  function staticLists(lists) {
    return lists.map((list) => !list.querySelector("[data-tabs-indicator]") && getComputedStyle(list).position === "static");
  }

  function prepareIndicator(list, isStatic) {
    let indicator = list.querySelector("[data-tabs-indicator]");
    if (indicator) return indicator;
    if (listResizes) listResizes.observe(list);
    if (isStatic) list.style.position = "relative";
    indicator = document.createElement("div");
    indicator.setAttribute("data-tabs-indicator", "true");
    Object.assign(indicator.style, {
      position: "absolute",
      left: "0",
      top: "3px",
      height: "calc(100% - 6px)",
      borderRadius: "calc(var(--radius) - 3px)",
      background: "var(--background)",
      border: "1px solid var(--border)",
      boxShadow: "var(--shadow-card)",
      transition: "transform 220ms ease, width 220ms ease",
      willChange: "transform, width",
      pointerEvents: "none",
      zIndex: "0",
    });
    list.prepend(indicator);
    return indicator;
  }

  // Where a root's indicator goes to show its active tab, read from the page.
  function measureIndicator(root) {
    const list = partsOf(root, LIST)[0];
    const indicator = list && list.querySelector("[data-tabs-indicator]");
    const active = partsOf(root, TAB).find((t) => t.hasAttribute("data-active"));
    if (!indicator || !active) return null;
    const listRect = list.getBoundingClientRect();
    const triggerRect = active.getBoundingClientRect();
    return { indicator, value: active.getAttribute("data-templ-value"), left: triggerRect.left - listRect.left, width: triggerRect.width };
  }

  // Moves indicators to their measured spots. Without animate they jump
  // there, all with one layout of the page. A list measured while hidden is
  // 0 wide and isn't marked placed, so showing it places it again.
  function placeIndicators(spots, animate) {
    if (!spots.length) return;
    const transitions = spots.map((spot) => spot.indicator.style.transition);
    spots.forEach((spot) => {
      spot.indicator.dataset.tabsPlaced = spot.width > 0 ? spot.value : "";
      if (!animate) spot.indicator.style.transition = "none";
      spot.indicator.style.width = `${spot.width}px`;
      spot.indicator.style.transform = `translateX(${spot.left}px)`;
    });
    if (animate) return;
    void spots[0].indicator.offsetHeight;
    spots.forEach((spot, i) => {
      spot.indicator.style.transition = transitions[i];
    });
  }

  // Indicators move in the next frame, all measured together and then
  // placed, so code that sets many tabs in a row, such as each message of a
  // conversation, never makes the page lay out in between.
  const queuedIndicators = new Map();
  let indicatorFrame = 0;

  function queueIndicator(root, animate) {
    // A slide asked for wins over a jump queued in the same frame.
    queuedIndicators.set(root, (queuedIndicators.get(root) ?? false) || animate);
    if (indicatorFrame) return;
    indicatorFrame = requestAnimationFrame(() => {
      indicatorFrame = 0;
      const jobs = [...queuedIndicators].filter(([root]) => root.isConnected && partsOf(root, LIST)[0]);
      queuedIndicators.clear();
      const lists = jobs.map(([root]) => partsOf(root, LIST)[0]);
      const statics = staticLists(lists);
      lists.forEach((list, i) => prepareIndicator(list, statics[i]));
      const jumps = [];
      const slides = [];
      jobs.forEach(([root, slide]) => {
        const spot = measureIndicator(root);
        if (spot) (slide ? slides : jumps).push(spot);
      });
      placeIndicators(jumps, false);
      placeIndicators(slides, true);
    });
  }

  // Loaded fonts change the tabs' widths, so every indicator is placed again
  // once.
  document.fonts?.ready.then(() => document.querySelectorAll(ROOT).forEach((root) => queueIndicator(root, false)));

  // Tabs with a path (data-tabs-path) follow the address: the first tab is
  // the path itself, each other one the path and its value.
  function pathOf(root, value) {
    const basePath = root.getAttribute("data-tabs-path");
    if (!basePath) return null;
    const first = partsOf(root, TAB)[0];
    return first && first.getAttribute("data-templ-value") === value ? basePath : basePath + value;
  }

  function followPath(root, value) {
    const path = pathOf(root, value);
    if (!path || activeValue(root) !== value || window.location.pathname === path) return;
    history.pushState({ pathTab: value }, "", path + window.location.search);
  }

  window.addEventListener("popstate", () => {
    const root = [...document.querySelectorAll(ROOT + "[data-tabs-path]")].find((r) =>
      window.location.pathname.startsWith(r.getAttribute("data-tabs-path").replace(/\/$/, "")));
    if (!root) return;
    const basePath = root.getAttribute("data-tabs-path");
    const suffix = window.location.pathname.slice(basePath.length).replace(/\/$/, "");
    const value = suffix || partsOf(root, TAB)[0]?.getAttribute("data-templ-value");
    if (value) setActiveTab(root, value, true);
  });

  // TabsTab's onClick.
  document.addEventListener("click", (e) => {
    const trigger = e.target.closest && e.target.closest(TAB);
    if (!trigger || isDisabled(trigger) || trigger.hasAttribute("data-active")) return;
    const value = trigger.getAttribute("data-templ-value");
    if (value) requestValueChange(trigger.closest(ROOT), value);
  });

  // TabsTab's onPointerDown: a press on a tab, and whether it is the main
  // button, for activateOnFocus.
  let isPressing = false;
  let isMainButton = false;
  document.addEventListener("pointerdown", (e) => {
    const trigger = e.target.closest && e.target.closest(TAB);
    if (!trigger || trigger.hasAttribute("data-active") || isDisabled(trigger)) return;
    isPressing = true;
    if (!e.button) {
      isMainButton = true;
      document.addEventListener("pointerup", () => {
        isPressing = false;
        isMainButton = false;
      }, { once: true });
    }
  });

  // TabsTab's onFocus: with activateOnFocus a tab focused by the keyboard,
  // touch or the main mouse button activates. Base UI's default leaves it off,
  // so the arrows move the focus and Enter or Space activate.
  document.addEventListener("focusin", (e) => {
    const trigger = e.target.closest && e.target.closest(TAB);
    if (!trigger || trigger.hasAttribute("data-active") || isDisabled(trigger)) return;
    const list = trigger.closest(LIST);
    if (!list?.hasAttribute("data-templ-activate-on-focus")) return;
    if (isPressing && !isMainButton) return;
    requestValueChange(trigger.closest(ROOT), trigger.getAttribute("data-templ-value"));
  });

  // Initialize active states: the server marks the active tab; an
  // uncontrolled root without one activates its first enabled tab.
  function init(root) {
    const value = activeValue(root);
    if (value !== null) {
      setActiveTab(root, value, false);
    } else if (!root.hasAttribute("data-templ-value")) {
      const first = partsOf(root, TAB).find((t) => !isDisabled(t));
      if (first) setActiveTab(root, first.getAttribute("data-templ-value"), false);
    }
    // TabsList's CompositeRoot: the arrows by orientation, Home and End, loop,
    // disabled tabs stay reachable (an empty disabledIndices).
    const list = partsOf(root, LIST)[0];
    if (!list) return;
    list._templComposite = window.templ.composite.useCompositeRoot(list, {
      items: () => partsOf(root, TAB),
      // The list's, Base UI's orientation, not the root's styling one.
      orientation: list.getAttribute("data-orientation") === "vertical" ? "vertical" : "horizontal",
      rtl: () => window.templ.direction.useDirection(list) === "rtl",
      enableHomeAndEndKeys: true,
      disabledIndices: [],
    });
  }

  function destroy(root) {
    const list = partsOf(root, LIST)[0];
    list?._templComposite?.cleanup();
    if (list) list._templComposite = null;
  }

  window.templ.lifecycle.register(ROOT, { init, destroy });

  // Expose public API: setActive(root, value) with the [data-slot=tabs] root
  // (Gofer: and animate, false to place the indicator without a slide).
  window.templ = window.templ || {};
  window.templ.tabs = {
    setActive: setActiveTab,
  };
})();
