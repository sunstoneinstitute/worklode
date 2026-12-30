import { render } from "@testing-library/react"
import { expect, it } from "vitest"
import { Prose } from "./Prose"

it.each([
  ["**A `code` title**\n\nText", "<strong>A <code>code</code> title</strong>\n\nText"],
  ["`a ** b` and **x**", "<code>a ** b</code> and <strong>x</strong>"],
  ["2**3 is not 4**5", "2**3 is not 4**5"],
  ["an open ** or ` alone", "an open ** or ` alone"],
  ["<b>x</b>", "&lt;b&gt;x&lt;/b&gt;"],
])("sets %j", (text, html) => {
  const { container } = render(<Prose text={text} />)
  expect(container.querySelector("p")!.innerHTML.replace(/ class="[^"]*"/g, "")).toBe(html)
})

it("sets a fenced block as it is written", () => {
  const { container } = render(<Prose text={"Use:\n\n```go\n**x** := `y`\n```\nDone"} />)
  expect(container.querySelector("pre")).toHaveTextContent("**x** := `y`")
  expect([...container.querySelectorAll("p")].map((p) => p.textContent)).toEqual(["Use:", "Done"])
})
