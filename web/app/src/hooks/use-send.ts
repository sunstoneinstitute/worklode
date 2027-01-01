import { useState } from "react"

/**
 * Sends one write at a time. A mutation's `isPending` reaches the page a moment
 * after the click that started it, and a second click in that moment sent the
 * write twice. `sending` is set by the click itself. `send` says whether the
 * write went through, so a form empties itself only then; the write tells the
 * reader about a failure.
 */
export function useSend() {
  const [sending, setSending] = useState(false)
  async function send(write: () => Promise<unknown>) {
    if (sending) return false
    setSending(true)
    try {
      await write()
      return true
    } catch {
      return false
    } finally {
      setSending(false)
    }
  }
  return { sending, send }
}
