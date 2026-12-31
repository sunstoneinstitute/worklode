import { MutationCache, QueryClient } from "@tanstack/react-query"
import { HttpError } from "./queries"

/**
 * Retry a failed read once, unless the server answered 4xx: asking again
 * for an unknown id gets the same answer.
 */
export function retryRead(failureCount: number, error: Error) {
  return failureCount < 1 && !(error instanceof HttpError && error.status < 500)
}

/**
 * After a write, any page may show something else than it did: accepting a plan
 * moves its project's progress, a report shows in every list of deliverables.
 * This marks everything read so far as old, so a page reads it again when it
 * next shows. It asks for nothing now: a write that changes the page it is on
 * reads that again itself.
 */
export function markStale(queryClient: QueryClient) {
  return queryClient.invalidateQueries({ refetchType: "none" })
}

/**
 * One per app (and a fresh one per test). Tests don't retry, so a failing
 * request fails the test immediately instead of after retry delays.
 */
export function createQueryClient({ test = false }: { test?: boolean } = {}) {
  const queryClient: QueryClient = new QueryClient({
    mutationCache: new MutationCache({
      // The last of overlapping writes: a read before it would bring back what it is changing
      onSettled: () => {
        if (queryClient.isMutating() === 1) void markStale(queryClient)
      },
    }),
    defaultOptions: {
      queries: { retry: test ? false : retryRead, staleTime: 30_000 },
      // Sent even when the browser thinks it is offline: it then fails at once
      // and says so, where a paused act would go out later, unannounced
      mutations: { retry: false, networkMode: "always" },
    },
  })
  return queryClient
}
