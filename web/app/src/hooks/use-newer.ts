import { type QueryKey, type UseQueryResult, hashKey, useIsMutating, useQuery, useQueryClient } from "@tanstack/react-query"
import { holdScroll } from "@/lib/hold-scroll"

/** How often an open page asks whether its subject has changed, while its tab can be seen (WL-REQ-1997) */
const ASK_MS = 30_000

/** A page's own read, and what its reader would want to know about */
export type Watched<T> = {
  queryKey: QueryKey
  queryFn: () => Promise<T>
  /** What counts as a change: two answers with equal marks say the same */
  mark: (data: T) => unknown[]
  /** Whether the page draws the whole text anew for another answer, and not just the parts that changed */
  redraws: (data: T) => boolean
}

/**
 * Asks the server again for what `shown` holds, beside it, so the text on the
 * page stays as it is (WL-REQ-1997). `change` names what the server has when it
 * says something else, and `reload` puts that on the page. Render it only while
 * `shown` has its data.
 *
 * An answer counts only for the data that was on the page when it was asked for.
 * So a write of the reader's own, after which the page reads its subject again,
 * is never news. `settled` is false until it has.
 */
export function useNewer<T>(shown: UseQueryResult<T>, { queryKey, queryFn, mark, redraws }: Watched<T>) {
  const queryClient = useQueryClient()
  const onPage = () => queryClient.getQueryState(queryKey)?.dataUpdatedAt
  // Not under the page's own key: a write reads everything under that again
  const key = ["newer", ...queryKey]
  const { data: answer } = useQuery({
    queryKey: key,
    queryFn: async () => {
      const since = onPage()
      return { since, data: await queryFn() }
    },
    // The page has just read it, so the first question can wait
    initialData: () => ({ since: onPage(), data: shown.data as T }),
    gcTime: 0,
    refetchInterval: ASK_MS,
    refetchOnWindowFocus: "always",
  })
  const settled = useIsMutating() === 0 && !shown.isFetching
  const now = JSON.stringify(mark(answer.data))
  const change = answer.since === shown.dataUpdatedAt && now !== JSON.stringify(mark(shown.data as T)) ? now : undefined

  function reload() {
    const newer = queryClient.getQueryData<typeof answer>(key)?.data
    if (newer === undefined) return
    const release = redraws(shown.data as T) || redraws(newer) ? holdScroll() : undefined
    queryClient.setQueryData(queryKey, newer)
    // The rest of the page goes with it: comments, versions, the texts it compares
    const own = [hashKey(queryKey), hashKey(key)]
    void queryClient.invalidateQueries({ predicate: ({ queryHash }) => !own.includes(queryHash) }).finally(release)
  }
  return { change, settled, reload }
}
