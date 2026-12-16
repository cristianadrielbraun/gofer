// Pendant of React mount and unmount. A Base UI part mounts when React renders
// it and unmounts when React removes it, and a portaled part stays mounted as
// long as the element that rendered it. Here one MutationObserver does that
// for every component: init(el) runs once when an element matching the
// selector appears, destroy(el) once when it is gone.
//
// Gofer's copy: the observer looks for new parts only inside the nodes that
// were added, instead of searching the whole document once per registered
// part on every change. Large lists add and remove rows all the time, and
// those searches were most of the cost. Which parts mount and unmount is
// unchanged; see scripts/test-component-lifecycle.cjs.
(function () {
  "use strict";

  const components = [];

  // Portal nodes seen so far. A portaled subtree is not inside its owner, so
  // when an owner comes back into the document its portal is searched too.
  const portals = new Set();

  // A portaled subtree lives as long as its declaration site (portal owner),
  // like React unmounts a portal with the component that rendered it. An
  // owner declares one portal node: a re-render that puts a new one in its
  // place (a morph that keeps the owner) unmounts the one portaled before.
  function mounted(el) {
    if (!el.isConnected) return false;
    for (let node = el; node; node = node.parentElement) {
      const owner = node._templPortalOwner;
      if (owner && (!mounted(owner) || replaced(node, owner))) return false;
    }
    return true;
  }

  function replaced(node, owner) {
    const declared = owner.querySelector(":scope > [data-base-ui-portal]");
    return !!declared && declared !== node;
  }

  function unmountGone(component) {
    for (const el of component.elements) {
      if (mounted(el)) continue;
      component.elements.delete(el);
      component.destroy?.(el);
    }
  }

  function mount(component, el) {
    if (component.elements.has(el) || !mounted(el)) return;
    component.elements.add(el);
    component.init?.(el);
  }

  function mountWithin(component, root) {
    if (root.matches(component.selector)) mount(component, root);
    for (const el of root.querySelectorAll(component.selector)) mount(component, el);
  }

  function sync(component) {
    unmountGone(component);
    for (const el of document.querySelectorAll(component.selector)) mount(component, el);
  }

  function rememberPortals(root) {
    if (root.hasAttribute("data-base-ui-portal")) portals.add(root);
    for (const node of root.querySelectorAll("[data-base-ui-portal]")) portals.add(node);
  }

  // roots lists the connected elements a batch of changes added, plus the
  // portals whose owner is inside one of them.
  function addedRoots(records) {
    const roots = [];
    for (const record of records) {
      for (const node of record.addedNodes) {
        if (node.nodeType !== 1 || !node.isConnected) continue;
        roots.push(node);
        rememberPortals(node);
      }
    }
    for (const portal of portals) {
      if (!portal.isConnected) {
        portals.delete(portal);
        continue;
      }
      const owner = portal._templPortalOwner;
      if (owner && roots.some((root) => root !== portal && root.contains(owner))) roots.push(portal);
    }
    return roots;
  }

  // register(selector, { init, destroy }) wires every matching element that
  // is in the document now and every one that appears later.
  function register(selector, { init, destroy } = {}) {
    const component = { selector, init, destroy, elements: new Set() };
    components.push(component);
    if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", () => sync(component));
    else sync(component);
  }

  new MutationObserver((records) => {
    const roots = addedRoots(records);
    for (const component of components) {
      unmountGone(component);
      for (const root of roots) mountWithin(component, root);
    }
  }).observe(document.documentElement, { childList: true, subtree: true });

  window.templ = window.templ || {};
  window.templ.lifecycle = { register };
})();
