// The tables and the code of a body scroll in their own boxes. A box that holds
// more than it shows is a stop for Tab, so the arrow keys scroll it, and its
// class shades the edge the content goes on past (WL-RULE-335).

const BOXES = '.tableWrapper, .bn-table-box, [data-content-type="codeBlock"] pre, .bn-html pre:not(.mermaid)'

function mark(box: HTMLElement) {
  const more = box.scrollWidth > box.clientWidth + 1
  if (more === box.classList.contains("scroll-hint")) return
  box.classList.toggle("scroll-hint", more)
  if (!more) return ["tabindex", "role", "aria-label"].forEach((name) => box.removeAttribute(name))
  box.tabIndex = 0
  box.role = "group"
  box.ariaLabel = box.matches("pre") ? "Code" : "Table"
}

/** Marks every box inside `root` that scrolls, as long as it does. Returns the cleanup. */
export function watchScrollBoxes(root: ParentNode): () => void {
  const boxes = [...root.querySelectorAll<HTMLElement>(BOXES)]
  if (!boxes.length || !("ResizeObserver" in window)) return () => {}
  const observer = new ResizeObserver((entries) => entries.forEach(({ target }) => mark(target.closest<HTMLElement>(BOXES)!)))
  for (const box of boxes) {
    observer.observe(box)
    // What it holds can grow while the box stays, as when a font arrives
    const content = box.querySelector("table, code")
    if (content) observer.observe(content)
  }
  return () => observer.disconnect()
}
