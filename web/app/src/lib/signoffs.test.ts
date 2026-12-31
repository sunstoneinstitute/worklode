import { describe, expect, it } from "vitest"
import { otherReasons } from "./signoffs"

describe("otherReasons", () => {
  it("leaves out a sign-off without a name that the card shows itself", () => {
    const reasons = ["Waiting for the editors to sign off (added by hand).", "This version has no commit."]
    for (const lane of ["", "by-hand/role:editors"]) {
      expect(otherReasons({ reasons, sign_offs: [{ lane, state: "awaiting" }] })).toEqual(["This version has no commit."])
    }
    expect(otherReasons({ reasons, sign_offs: [{ lane: "legal", state: "awaiting" }] })).toHaveLength(2)
  })
})
