import { fireEvent, screen, waitFor } from "@testing-library/react"
import { beforeEach, expect, test, vi } from "vitest"
import { queryKeys } from "@/api/queries"
import { renderWithRouter } from "@/test/render"
import type { Blocks } from "./BodyEditor"
import { BodyView } from "./BodyView"

const measured = vi.hoisted(() => [] as { sheets: number; styles: number; stroke: string }[])
const mermaid = vi.hoisted(() => ({
  initialize: vi.fn(),
  // As mermaid does: its <style> and its style attributes are there while it measures
  render: vi.fn(async (id: string, code: string, stage: Element) => {
    const svg = stage.appendChild(document.createElementNS("http://www.w3.org/2000/svg", "svg"))
    svg.id = id
    const style = document.createElement("style")
    style.textContent = `#${id} rect { fill: red }`
    svg.insertBefore(style, svg.firstChild)
    const rect = svg.appendChild(document.createElementNS("http://www.w3.org/2000/svg", "rect"))
    rect.setAttribute("style", "stroke: blue")
    measured.push({ sheets: document.adoptedStyleSheets.length, styles: svg.querySelectorAll("style").length, stroke: rect.style.stroke })
    if (code.includes("mistake")) throw new Error("Parse error")
    svg.append(code.trim())
    return { svg: stage.innerHTML }
  }),
}))
vi.mock("mermaid", () => ({ default: mermaid }))

// jsdom has no constructed stylesheets
beforeEach(() => {
  Object.defineProperty(document, "adoptedStyleSheets", { value: [], writable: true, configurable: true })
  vi.stubGlobal("CSSStyleSheet", class { replaceSync() {} })
  return () => vi.unstubAllGlobals()
})

const text = (value: string) => [{ type: "text", text: value, styles: {} }]
const show = (blocks: unknown[], path?: string) => renderWithRouter(<BodyView blocks={blocks as Blocks} />, { path })

test("Markdown the editor has no block for shows as the server rendered it", async () => {
  await show([
    { type: "source", props: { markdown: "<details>…", html: "<details><summary>Why?</summary><p>Because.</p></details>" } },
    { type: "source", props: { markdown: "<div>raw</div>" } },
  ])
  expect(screen.getByText("Why?").tagName).toBe("SUMMARY")
  expect(screen.getByText("<div>raw</div>")).toBeInTheDocument()
})

test("a checkbox is named by its item, drawn as a block or as HTML", async () => {
  await show([
    { type: "checkListItem", props: { checked: true }, content: text("Order the cake"), children: [{ type: "checkListItem", content: text("Ask for candles") }] },
    { type: "source", props: { markdown: "- [ ] …", html: '<ul><li><input type="checkbox" disabled=""> Press <kbd>Enter</kbd>\n<ul><li><input type="checkbox" disabled=""> Twice</li></ul></li></ul>' } },
  ])
  const names = screen.getAllByRole("checkbox").map((box) => box.ariaLabel ?? document.getElementById(box.getAttribute("aria-labelledby")!)?.textContent)
  expect(names).toEqual(["Order the cake", "Ask for candles", "Press Enter", "Twice"])
  expect(screen.getByRole("checkbox", { name: "Order the cake" })).toBeChecked()
})

test("one list item drawn as HTML is set as the items around it, and a table in HTML has a box to scroll in", async () => {
  await show([
    { type: "source", props: { markdown: "1. …", html: '<ol start="2"><li>Two</li></ol>' } },
    { type: "source", props: { markdown: "<ul>…", html: "<ul><li>A</li><li>B</li></ul>" } },
    { type: "source", props: { markdown: "|…", html: "<table><tbody><tr><td>Cell</td></tr></tbody></table>" } },
  ])
  expect(screen.getByText("Two").closest(".bn-html")).toHaveClass("bn-item")
  expect(screen.getByText("A").closest(".bn-html")).not.toHaveClass("bn-item")
  expect(screen.getByRole("table").parentElement).toHaveClass("bn-table-box")
})

test("a link to a page of the app opens there, and any other is left to the browser", async () => {
  const { router, queryClient } = await show([{
    type: "paragraph",
    content: [
      { type: "link", href: "/rules/WL-REQ-12", content: text("WL-REQ-12") },
      { type: "link", href: "/WL-MILE-1", content: text("WL-MILE-1") },
    ],
  }])
  queryClient.setQueryData(queryKeys.projects.list, [{ id: "p1", key: "WL" }])
  const rule = screen.getByRole("link", { name: "WL-REQ-12" })
  expect(rule).not.toHaveAttribute("target")
  // A new tab is the browser's
  fireEvent.click(rule, { ctrlKey: true })
  expect(router.state.location.pathname).toBe("/")
  fireEvent.click(rule)
  await waitFor(() => expect(router.state.location.pathname).toBe("/projects/p1/rule/12"))
  // fireEvent returns false when the click was prevented
  expect(fireEvent.click(screen.getByRole("link", { name: "WL-MILE-1" }))).toBe(true)
})

test("a mermaid block is measured and drawn with the styles the page's policy would refuse", async () => {
  const { setAttribute } = Element.prototype
  const { insertBefore } = Node.prototype
  const { unmount } = await show([{ type: "codeBlock", props: { language: "mermaid" }, content: text("flowchart LR\n") }])
  await waitFor(() => expect(document.querySelector('.bn-drawing[data-state="drawn"] svg')).toHaveTextContent("flowchart LR"))
  expect(mermaid.initialize).toHaveBeenLastCalledWith(expect.objectContaining({ securityLevel: "strict" }))
  expect(measured.at(-1)).toEqual({ sheets: 1, styles: 0, stroke: "blue" })
  expect(document.querySelector(".bn-drawing style")).not.toBeInTheDocument()
  expect(document.adoptedStyleSheets).toHaveLength(1)
  // The page's own functions are back
  expect(Element.prototype.setAttribute).toBe(setAttribute)
  expect(Node.prototype.insertBefore).toBe(insertBefore)
  unmount()
  expect(document.adoptedStyleSheets).toHaveLength(0)
})

test("a diagram that cannot be drawn shows its source and says why", async () => {
  await show([
    { type: "codeBlock", props: { language: "mermaid" }, content: text("mistake") },
    { type: "source", props: { markdown: "x", html: '<pre class="mermaid">flowchart TD</pre>' } },
    { type: "codeBlock", props: { language: "python" }, content: text("mistake = 1") },
  ])
  expect(await screen.findByText(/has a mistake in its source/)).toBeInTheDocument()
  expect(screen.getByText("mistake")).toBeInTheDocument()
  await waitFor(() => expect(document.querySelector(".bn-html pre.mermaid svg")).toHaveTextContent("flowchart TD"))
  expect(screen.getByText("mistake = 1")).toBeInTheDocument()
  // The one that failed left no styles behind
  expect(document.adoptedStyleSheets).toHaveLength(1)
})
