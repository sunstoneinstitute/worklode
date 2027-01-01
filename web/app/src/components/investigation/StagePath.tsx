import { cn } from "cn"
import { CheckIcon } from "@/components/icons"
import { SUNSTONE_WAY, type WayStage } from "@/lib/investigation"

/**
 * Where an investigation stands in the seven stages of the Sunstone Way. On a
 * phone the stages are a bar with the current one named above it; wider, each
 * has its name. `finished` marks the last stage done too.
 */
export function StagePath({ current, finished = false, stopped = false }: { current: WayStage; finished?: boolean; stopped?: boolean }) {
  const at = SUNSTONE_WAY.findIndex((s) => s.value === current)
  return (
    <div className="flex flex-col gap-2">
      <p className="lg:hidden">
        <span className="text-text-primary/75">
          Stage {at + 1} of {SUNSTONE_WAY.length}:
        </span>{" "}
        <span className="font-medium">{SUNSTONE_WAY[at].label}</span>
      </p>
      <ol aria-label="Stages" className="flex min-w-0 gap-1">
        {SUNSTONE_WAY.map((stage, i) => {
          const done = i < at || (finished && i === at)
          const here = i === at && !finished
          return (
            <li key={stage.value} aria-current={here ? "step" : undefined} className={cn("flex min-w-0 flex-1 flex-col gap-2", done || here ? "" : "text-text-primary/75")}>
              <span
                aria-hidden="true"
                className={cn(
                  "h-2 rounded-full",
                  done ? "bg-primary dark:bg-highlight" : here ? (stopped ? "bg-divider-line" : "bg-highlight dark:bg-primary dark:ring-1 dark:ring-highlight") : "bg-divider-line/25",
                )}
              />
              <span className={cn("sr-only text-13 leading-tight lg:not-sr-only", here && "lg:font-medium")}>
                {done ? <CheckIcon size={13} className="mr-1 inline-block align-middle" /> : null}
                {stage.label}
                <span className="sr-only">{done ? " (done)" : here ? (stopped ? " (stopped here)" : " (now)") : " (later)"}</span>
              </span>
            </li>
          )
        })}
      </ol>
    </div>
  )
}
