import { expect, test } from "vitest"
import { asWords, linkWords, ruleKindWords, shortProjectName } from "./words"

test("a note somebody typed as a keyword reads as words, and any other note as it is", () => {
  expect(asWords("needs-input")).toBe("Needs input")
  expect(asWords("Waits for the lab, see mail")).toBe("Waits for the lab, see mail")
})

test("a rule's kind reads as words", () => {
  expect(ruleKindWords("userstory")).toBe("user story")
  expect(ruleKindWords("requirement")).toBe("requirement")
  expect(ruleKindWords(undefined)).toBe("")
})

test.each([
  ["refines", "refines", ""],
  ["conflictsWith", "conflicts with", ""],
  ["wasDerivedFrom", "was derived from", ""],
  ["specDependsOn", "depends on", "for design"],
  ["deployDependsOn", "depends on", "for deployment"],
])("a link of type %s reads as words", (type, verb, tail) => {
  expect(linkWords(type)).toEqual([verb, tail])
})

test.each([
  ["flokk: rule-driven identity reconciliation", "flokk"],
  ["Tides: a story: part two", "Tides"],
  ["Sunstone Data Platform", "Sunstone Data Platform"],
  ["Ratio 3:1", "Ratio 3:1"],
  [": untitled", ": untitled"],
  [undefined, ""],
])("the project %s is mentioned by its short name", (name, short) => {
  expect(shortProjectName(name)).toBe(short)
})
