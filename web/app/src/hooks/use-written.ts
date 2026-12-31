import { type ChangeEvent, createContext, useContext, useEffectEvent, useLayoutEffect, useRef } from "react"
import { useRouter } from "@tanstack/react-router"
import { formatDay } from "@/lib/investigation"

/** What somebody wrote in a form, by the names of its fields */
export interface Written {
  act: string
  words: { label: string; text: string }[]
  /** The page it was written on */
  path?: string
}

/** The place on the page for words whose form has gone (`KeepWritten`) */
export const WrittenPlace = createContext<((written: Written) => void) | undefined>(undefined)

/** Around one act that may not be possible all the time (`More`): it stays while something is written in it */
export interface Hold {
  /** Why the act cannot be taken now, "" while it can */
  gone: string
  written: () => void
  /** The act went through, or its reader discarded what they wrote */
  done: () => void
}
export const HoldPlace = createContext<Hold | undefined>(undefined)

/** Why a form's act has to wait, "" when it can be taken. One that is being sent waits for nothing. */
export function usePaused(own: string, busy: boolean) {
  const hold = useContext(HoldPlace)
  return busy ? "" : own || hold?.gone || ""
}

type Field = HTMLInputElement | HTMLTextAreaElement
const isText = (el: EventTarget): el is Field => el instanceof HTMLTextAreaElement || (el instanceof HTMLInputElement && !["radio", "checkbox", "file"].includes(el.type))

/**
 * Knows what is written in a form and not sent yet. A page reads itself again,
 * and what it then shows can have no place for the form: a step that somebody
 * else took, a right that is gone. The words then go to the `KeepWritten`
 * around the form. Not when their act went through, nor when the reader
 * cancelled the form or went to another page.
 *
 * Give the form `onChange`, tell `sent` the promise of each act (true when it
 * went through), and call `drop` when the reader cancels.
 */
export function useWritten(act: string) {
  const place = useContext(WrittenPlace)
  const hold = useContext(HoldPlace)
  const router = useRouter({ warn: false }) as ReturnType<typeof useRouter> | null
  const fields = useRef(new Set<Field>())
  const path = useRef<string>(undefined)
  const answer = useRef<Promise<boolean>>(undefined)

  const leave = useEffectEvent(() => {
    const words = [...fields.current]
      .filter((el) => el.isConnected && el.value.trim())
      .map((el) => ({ label: el.labels?.[0]?.textContent ?? "", text: el.type === "date" ? formatDay(el.value) : el.value.trim() }))
    if (!words.length || path.current !== router?.state.location.pathname) return
    const written = { act, words, path: path.current }
    if (answer.current) void answer.current.then((through) => through || place?.(written))
    else place?.(written)
  })
  useLayoutEffect(() => () => leave(), [])

  function drop() {
    fields.current.clear()
    hold?.done()
  }

  return {
    onChange(event: ChangeEvent<HTMLFormElement>) {
      const field: EventTarget = event.target
      if (isText(field)) fields.current.add(field)
      path.current = router?.state.location.pathname
      hold?.written()
    },
    sent(going: Promise<boolean>) {
      answer.current = going
      void going.then((through) => {
        answer.current = undefined
        if (through) drop()
      })
    },
    drop,
  }
}
