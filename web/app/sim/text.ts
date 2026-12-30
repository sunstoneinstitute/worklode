import type { Random } from "./random"

// What the simulated person types and pastes. All of it is invented here: no
// text of a real document. `literal` text reads as itself; the rest is Markdown
// that the editor may turn into something else.

export interface Sample {
  text: string
  literal: boolean
}

const WORDS = ["server", "a", "the", "claims", "Zoë", "naïve", "日本語", "über", "x1", "2024", "WL-7", "API", "I", "deploy", "row", "s", "it's", "e.g.", "end.", "why?", "(b)", "\"quoted\"", "“curly”", "50%", "$5", "a+b", "—", "…", "🎉", "v1.2.3", "C#", "@name", "one;", "two:", "R&D", "\u00a0", "it’s"]
// Characters Markdown gives a meaning in some places and not in these, or that need an escape
const TRICKY = ["*", "**", "_", "__init__", "snake_case_name", "2 * 3 * 4", "a*b*c", "~", "~~", "`", "\\", "\\*", "|", "a|b", "[x]", "[", "]", "](", "![", "<", ">", "<T>", "a<b", "List<String>", "&", "&amp;", "#", "#7", "+", "-", "1.", "2)", "=", "===", "---", "{", "}", "{.x}", "^", "^2^", "$x$", "::", ":::", "http", "www.x", "x@y", "!", "\\n", "%%", "{{x}}"]

const chunk = (r: Random, tricky: number) => {
  const words = Array.from({ length: 1 + r.below(5) }, () => r.pick(r.chance(tricky) ? TRICKY : WORDS))
  let text = words[0]
  for (const w of words.slice(1)) text += `${r.weighted({ " ": 12, "": 2, "  ": 1 })}${w}`
  if (r.chance(0.35)) text = ` ${text}`
  if (r.chance(0.35)) text += " "
  return text
}

/** Text that contains no complete Markdown construct of its own */
export function plain(r: Random): Sample {
  const tricky = r.chance(0.4)
  // A pair of delimiters can still meet, and a trigger can open a menu, so a tricky line is not literal
  return { text: chunk(r, tricky ? 0.4 : 0), literal: !tricky }
}

const TYPED = [
  "**bold** ", "*italic* ", "_italic_ ", "`code` ", "~~struck~~ ", "***both*** ", "**`mixed`** ", "a**b**c ", "**(b)**s ",
  "[text](https://example.com/a) ", "[text](/a \"t\") ", "![alt](https://example.com/i.png) ", "https://example.com/a?b=c_d_e ", "www.example.com ", "me@example.com ", "<https://example.com> ",
  "# ", "## Title {#sec-1}", "### Title ", "- item", "* item", "+ item", "1. item", "7. item", "3) item", "[] todo", "[x] done", "- [ ] todo", "> quote", "```go ", "``` ", "---", "***", "| a | b |", "    indented",
  "&copy; ", "&#115; ", "&lt;b&gt; ", ":tada: ", ":smile:", ":not_an_emoji: ", "[[Task]] ", "[[Task|tasks]] ", "\\[[Task]] ", "[^1] ", "[^1]: note", "[a]: https://example.com", "[a][b] ", "<b>raw</b> ", "<!-- c --> ", "{{< include x.qmd >}} ",
  "::: {.callout-note}", ":::", "{#id}", "{.class}", "term\\", "a\\", "  two  spaces  ", "$x_1$ ", "H~2~O ", "==mark== ", "<br> ",
]

/** Markdown typed by someone who knows it, or who does not mean it */
export const typed = (r: Random): Sample => ({
  text: r.chance(0.7) ? r.pick(TYPED) + (r.chance(0.5) ? chunk(r, 0) : "") : `${chunk(r, 0)} ${r.pick(TYPED)}${chunk(r, 0.1)}`,
  literal: false,
})

const BLOCKS_MD = [
  () => "# One\n\n## Two\n\ntext",
  () => "- a\n- b\n  - c\n    - d\n- e",
  () => "1. a\n2. b\n\n   more\n3. c",
  () => "- [ ] a\n- [x] b",
  () => "> quote\n> more\n\nafter",
  () => "```go\nfunc a() {\n\n\treturn 1 < 2\n}\n```",
  () => "| a | b |\n|---|---|\n| 1 | 2 \\| 3 |",
  () => "a\\\nb  \nc",
  () => "**bold** and *it* and `co*de*` and ~~s~~",
  () => "[t](https://example.com/a_b) https://example.com/c_d",
  () => "text with <ref> and <title> tags & such",
  () => "::: {.callout-tip}\n## Title\n\nbody\n:::",
  () => "term\n: definition",
  () => "a[^1]\n\n[^1]: note",
  () => "a\n\n---\n\nb",
  () => "![alt](https://example.com/i.png)",
  () => "    code\n    more",
  () => "a\tb\tc\n1\t2\t3",
]

/** A paste of plain text: words, several lines, or Markdown */
export function markdown(r: Random): Sample {
  const kind = r.weighted({ words: 3, lines: 3, markdown: 5, windows: 1 })
  if (kind === "words") return { text: chunk(r, 0), literal: true }
  const several = (make: () => string, join: string) => Array.from({ length: 2 + r.below(3) }, make).join(join)
  if (kind === "lines") return { text: several(() => chunk(r, 0), r.pick(["\n", "\n\n"])), literal: true }
  if (kind === "windows") return { text: several(() => chunk(r, 0), "\r\n"), literal: true }
  return { text: Array.from({ length: 1 + r.below(3) }, () => r.pick(BLOCKS_MD)()).join("\n\n"), literal: false }
}

