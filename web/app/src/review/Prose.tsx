/** A comment's text: line breaks kept, `code` and fenced blocks set as code, nothing else interpreted */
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
            {part.trim().split(/`([^`\n]+)`/).map((s, j) =>
              j % 2 ? (
                <code key={j} className="rounded-sm bg-muted px-1 font-mono text-xs">
                  {s}
                </code>
              ) : (
                s
              ),
            )}
          </p>
        ) : null,
      )}
    </div>
  )
}
