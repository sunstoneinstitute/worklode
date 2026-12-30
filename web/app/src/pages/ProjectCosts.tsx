import { useNavigate, useParams, useSearch } from "@tanstack/react-router"
import { useMergedTasks, useProject, useProjectSetups } from "@/api/queries"
import type { MergedTask, MergedTasks, MergedTaskTotals, Setup, SetupRecommendation } from "@/api/types"
import { Input } from "@/components/ui/input"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Empty, Page, QueryPart, Section } from "@/components/view/page"

const DAY_MS = 86_400_000

/** Where the window starts when the URL does not say: 30 days back from today, or from the split so both sides have tasks */
function defaultFrom(split?: string) {
  const end = split ? Math.min(Date.parse(split), Date.now()) : Date.now()
  return new Date(end - 30 * DAY_MS).toISOString().slice(0, 10)
}

/** What each merged task cost and how well it held up, and the setup recommended per task kind (WL-REQ-1988, WL-REQ-1990) */
export function ProjectCosts() {
  const { projectId } = useParams({ from: "/projects/$projectId/costs" })
  const { split, from = defaultFrom(split) } = useSearch({ from: "/projects/$projectId/costs" })
  const navigate = useNavigate({ from: "/projects/$projectId/costs" })
  const project = useProject(projectId)
  const setups = useProjectSetups(projectId)
  const merged = useMergedTasks(projectId, from, split)

  function setDay(key: "from" | "split", day: string) {
    void navigate({ search: (prev) => ({ ...prev, [key]: day || undefined }), replace: true })
  }

  return (
    <Page title="Costs" tabTitle={project.data ? `${project.data.name}: Costs` : undefined}>
      <Section title="Recommended setups">
        <QueryPart query={setups} noun="the recommended setups">
          {(kinds) => <SetupsTable kinds={kinds} />}
        </QueryPart>
      </Section>

      <Section title="Merged tasks">
        <div className="flex flex-wrap gap-5">
          <DayField label="Merged since" value={from} onChange={(day) => setDay("from", day)} />
          <DayField label="Compare before and from" value={split ?? ""} onChange={(day) => setDay("split", day)} />
        </div>
        <QueryPart query={merged} noun="the merged tasks">
          {(data) =>
            data.tasks?.length ? (
              <>
                <TotalsTable merged={data} />
                <UnpricedModels tasks={data.tasks} />
                <TasksTable tasks={data.tasks} currency={data.currency} />
              </>
            ) : (
              <Empty>No merged tasks in this window</Empty>
            )
          }
        </QueryPart>
      </Section>
    </Page>
  )
}

function DayField({ label, value, onChange }: { label: string; value: string; onChange: (day: string) => void }) {
  return (
    <label className="flex items-center gap-2.5">
      {label}
      <Input type="date" value={value} onChange={(e) => onChange(e.target.value)} className="w-40" />
    </label>
  )
}

function Head({ labels }: { labels: string[] }) {
  return (
    <TableHeader>
      <TableRow>
        {labels.map((label) => (
          <TableHead key={label}>{label}</TableHead>
        ))}
      </TableRow>
    </TableHeader>
  )
}

