import type { Doc } from "@/api/types"
import { TableCell, TableRow } from "@/components/ui/table"
import { RefLink } from "@/components/view/app-link"
import { StateChip } from "@/components/view/chip"
import { Empty } from "@/components/view/page"
import { ScrollTable } from "@/components/view/scroll-table"
import { Time } from "@/components/view/time"

/** A read-only list of backbone documents; they are written through `lode doc` (WL-REQ-1805) */
export function BackboneDocList({ docs, label, empty }: { docs: Doc[]; label: string; empty: string }) {
  if (docs.length === 0) return <Empty>{empty}</Empty>
  return (
    <ScrollTable label={label} columns={["Reference", "Title", "Status", "Updated"]}>
      {docs.map((doc) => (
        <TableRow key={doc.ref}>
          <TableCell>
            <RefLink refId={doc.ref ?? ""} />
          </TableCell>
          <TableCell className="min-w-44 whitespace-normal wrap-anywhere">{doc.title}</TableCell>
          <TableCell>
            <StateChip state={doc.status ?? ""} />
          </TableCell>
          <TableCell>
            <Time value={doc.updated_at} />
          </TableCell>
        </TableRow>
      ))}
    </ScrollTable>
  )
}
