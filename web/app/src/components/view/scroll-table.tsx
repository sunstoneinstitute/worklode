import type { ReactNode } from "react"
import { TableBody, TableHead, TableHeader, TableRow } from "@/components/ui/table"

/**
 * A read-only table that scrolls sideways inside its own box, so a narrow
 * window never scrolls the page (WL-REQ-335), and shades an edge it goes on
 * past. The box takes focus, so the
 * arrow keys scroll it. `label` names the table.
 */
export function ScrollTable({ label, columns, children }: { label: string; columns: readonly string[]; children: ReactNode }) {
  return (
    <div role="region" aria-label={`${label} table`} tabIndex={0} className="scroll-hint w-full min-w-0 overflow-x-auto outline-none focus-visible:ring-3 focus-visible:ring-ring/80">
      <table aria-label={label} className="w-full text-sm">
        <TableHeader>
          <TableRow>
            {columns.map((column) => (
              <TableHead key={column} scope="col">
                {column}
              </TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody>{children}</TableBody>
      </table>
    </div>
  )
}