function SetupsTable({ kinds }: { kinds: SetupRecommendation[] }) {
  return (
    <>
      <p className="text-sm">
        Compared with {setupName(kinds[0]?.baseline)}. The limit is how many percentage points lower a cheaper setup's pass rate may be.
      </p>
      <Table>
        <Head labels={["Kind", "Use", "Limit", "Why"]} />
        <TableBody>
          {kinds.map((r) => (
            <TableRow key={r.kind}>
              <TableCell>{r.kind}</TableCell>
              <TableCell>{setupName(r.setup)}</TableCell>
              <TableCell>
                {r.risk_points} points ({r.risk_default ? "default" : "set"})
              </TableCell>
              <TableCell className="min-w-70 whitespace-normal">
                {r.reason}
                {r.note && <p>{r.note}</p>}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </>
  )
}

function TotalsTable({ merged }: { merged: MergedTasks }) {
  const { currency, split } = merged
  const totals = (label: string) => merged.periods?.find((p) => p.label === label)?.totals ?? []
  // With a split, a kind's two halves sit together so they can be compared
  const halves = split ? [{ label: "before", text: `before ${split}` }, { label: "after", text: `from ${split}` }] : []
  const rows = totals("all").flatMap((all): { key: string; merged?: string; t: MergedTaskTotals }[] =>
    split
      ? halves.map(({ label, text }) => ({
          key: `${all.kind}:${label}`,
          merged: text,
          t: totals(label).find((t) => t.kind === all.kind) ?? { kind: all.kind },
        }))
      : [{ key: all.kind ?? "", t: all }],
  )
  return (
    <Table aria-label="Totals by kind">
      <Head
        labels={[
          "Kind",
          ...(split ? ["Merged"] : []),
          "Tasks",
          "Cost known",
          "Cost per task",
          "Median",
          "Checks passed first time",
          "Reopened",
          "Needed a fix",
        ]}
      />
      <TableBody>
        {rows.map(({ key, merged: when, t }) => (
          <TableRow key={key}>
            <TableCell>{t.kind || "all"}</TableCell>
            {when && <TableCell>{when}</TableCell>}
            <TableCell>{t.tasks ?? 0}</TableCell>
            <TableCell>
              {t.covered ?? 0} of {t.tasks ?? 0}
            </TableCell>
            <TableCell>{t.cost_per_task ? money(t.cost_per_task, currency) : "-"}</TableCell>
            <TableCell>{t.cost_median ? money(t.cost_median, currency) : "-"}</TableCell>
            <TableCell>{firstCheckShare(t)}</TableCell>
            <TableCell>{t.reopened ?? 0}</TableCell>
            <TableCell>{t.with_fixes ?? 0}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

/** Names the models with no price: until one is on file, their tasks are left out of the averages */
function UnpricedModels({ tasks }: { tasks: MergedTask[] }) {
  const count = new Map<string, number>()
  for (const t of tasks) {
    const models = new Set((t.setups ?? []).filter((s) => s.unpriced_tokens).map((s) => s.model ?? ""))
    for (const m of models) count.set(m, (count.get(m) ?? 0) + 1)
  }
  if (count.size === 0) return null
  return (
    <ul className="text-sm">
      {[...count].sort().map(([model, n]) => (
        <li key={model}>
          No price on file for {model}: {n} of these tasks used it, so their cost is not fully known
        </li>
      ))}
    </ul>
  )
}

function TasksTable({ tasks, currency }: { tasks: MergedTask[]; currency?: string }) {
  return (
    <Table aria-label="Merged tasks">
      <Head labels={["Task", "Title", "Kind", "Merged", "PR", "Cost", "Done by", "Claimed for", "First checks", "Afterwards"]} />
      <TableBody>
        {tasks.map((t) => (
          <TableRow key={t.task}>
            <TableCell>
              <a href={`/${t.task}`} className="underline-offset-2 hover:text-highlight hover:underline">
                {t.task}
              </a>
            </TableCell>
            <TableCell className="max-w-80 truncate" title={t.title}>
              {t.title}
            </TableCell>
            <TableCell>{t.kind}</TableCell>
            <TableCell>{t.merged_at?.slice(0, 10)}</TableCell>
            <TableCell>
              {t.prs?.length
                ? t.prs.map((pr) => (
                    <a key={`${pr.repo}#${pr.number}`} href={pr.url || undefined} className="mr-1.5 underline-offset-2 hover:text-highlight hover:underline">
                      #{pr.number}
                    </a>
                  ))
                : "-"}
            </TableCell>
            <TableCell>{taskCost(t, currency)}</TableCell>
            <TableCell>{t.setups?.map(setupName).join(", ") || "-"}</TableCell>
            <TableCell>
              {setupName(t.intended)}
              {t.intended_chosen && " (chosen)"}
            </TableCell>
            <TableCell>{t.first_checks}</TableCell>
            <TableCell>{aftermath(t)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

/** agent/model/effort, the form `lode` reads and prints */
function setupName(setup?: Setup) {
  return [setup?.agent, setup?.model, setup?.effort].filter(Boolean).join("/") || "-"
}

function money(amount: string, currency = "USD") {
  return new Intl.NumberFormat("en-US", { style: "currency", currency }).format(Number(amount))
}

/** Never 0 for a task nobody reported usage for */
function taskCost(t: MergedTask, currency?: string) {
  if (t.telemetry === "none") return "no telemetry"
  if (!t.cost_amount) return "no price"
  return (t.telemetry === "partial" ? "over " : "") + money(t.cost_amount, currency)
}

/** Counts only the tasks whose first checks are on record, and says how many those are */
function firstCheckShare({ first_checks_passed: passed = 0, first_checks_known: known = 0 }: MergedTaskTotals) {
  return known ? `${Math.round((100 * passed) / known)}% (${passed} of ${known})` : "-"
}

function aftermath(t: MergedTask) {
  const parts = [t.reopened && "reopened", t.fixes?.length && `fixed by ${t.fixes.join(" ")}`]
  return parts.filter(Boolean).join(", ") || "-"
}
