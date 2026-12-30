import type { ReactNode } from "react"

/** `code` and **bold**, whichever starts first; bold may hold code, code holds nothing */
function inline(text: string): ReactNode[] {
  return text.split(/(`[^`\n]+`|(?<![\w*])\*\*\S(?:[^\n]*?\S)?\*\*)/).map((s, i) => {
    if (i % 2 === 0) return s
    if (s.startsWith("**")) return <strong key={i} className="font-medium">{inline(s.slice(2, -2))}</strong>
    return (
      <code key={i} className="rounded-sm bg-muted px-1 font-mono text-xs">
        {s.slice(1, -1)}
      </code>
    )
  })
}

/** A comment's text: line breaks kept, `code`, **bold** and fenced blocks set as such, nothing else interpreted */
export function Prose({ text }: { text: string }) {
  return (
    <div className="flex flex-col gap-2 [overflow-wrap:anywhere]">
      {text.split(/^```[^\n]*\n([\s\S]*?)\n?^```\s*$/m).map((part, i) =>
        i % 2 ? (
          <pre key={i} className="rounded-md bg-muted p-2 font-mono text-xs whitespace-pre-wrap">
            {part}
          </pre>
        ) : part.trim() ? (
          <p key={i} className="whitespace-pre-wrap">
            {inline(part.trim())}
          </p>
        ) : null,
      )}
    </div>
  )
}
