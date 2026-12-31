import type { Rule } from "@/api/types"
import { TableCell, TableRow } from "@/components/ui/table"
import { RefLink } from "@/components/view/app-link"
import { StateChip } from "@/components/view/chip"
import { Empty } from "@/components/view/page"
import { ScrollTable } from "@/components/view/scroll-table"
import { ruleKindWords } from "@/lib/words"

/** A read-only list of rules; they are written through `lode rule` (WL-REQ-1805) */
export function BackboneRuleList({ rules, empty }: { rules: Rule[]; empty: string }) {
  if (rules.length === 0) return <Empty>{empty}</Empty>
  return (
    <ScrollTable label="Rules" columns={["Reference", "Heading", "Kind", "Status"]}>
      {rules.map((rule) => (
        <TableRow key={rule.ref}>
          <TableCell>
            <RefLink refId={rule.ref ?? ""} />
          </TableCell>
          <TableCell className="min-w-44 whitespace-normal wrap-anywhere">{rule.heading}</TableCell>
          <TableCell>{ruleKindWords(rule.kind)}</TableCell>
          <TableCell>
            <StateChip state={rule.status ?? ""} />
          </TableCell>
        </TableRow>
      ))}
    </ScrollTable>
  )
}
