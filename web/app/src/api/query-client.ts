import { MutationCache, QueryClient } from "@tanstack/react-query"
import { dismissRefusals, tellFailure } from "@/lib/corner"
import { HttpError, isUnanswered, lookAgain } from "./queries"

declare module "@tanstack/react-query" {
  interface Register {
    mutationMeta: {
      /** What the write does, "create the task". When it fails, the corner of the window says so. A write without one is reported where it was made. */
      act?: string
    }
  }
}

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
      onMutate: () => dismissRefusals(),
      onSettled: async (_data, error, _variables, _context, mutation) => {
        // The last of overlapping writes: a read before it would bring back what it is changing
        if (queryClient.isMutating() === 1) {
          void markStale(queryClient)
          if (error && isUnanswered(error)) await lookAgain(queryClient, error)
        }
        if (error && mutation.meta?.act) tellFailure(mutation.meta.act, error)
      },
    }),
    defaultOptions: {
      queries: { retry: test ? false : retryRead, staleTime: 30_000 },
      // Offline too, a write fails at once: kept back, it would go out unseen when the connection returns
      mutations: { retry: false, networkMode: "always" },
    },
  })
  return queryClient
}
