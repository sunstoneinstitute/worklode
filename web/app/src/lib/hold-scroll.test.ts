import { expect, it, vi } from "vitest"
import { holdScroll } from "./hold-scroll"

it("puts the window back when the page moves it, until the reader does", () => {
  const back = vi.spyOn(window, "scrollTo").mockImplementation(() => {})
  vi.spyOn(window, "scrollY", "get").mockReturnValue(600)
  holdScroll()
  dispatchEvent(new Event("scroll"))
  expect(back).toHaveBeenLastCalledWith(0, 600)
  dispatchEvent(new Event("wheel"))
  back.mockClear()
  dispatchEvent(new Event("scroll"))
  expect(back).not.toHaveBeenCalled()
  vi.restoreAllMocks()
})
