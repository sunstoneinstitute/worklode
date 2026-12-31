/**
 * How the router reads and writes the query string: every value is text, as it
 * stands in the address, so a parameter no page knows (`?utm=1`) stays as it
 * came. The router's own way reads JSON: it turned `1` into a number, and once
 * a page had made that text again it wrote `%221%22`.
 */
export function parseSearch(query: string): Record<string, string | string[]> {
  const params = new URLSearchParams(query)
  return Object.fromEntries(
    [...new Set(params.keys())].map((key) => {
      const values = params.getAll(key).map(unquoted)
      return [key, values.length > 1 ? values : values[0]]
    }),
  )
}

export function stringifySearch(search: Record<string, unknown>): string {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(search)) {
    for (const one of Array.isArray(value) ? value : [value]) if (one !== undefined) params.append(key, asText(one))
  }
  const query = params.toString()
  return query && `?${query}`
}

function asText(value: unknown) {
  if (value && typeof value === "object") return JSON.stringify(value)
  const text = String(value)
  // Text that `unquoted` would change is quoted, so that it comes back whole
  return unquoted(text) === text ? text : JSON.stringify(text)
}

/** Links kept from before have text that reads as JSON in quotes: `?q=%22123%22` is a search for 123 */
function unquoted(value: string) {
  if (!/^".*"$/s.test(value)) return value
  const text = json(value)
  return typeof text === "string" && json(text) !== undefined ? text : value
}

function json(text: string): unknown {
  try {
    return JSON.parse(text)
  } catch {
    return undefined
  }
}
