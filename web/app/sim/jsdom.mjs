import { JSDOM } from "jsdom"

/** Makes Node look enough like a browser for ProseMirror and React */
export function installDom() {
  const { window } = new JSDOM("<!doctype html><html><body></body></html>", { url: "http://localhost/", pretendToBeVisual: true })
  for (const name of Object.getOwnPropertyNames(window)) {
    // Node's own version stays, except of what jsdom checks the class of
    if (name in globalThis && !["navigator", "Event", "EventTarget", "CustomEvent", "AbortController", "AbortSignal"].includes(name)) continue
    Object.defineProperty(globalThis, name, { value: window[name], configurable: true, writable: true })
  }
  Object.defineProperty(globalThis, "window", { value: globalThis, configurable: true, writable: true })
  globalThis.document = window.document
  globalThis.getComputedStyle = window.getComputedStyle.bind(window)
  for (const name of ["addEventListener", "removeEventListener", "dispatchEvent"]) globalThis[name] = window[name].bind(window)
  // jsdom lays nothing out
  class Nothing {
    observe() {}
    unobserve() {}
    disconnect() {}
  }
  globalThis.ResizeObserver = Nothing
  globalThis.IntersectionObserver = Nothing
  globalThis.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} })
  globalThis.scrollTo = () => {}
  const none = { x: 0, y: 0, width: 0, height: 0, top: 0, left: 0, right: 0, bottom: 0 }
  for (const proto of [window.Range.prototype, window.Text.prototype, window.Element.prototype]) Object.assign(proto, { getClientRects: () => [], getBoundingClientRect: () => ({ ...none, toJSON: () => none }) })
  Object.assign(window.document, { elementFromPoint: () => null, elementsFromPoint: () => [] })
  window.Element.prototype.scrollIntoView = () => {}
  globalThis.innerWidth = 1280
}
