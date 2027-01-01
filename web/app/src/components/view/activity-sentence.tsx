import type { components } from "@/api/schema"
import { AppLink } from "@/components/view/app-link"

/**
 * One recorded event in the server's words (`ProjectActivityEntry`): the
 * sentence with its links, then what changed and the reason somebody gave.
 * The Activity page and the Morning Brief say the same event the same way.
 */
export function ActivitySentence({ entry }: { entry: components["schemas"]["ProjectActivityEntry"] }) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <p className="wrap-anywhere">
        {(entry.sentence ?? []).map((part, i) =>
          part.url ? (
            <AppLink key={i} href={part.url}>
              {part.text}
            </AppLink>
          ) : (
            part.text
          ),
        )}
      </p>
      {entry.changes?.length ? <p className="wrap-anywhere text-text-primary/75">{entry.changes.join(" · ")}</p> : null}
      {entry.note ? <p className="wrap-anywhere whitespace-pre-line text-text-primary/75">“{entry.note}”</p> : null}
    </div>
  )
}
