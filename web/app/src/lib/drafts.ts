const PREFIX = "worklode:v1:draft:"

/** Where a form keeps its unsent copy in localStorage (WL-REQ-1813) */
export const draftKey = (actor: string, form: string, recordId?: string) => `${PREFIX}${actor}:${form}${recordId ? `:${recordId}` : ""}`

/** Deletes every draft in this browser, or everybody's but the one actor's in `except` */
export function clearDrafts({ except }: { except?: string } = {}) {
  try {
    for (const key of Object.keys(localStorage)) {
      if (!key.startsWith(PREFIX) || (except !== undefined && key.startsWith(draftKey(except, "")))) continue
      localStorage.removeItem(key)
    }
  } catch {
    // Blocked storage holds no drafts
  }
}
