import { type ReactNode, useCallback, useContext, useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from "react"
import { useRouter } from "@tanstack/react-router"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { type Written, WrittenPlace } from "@/hooks/use-written"
import { focusIsLost } from "@/lib/focus"
import { focusMain } from "./main"

/**
 * Shows what somebody wrote in a form that has left the page (`useWritten`),
 * until they discard it. Every `Page` has one, and so has every
 * `KeepRefusals`, which is closer to where the reader is looking. The focus
 * left with the form: it goes to `onKept`, or to the words themselves.
 *
 * Words that were sent, and whose answer was lost, go again when they turn out
 * to be recorded. What was typed after they were sent stays.
 */
export function KeepWritten({ children, onKept }: { children: ReactNode; onKept?: () => void }) {
  const router = useRouter({ warn: false }) as ReturnType<typeof useRouter> | null
  const outer = useContext(WrittenPlace)
  const [kept, setKept] = useState<Written[]>([])
  const box = useRef<HTMLDivElement>(null)
  const here = useRef(false)
  useLayoutEffect(() => {
    here.current = true
    return () => {
      here.current = false
    }
  }, [])
  const keep = useCallback(
    (written: Written) => {
      if (here.current) setKept((now) => [...now.filter((w) => w.act !== written.act), written])
      else outer?.(written)
    },
    [outer],
  )
  const settle = useEffectEvent(() => {
    if (!focusIsLost()) return
    if (onKept) onKept()
    else box.current?.focus()
  })
  useEffect(() => {
    if (kept.length) settle()
  }, [kept])
  function drop(w: Written, later: Written["words"] = [], refocus = true) {
    setKept((now) => now.flatMap((other) => (other !== w ? [other] : later.length ? [{ act: w.act, path: w.path, words: later, late: true }] : [])))
    if (!refocus) return
    if (onKept) onKept()
    else focusMain()
  }
  const takeBack = useEffectEvent((w: Written, later: Written["words"]) => drop(w, later, !later.length && !!box.current?.contains(document.activeElement)))
  useEffect(() => {
    let current = true
    for (const w of kept) void w.recorded?.then((later) => current && takeBack(w, later))
    return () => {
      current = false
    }
  }, [kept])
  // The router keeps a page when only a parameter in the address changes
  const shown = kept.filter((w) => w.path === router?.state.location.pathname)
  return (
    <WrittenPlace value={keep}>
      {shown.length ? (
        <div ref={box} tabIndex={-1} className="flex min-w-0 flex-col gap-3 outline-none">
          {shown.map((w) => (
            <section key={w.act} aria-label={`What you wrote under “${w.act}”`} className="flex min-w-0 flex-col items-start gap-2.5 rounded-card border border-divider-line/40 bg-secondary p-4">
              <p role="alert" className="font-medium">
                {w.late
                  ? `“${w.act}” was recorded without your last changes. This is what you had written by then.`
                  : "The page changed, and the form you were writing in is gone. This is what you had written."}
              </p>
              {w.words.map(({ label, text }) => (
                <div key={label} className="flex max-w-full min-w-0 flex-col gap-1">
                  <p className="text-13 text-text-primary/75">{label}</p>
                  <blockquote className="border-l-2 border-divider-line/50 pl-3 wrap-anywhere whitespace-pre-line">{text}</blockquote>
                </div>
              ))}
              <div className="flex flex-wrap gap-2.5">
                <Button type="button" variant="outline" className="px-4" onClick={() => void copy(w)}>
                  Copy it
                </Button>
                <Button type="button" variant="outline" className="px-4" onClick={() => drop(w)}>
                  Discard it
                </Button>
              </div>
            </section>
          ))}
        </div>
      ) : null}
      {children}
    </WrittenPlace>
  )
}

async function copy({ words }: Written) {
  try {
    await navigator.clipboard.writeText(words.map((w) => w.text).join("\n\n"))
    toast.success("Copied")
  } catch {
    toast.error("It could not be copied. Select the text and copy it yourself.")
  }
}
