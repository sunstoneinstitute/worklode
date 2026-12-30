import { useParams } from "@tanstack/react-router"
import type { DocAddress } from "@/api/docs"

export const NUMBER = /^0*[1-9]\d*$/

/** Where a document's versions are, each under its number. A document with no address keeps them by id. */
export const versionsPath = (path = "", id?: number) => (path.startsWith("/docs/") ? `/docs/versions/${id}` : path)

/** The place of a rule on the page of a document that arranges it (WL-REQ-1809) */
export const ruleAnchor = (ref = "") => `rule-${ref.slice(ref.lastIndexOf("-") + 1)}`

/** The document a spec's or plan's path names, null when it names none */
export function useDocAddress(kind: "spec" | "plan"): DocAddress | null {
  const { projectId, n } = useParams({ strict: false }) as { projectId: string; n: string }
  return NUMBER.test(n) ? { project: projectId, kind, number: Number(n) } : null
}
