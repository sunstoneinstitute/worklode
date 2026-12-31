import { expect, test } from "vitest"
import { isCurrentItem, PROJECT_NAV_ITEMS, projectNavItems } from "./project-nav"

test("links Progress only for a project that has a spec", () => {
  const labels = (hasSpecs: boolean) => projectNavItems(hasSpecs).map((item) => item.label)
  expect(labels(true)).toContain("Progress")
  expect(labels(false)).toEqual(labels(true).filter((label) => label !== "Progress"))
  expect(labels(false)).toContain("Tasks")
})

test("the form for a new deliverable belongs to Deliverables", () => {
  const current = (path: string) => PROJECT_NAV_ITEMS.filter((item) => isCurrentItem(`/projects/p1${path}`, "/projects/p1", item)).map((item) => item.label)
  expect(current("/deliverables/new")).toEqual(["Deliverables"])
  expect(current("/milestones")).toEqual(["Milestones"])
})
