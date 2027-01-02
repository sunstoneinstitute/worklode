import { beforeEach, expect, test, vi } from "vitest"
import { watchScrollBoxes } from "./scroll-boxes"

let resized: (el: Element) => void
const disconnect = vi.fn()
beforeEach(() => {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe = vi.fn()
      disconnect = disconnect
      constructor(call: (entries: { target: Element }[]) => void) {
        resized = (target) => call([{ target }])
      }
    },
  )
  return () => vi.unstubAllGlobals()
})

function box(html: string, selector: string) {
  const root = document.createElement("div")
  root.innerHTML = html
  const el = root.querySelector<HTMLElement>(selector)!
  const size = (content: number) => Object.defineProperties(el, { scrollWidth: { value: content, configurable: true }, clientWidth: { value: 300, configurable: true } })
  return { root, el, size }
}

test.each([
  ["Table", '<div class="tableWrapper"><table></table></div>', ".tableWrapper"],
  ["Table", '<div class="bn-table-box"><table></table></div>', ".bn-table-box"],
  ["Code", '<div data-content-type="codeBlock"><pre><code>a</code></pre></div>', "pre"],
  ["Code", '<div class="bn-html"><pre><code>a</code></pre></div>', "pre"],
])("a %s wider than its box is a stop for Tab with a name, for as long as it is", (name, html, selector) => {
  const { root, el, size } = box(html, selector)
  const stop = watchScrollBoxes(root)
  size(300)
  resized(el)
  expect(el).not.toHaveAttribute("tabindex")
  size(900)
  resized(el.querySelector("table, code")!)
  expect(el).toHaveClass("scroll-hint")
  expect(el).toHaveAttribute("tabindex", "0")
  expect(el).toHaveAccessibleName(name)
  size(300)
  resized(el)
  expect(el).not.toHaveClass("scroll-hint")
  expect(el).not.toHaveAttribute("tabindex")
  expect(el).not.toHaveAttribute("role")
  stop()
  expect(disconnect).toHaveBeenCalled()
})
