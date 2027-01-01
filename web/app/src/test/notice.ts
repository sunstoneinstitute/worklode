import { act, screen, waitFor, within } from "@testing-library/react"
import { toast } from "sonner"
import { afterEach, beforeEach, expect, vi } from "vitest"
import { server } from "@/mocks/node"

// What the tests of a page that looks for changes share (WL-REQ-1997)

const corner = () => within(screen.getByRole("region", { name: /Notifications/ }))

/** Call in a describe: its tests decide when 30 seconds have passed */
export function onOurClock() {
  beforeEach(() => void vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"], shouldAdvanceTime: true }))
  afterEach(() => {
    toast.dismiss()
    vi.useRealTimers()
  })
}

/** Resolves once the next GET of `path` has been answered and the page has taken the answer in */
export async function answered(path: string, asks: () => void) {
  const answer = new Promise<void>((done) => {
    const on = ({ request }: { request: Request }) => {
      if (request.method !== "GET" || new URL(request.url).pathname !== path) return
      server.events.removeListener("response:mocked", on)
      done()
    }
    server.events.on("response:mocked", on)
  })
  act(asks)
  await answer
  await act(() => new Promise((done) => setTimeout(done, 50)))
}

export const look = (path: string) => answered(path, () => void vi.advanceTimersByTime(30_000))

export const findNotice = async (ref: string) => within((await corner().findByText(`${ref} has changed since you opened it.`)).closest("li")!)
export const expectNoNotice = () => waitFor(() => expect(corner().queryByText(/has changed since you opened it/)).not.toBeInTheDocument())
