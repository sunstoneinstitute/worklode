import { describe, expect, it } from "vitest"
import { formatAmount, formatCount } from "./money"

describe("formatAmount", () => {
  it.each([
    ["5.430800", "5.43"],
    ["1234.565000", "1,234.57"],
    ["0.004900", "<0.01"],
    ["0.000000", "0.00"],
    [undefined, "0.00"],
    ["n/a", "n/a"],
  ])("%s reads %s", (amount, want) => expect(formatAmount(amount)).toBe(want))
})

describe("formatCount", () => {
  it.each([
    [950, "950"],
    [1_640_000, "1.6M"],
  ])("%s reads %s", (count, want) => expect(formatCount(count)).toBe(want))
})
