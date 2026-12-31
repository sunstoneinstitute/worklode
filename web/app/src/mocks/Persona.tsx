import { useQueryClient } from "@tanstack/react-query"
import { useMe } from "@/api/queries"
import { PEOPLE, actAs } from "./people"

/**
 * `pnpm dev` only: signs in as another example person, so one developer can
 * walk an idea through everyone's hands. The mock's data stays as it is.
 */
export function Persona() {
  const me = useMe()
  const queryClient = useQueryClient()
  return (
    <label className="fixed bottom-2 left-2 z-50 flex max-w-64 items-center gap-2 rounded-full border border-divider-line/40 bg-background px-3 py-1 text-xs text-text-primary shadow-sm">
      <span className="shrink-0">Mock: viewing as</span>
      <select
        value={me.id}
        onChange={(e) => {
          actAs(e.target.value)
          void queryClient.invalidateQueries()
        }}
        className="min-w-0 flex-1 bg-background outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        {PEOPLE.map((p) => (
          <option key={p.actor} value={p.actor}>
            {p.display_name}
            {p.groups.length ? ` (${p.groups.join(", ")})` : ""}
          </option>
        ))}
      </select>
    </label>
  )
}
