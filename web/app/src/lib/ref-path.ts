import type { QueryClient } from "@tanstack/react-query"
import { queryKeys } from "@/api/queries"
import type { Project } from "@/api/types"
import { isAppPath } from "./app-paths"

// The server writes a reference as a path it resolves: `/rules/WL-REQ-12`,
// `/WL-SPEC-3#sec-2`. That works from anywhere, but it is a full page load.
const RULE = /^\/rules\/([A-Z][A-Z0-9]*)-[A-Z]+-(\d+)(#.*)?$/
const DOC = /^\/([A-Z][A-Z0-9]*)-(SPEC|PLAN)-(\d+)(#.*)?$/
const TASK = /^\/([A-Z][A-Z0-9]*-\d+)$/

/**
 * The page `href` leads to, when the app draws it and knows the project from
 * what it already loaded; undefined sends the browser to the server, which
 * resolves every ref. Read it on the click, so nothing is fetched for a link
 * nobody follows.
 */
export function appPath(href: string, queryClient: QueryClient): string | undefined {
  if (isAppPath(href)) return href
  // The browser would follow a fragment by itself, but the router would then
  // not know the entry it leaves, and Back could not return to its place
  if (href.startsWith("#")) return location.pathname + location.search + href
  const task = TASK.exec(href)
  // The app finds a task's project by itself
  if (task) return `/tasks/${task[1]}`
  const rule = RULE.exec(href)
  const doc = rule ? null : DOC.exec(href)
  const key = (rule ?? doc)?.[1]
  if (!key) return undefined
  const loaded = queryClient.getQueriesData<Project | Project[]>({ queryKey: queryKeys.projects.all }).flatMap(([, data]) => data ?? [])
  const id = loaded.find((p) => p.key === key)?.id
  if (!id) return undefined
  const base = `/projects/${encodeURIComponent(id)}`
  const path = rule ? `${base}/rule/${rule[2]}${rule[3] ?? ""}` : `${base}/${doc![2].toLowerCase()}/${doc![3]}${doc![4] ?? ""}`
  return isAppPath(path) ? path : undefined
}

/** A plain left click: anything else (a new tab, a download) is the browser's */
export const isPlainClick = (e: { button: number; metaKey: boolean; ctrlKey: boolean; shiftKey: boolean; altKey: boolean; defaultPrevented: boolean }) =>
  e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey && !e.defaultPrevented
