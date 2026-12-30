import { QueryObserver } from "@tanstack/react-query"
import { describe, expect, it, vi } from "vitest"
import { HttpError } from "./queries"
import { createQueryClient, retryRead } from "./query-client"

describe("retryRead", () => {
  it("retries a 5xx or a network failure once", () => {
    expect(retryRead(0, new HttpError(503, "down"))).toBe(true)
    expect(retryRead(0, new TypeError("Failed to fetch"))).toBe(true)
    expect(retryRead(1, new HttpError(503, "down"))).toBe(false)
  })

  it("never retries a 4xx", () => {
    expect(retryRead(0, new HttpError(404, "not found"))).toBe(false)
  })
})

describe("a write", () => {
  it("makes every page read its data again when it next shows, and asks for nothing at once", async () => {
    const queryClient = createQueryClient()
    const read = vi.fn(async () => "deliverables")
    const query = { queryKey: ["deliverables", "all"], queryFn: read }
    await queryClient.fetchQuery(query)
    await queryClient.fetchQuery(query)
    expect(read).toHaveBeenCalledTimes(1)
    await queryClient.getMutationCache().build(queryClient, { mutationFn: async () => "reported" }).execute(undefined)
    expect(read).toHaveBeenCalledTimes(1)
    const stop = new QueryObserver(queryClient, { ...query, staleTime: 30_000 }).subscribe(() => {})
    await vi.waitFor(() => expect(read).toHaveBeenCalledTimes(2))
    stop()
  })
})
