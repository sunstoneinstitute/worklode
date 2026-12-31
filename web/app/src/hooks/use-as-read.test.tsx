import { act, renderHook, waitFor } from "@testing-library/react"
import { expect, it } from "vitest"
import { useAsRead } from "./use-as-read"

const show = (value: string, follow: boolean) => renderHook((props) => useAsRead(props.value, props.follow), { initialProps: { value, follow } })

it("keeps what stood when the page had loaded, until it is told to take the newest", async () => {
  const { result, rerender } = show("an older copy", true)
  rerender({ value: "read", follow: false })
  expect(result.current[0]).toBe("read")
  // The page reads itself again
  rerender({ value: "read", follow: true })
  rerender({ value: "newer", follow: false })
  expect(result.current[0]).toBe("read")
  // The newest is not here yet when the write settles
  act(() => result.current[1]())
  rerender({ value: "newest", follow: false })
  await waitFor(() => expect(result.current[0]).toBe("newest"))
  rerender({ value: "later", follow: false })
  expect(result.current[0]).toBe("newest")
})

it("takes every value while it follows", () => {
  const { result, rerender } = show("one", true)
  rerender({ value: "two", follow: true })
  expect(result.current[0]).toBe("two")
})
