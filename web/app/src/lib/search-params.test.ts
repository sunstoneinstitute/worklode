import { describe, expect, it } from "vitest"
import { parseSearch, stringifySearch } from "./search-params"

describe("the query string", () => {
  it.each(["?utm=1", "?a=true&b=null", "?v=1.0&w=007&x=1e3", "?utm=1&utm=2", "?o=%7B%22a%22%3A1%7D", "?q=%22icon%22", "?empty=", "?sort=due.desc&state=ready%2Cin_review", ""])("leaves %s as it came", (query) => {
    expect(stringifySearch(parseSearch(query))).toBe(query)
  })

  it.each(["123", "true", "null", '"icon"', '"123"', '"', "[1]", "a b&c=d", "ø"])("brings the text %s back", (q) => {
    expect(parseSearch(stringifySearch({ q }))).toEqual({ q })
  })

  it("reads the text that older links have in quotes", () => {
    expect(parseSearch("?q=%22123%22&from=%222%22&owner=%22true%22")).toEqual({ q: "123", from: "2", owner: "true" })
    expect(parseSearch("?q=%22%5C%22icon%5C%22%22")).toEqual({ q: '"icon"' })
  })

  it("writes numbers plainly and leaves out what is not set", () => {
    expect(stringifySearch({ view: 2, tab: undefined })).toBe("?view=2")
    expect(stringifySearch({ tab: undefined })).toBe("")
  })
})
