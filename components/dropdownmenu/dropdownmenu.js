(function () {
  // shadcn's dropdown menu on Base UI's Menu: a root menu with its MenuTrigger
  // (components/baseui/menu_root.js). Base UI's MenuTrigger renders no
  // identifier: a menu trigger is whatever has aria-haspopup="menu" and links
  // a menu popup (data-templ-controls). The element may carry another
  // component's slot (sidebar.MenuButton).
  const root = window.templ.menuRoot.create({
    slot: "dropdown-menu",
    event: "dropdownmenu",
    trigger: '[aria-haspopup="menu"][data-templ-controls]',
    // Gofer: templUI's submenu placement, overlapping its menu by 4 px with
    // their tops level (shadcn's: 0 and -3).
    subPositioning: { side: "right", align: "start", sideOffset: -4, alignOffset: 0 },
  });
  const { menu } = root;

  // Gofer: the menu of an id, of an element in it, or the positioner itself.
  function resolve(target) {
    if (!target) return null;
    if (typeof target === "string") return menu.positionerById(target);
    if (menu.isPositioner(target)) return target;
    return menu.positionerOf(target);
  }

  // Gofer: what app.js opens and closes menus with, as it did with
  // window.tui.popover.
  // On phones a mobile-sheet menu opens in the phone sheet
  // (drawer/phone_sheet.js), which these ask about first.
  window.templ.dropdownmenu = {
    open(target) {
      if (window.templ.phoneSheet?.holds(target)) return;
      const content = resolve(target);
      if (content) root.requestOpenChange(content, true, { reason: "imperative-action" });
    },
    close(target) {
      if (window.templ.phoneSheet?.holds(target)) {
        window.templ.phoneSheet.close();
        return;
      }
      const content = resolve(target);
      if (content) root.requestOpenChange(content, false, { reason: "imperative-action" });
    },
    closeAll() {
      window.templ.phoneSheet?.close();
      menu.allPositioners().forEach((content) => root.requestOpenChange(content, false, { reason: "imperative-action" }));
    },
    isOpen(target) {
      return !!window.templ.phoneSheet?.holds(target) || menu.isOpen(resolve(target));
    },
  };

  // Gofer: an item in a popover drawn as a menu (the context menus) closes
  // that popover when pressed, as templUI's dropdown items did, unless it
  // keeps the menu open (CloseOnClick false) or opens a submenu.
  document.addEventListener("click", (e) => {
    const item = e.target instanceof Element && e.target.closest('[data-slot="dropdown-menu-item"]');
    if (!item || item.getAttribute("data-templ-close-on-click") === "false") return;
    if (item.getAttribute("aria-disabled") === "true" || menu.positionerOf(item)) return;
    const popup = item.closest('[data-slot="popover-content"]');
    if (popup && window.templ.popover?.isOpen(popup.id)) window.templ.popover.close(popup.id);
  });
})();
