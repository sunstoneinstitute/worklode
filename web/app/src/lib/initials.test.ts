import { describe, expect, it } from "vitest"
import { initials, ownInitials } from "./initials"

describe("initials", () => {
  it("uses first and last initials for multi-part names", () => {
    expect(initials("Tobias Smith")).toBe("TS")
    expect(initials("Mary Jane Watson")).toBe("MW")
  })

  it("uses the first two letters of a single name", () => {
    expect(initials("Claudicia")).toBe("CL")
  })

  it("handles accented letters, stray whitespace, and empty names", () => {
    expect(initials("  José  Núñez ")).toBe("JN")
    expect(initials("")).toBe("")
  })
})

describe("ownInitials", () => {
  it("reads the display name's first two words, else the id", () => {
    expect(ownInitials({ id: "ines", name: "Ines Marchetti" })).toBe("IM")
    expect(ownInitials({ id: "ada", name: "ada king lovelace" })).toBe("AK")
    expect(ownInitials({ id: "alice", name: "  " })).toBe("A")
    expect(ownInitials({})).toBe("?")
  })
})