const escape = (s: string) => s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")

function inline(r: Random, depth = 0): string {
  const text = escape(chunk(r, 0.1))
  if (depth > 2) return text
  const inside = () => inline(r, depth + 1)
  switch (r.weighted({ text: 8, b: 2, i: 2, code: 1, s: 0.5, a: 1.5, span: 1, u: 0.5, br: 0.7, docs: 0.7, sub: 0.3, mark: 0.3, nested: 2 })) {
    case "b": return `<strong>${inside()}</strong>`
    case "i": return `<em>${inside()}</em>`
    case "code": return `<code>${text}</code>`
    case "s": return `<s>${inside()}</s>`
    case "a": return `<a href="https://example.com/${r.pick(["a", "a_b_c", "a(b)", "?q=1&amp;r=2"])}">${inside()}</a>`
    case "span": return `<span style="color: red; background: yellow">${inside()}</span>`
    case "u": return `<u>${inside()}</u>`
    case "br": return `${text}<br>${inside()}`
    case "docs": return `<span style="font-weight:700">${inside()}</span>`
    case "sub": return `x<sub>${text}</sub>`
    case "mark": return `<mark>${text}</mark>`
    case "nested": return `${inside()}${inside()}`
    default: return text
  }
}

function block(r: Random, depth = 0): string {
  const some = (n: number, make: () => string) => Array.from({ length: 1 + r.below(n) }, make).join("")
  const item = () => `<li>${r.chance(0.3) ? `<p>${inline(r)}</p>` : inline(r)}${depth < 2 && r.chance(0.25) ? list() : ""}</li>`
  const list = (): string => {
    const tag = r.pick(["ul", "ol"])
    depth++
    const out = `<${tag}>${some(3, item)}</${tag}>`
    depth--
    return out
  }
  switch (r.weighted({ p: 8, h: 2, list: 4, pre: 1, quote: 1.5, table: 1.5, div: 1, hr: 0.3, img: 0.4, bare: 1, details: 0.2, dl: 0.2 })) {
    case "h": return `<h${1 + r.below(6)}>${inline(r)}</h${1 + r.below(6)}>`
    case "list": return list()
    case "pre": return `<pre><code class="language-js">${escape(chunk(r, 0.5))}\n  ${escape(chunk(r, 0.5))}</code></pre>`
    case "quote": return `<blockquote>${r.chance(0.5) ? some(2, () => `<p>${inline(r)}</p>`) : inline(r)}</blockquote>`
    case "table": {
      const columns = 1 + r.below(3)
      const span = r.chance(0.2) ? ' colspan="2"' : ""
      const row = (tag: string) => `<tr>${Array.from({ length: columns }, (_, i) => `<${tag}${i ? "" : span}>${inline(r)}</${tag}>`).join("")}</tr>`
      return `<table><tbody>${row(r.pick(["th", "td"]))}${some(2, () => row("td"))}</tbody></table>`
    }
    case "div": return `<div>${inline(r)}</div><div><br></div><div>${inline(r)}</div>`
    case "hr": return "<hr>"
    case "img": return '<p><img src="https://example.com/i.png" alt="alt"></p>'
    case "bare": return inline(r)
    case "details": return `<details><summary>${inline(r)}</summary><p>${inline(r)}</p></details>`
    case "dl": return `<dl><dt>${inline(r)}</dt><dd>${inline(r)}</dd></dl>`
    default: return `<p>${inline(r)}</p>`
  }
}

/** HTML as another page or program puts it on the clipboard */
export function html(r: Random): string {
  const body = Array.from({ length: 1 + r.below(4) }, () => block(r)).join(r.pick(["", "\n"]))
  return r.chance(0.3) ? `<meta charset='utf-8'><b style="font-weight:normal;" id="docs-internal-guid-1">${body}</b>` : body
}

/** Small bodies with every kind of block, so rare ones are edited often */
export const SMALL_DOCS = [
  "",
  "one line\n",
  "First paragraph with **bold** and `code`.\n\nSecond paragraph.\n",
  "- one\n- two\n  - nested\n- three\n\nAfter the list.\n",
  "1. one\n2. two\n3. three\n",
  "- [ ] open\n- [x] done\n\ntext\n",
  "## Title {#sec-1}\n\nText under it.\n\n### Smaller\n\nMore.\n",
  "> A quote on\\\n> two lines\n\nAfter.\n",
  "```go\nfunc main() {\n\tfmt.Println(\"a  b\")\n}\n```\n\nAfter the code.\n",
  "| Name | Value |\n| --- | --- |\n| a | 1 |\n| `b` | **2** |\n\nAfter the table.\n",
  "::: {.callout-note}\nInside the callout.\n\n- item\n:::\n\nAfter it.\n",
  "::: {.callout-warning}\n## Careful\n\nInside.\n:::\n",
  "<details>\n<summary>raw</summary>\n</details>\n\nAfter the source.\n",
  "A [link](https://example.com/a) and [[Task|tasks]], <https://example.com/b> and a note.[^1]\n\n[^1]: The note.\n",
  "Line one\\\nline two\\\nline three\n",
  "![alt](https://example.com/i.png)\n\nAfter the image.\n",
  "Term\n: Its definition\n\nAfter.\n",
]
