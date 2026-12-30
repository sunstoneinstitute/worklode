import { expect, test } from "vitest"
import { projectNavItems } from "./project-nav"

test("links Progress only for a project that has a spec", () => {
  const labels = (hasSpecs: boolean) => projectNavItems(hasSpecs).map((item) => item.label)
  expect(labels(true)).toContain("Progress")
  expect(labels(false)).toEqual(labels(true).filter((label) => label !== "Progress"))
  expect(labels(false)).toContain("Tasks")
})
