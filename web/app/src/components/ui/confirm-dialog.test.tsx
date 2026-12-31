import { fireEvent, render, screen } from "@testing-library/react"
import { useState } from "react"
import { afterEach, expect, test, vi } from "vitest"
import { ConfirmDialog } from "./confirm-dialog"

afterEach(() => vi.restoreAllMocks())

test("a second click on Yes, while the dialog fades out, confirms nothing more", () => {
  // jsdom runs no animations, and Radix keeps a closing dialog only while one runs
  const style = getComputedStyle
  vi.spyOn(window, "getComputedStyle").mockImplementation((element) => {
    const computed = style(element)
    return new Proxy(computed, { get: (of, name) => (name === "animationName" ? element.getAttribute("data-state") : Reflect.get(of, name, of)) })
  })
  const onConfirm = vi.fn()
  function Question() {
    const [open, setOpen] = useState(true)
    return <ConfirmDialog open={open} message="Share it?" onConfirm={onConfirm} onOpenChange={setOpen} />
  }
  render(<Question />)
  const yes = screen.getByRole("button", { name: "Yes" })
  fireEvent.click(yes)
  expect(yes).toBeInTheDocument()
  fireEvent.click(yes)
  expect(onConfirm).toHaveBeenCalledTimes(1)
})
