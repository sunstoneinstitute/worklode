import "@testing-library/jest-dom/vitest"
import { configure } from "@testing-library/react"
import { toast } from "sonner"
import { afterAll, afterEach, beforeAll } from "vitest"
import { pageSession } from "@/api/session"
import { AIM } from "@/hooks/use-aimed"
import { resetMocks } from "@/mocks/all"
import { server } from "@/mocks/node"

// A shared CI runner can take over a second to load a lock and mount BlockNote;
// the 1000 ms default made the editor waits flaky (WL-1448)
configure({ asyncUtilTimeout: 5000 })

// A test clicks the moment something is there; a person needs longer to aim
AIM.ms = 0

// Every test talks to the mock API; an unmocked request is a test bug
beforeAll(() => server.listen({ onUnhandledRequest: "error" }))
afterEach(() => {
  server.resetHandlers()
  resetMocks()
  pageSession.reset()
})
afterAll(async () => {
  server.close()
  // sonner removes a closed toast 200 ms later and never cancels that timer, which fails the file if its window is gone
  if (toast.getHistory().length) await new Promise((done) => setTimeout(done, 250))
})

// Mock ResizeObserver for cmdk and other libraries
globalThis.ResizeObserver = class ResizeObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
} as any

// Mock Element.prototype.scrollIntoView for cmdk
if (!Element.prototype.scrollIntoView) {
  Element.prototype.scrollIntoView = () => {}
}

// Radix Select uses pointer capture, which jsdom doesn't implement
if (!Element.prototype.hasPointerCapture) {
  Element.prototype.hasPointerCapture = () => false
  Element.prototype.setPointerCapture = () => {}
  Element.prototype.releasePointerCapture = () => {}
}

// jsdom has no modal dialogs; the jump box opens one
if (!HTMLDialogElement.prototype.showModal) {
  HTMLDialogElement.prototype.showModal = function () {
    this.open = true
  }
  HTMLDialogElement.prototype.close = function () {
    this.open = false
    this.dispatchEvent(new Event("close"))
  }
}

// jsdom has no matchMedia; default to "no match" (tests can stub their own)
if (!window.matchMedia) {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
    dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia
}

// jsdom's scrollTo only logs "not implemented"; the router's scroll
// restoration calls it on every navigation
window.scrollTo = (() => {}) as typeof window.scrollTo
