import { expect, test } from "vitest"
import { createQueryClient } from "@/api/query-client"
import { queryKeys } from "@/api/queries"
import { appPath } from "./ref-path"

test("a ref leads to its page once its project is loaded", () => {
  const queryClient = createQueryClient({ test: true })
  expect(appPath("/rules/WL-REQ-12", queryClient)).toBeUndefined()
  queryClient.setQueryData(queryKeys.projects.detail("p1"), { id: "p1", key: "WL" })
  queryClient.setQueryData(queryKeys.projects.crew("p1"), [{ actor: "stig" }])
  expect(appPath("/rules/WL-REQ-12", queryClient)).toBe("/projects/p1/rule/12")
  expect(appPath("/rules/WL-US-12", queryClient)).toBe("/projects/p1/rule/12")
  expect(appPath("/rules/DP-REQ-1", queryClient)).toBeUndefined()
  queryClient.setQueryData(queryKeys.projects.list, [{ id: "p2", key: "DP" }])
  expect(appPath("/rules/DP-RULE-1#sec-2", queryClient)).toBe("/projects/p2/rule/1#sec-2")
})

test("a page of the app is itself, and what only the server resolves stays its own", () => {
  const queryClient = createQueryClient({ test: true })
  queryClient.setQueryData(queryKeys.projects.detail("p1"), { id: "p1", key: "WL" })
  expect(appPath("/projects/p1/rule/12?view=draft", queryClient)).toBe("/projects/p1/rule/12?view=draft")
  // A task's page finds the project by itself, loaded or not
  expect(appPath("/WL-1", queryClient)).toBe("/tasks/WL-1")
  expect(appPath("/tasks/DP-1", queryClient)).toBe("/tasks/DP-1")
  for (const href of ["/WL-MILE-2", "https://example.com/", "/blob/abc"]) expect(appPath(href, queryClient)).toBeUndefined()
  expect(appPath("#sec-2", queryClient)).toBe(`${location.pathname}#sec-2`)
})
