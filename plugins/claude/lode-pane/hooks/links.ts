// Draws Worklode refs in a reply as links to the instance (WL-REQ-1943).

const FENCE = /^ {0,3}(`{3,}|~{3,})/

// linkRefs rewrites each ref of a project in `keys` to a markdown link to
// `<serverURL>/<ref>` (WL-RULE-1306). Inline code, fenced blocks, markdown
// links and autolinks are left alone. With no server URL or no keys, the
// text is returned unchanged.
export function linkRefs(
  text: string,
  keys: readonly string[],
  serverURL: string,
): string {
  const base = serverURL.replace(/\/+$/, '')
  if (base === '' || keys.length === 0) {
    return text
  }
  const key = keys.map(k => k.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|')
  const ref = `(?<![\\w/#-])(?:${key})-(?:(?:SPEC|PLAN|REQ|RULE|US)-)?\\d+(?:#sec-\\d+(?:\\.\\d+)*)?(?![\\w-])`
  // Protected spans first, so a ref inside one is matched as part of it.
  const inline = new RegExp(
    `(\`+).*?\\1|\\[[^\\]]*\\]\\([^)]*\\)|<[^>\\s]+>|(${ref})`,
    'g',
  )

  let fence = ''

  return text
    .split('\n')
    .map(line => {
      const open = FENCE.exec(line)?.[1]
      if (fence !== '') {
        if (open && open[0] === fence[0] && open.length >= fence.length) {
          fence = ''
        }

        return line
      }
      if (open) {
        fence = open

        return line
      }

      return line.replace(inline, (all, _ticks, found?: string) =>
        found ? `[${found}](${base}/${found})` : all,
      )
    })
    .join('\n')
}
