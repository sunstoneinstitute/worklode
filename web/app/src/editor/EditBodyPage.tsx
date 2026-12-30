import { useEffect, useMemo, useRef, useState } from "react"
import { toast } from "sonner"
import { type BodyConflict, type SaveProblem, saveBody } from "@/api/mutations"
import { type BodySubject, type BodyTarget, HttpError, type ReviewThread, browser, useBodySubject, useMe, useThreads } from "@/api/queries"
import type { components } from "@/api/schema"
import { Button } from "@/components/ui/button"
import { LoadError, LoadingBlock } from "@/components/ui/load-state"
import { UnsavedChangesDialog } from "@/components/ui/unsaved-changes-dialog"
import { useDraft } from "@/hooks/use-draft"
import { useLeaveGuard } from "@/hooks/use-leave-guard"
import { NotFound } from "@/pages/NotFound"
import { cn } from "cn"
import { type Blocks, BodyEditor, type BodyEditorInstance } from "./BodyEditor"
import { BodyToolbar } from "./BodyToolbar"
import { BodyView } from "./BodyView"
import { CommentPanel } from "./CommentPanel"
import { ConflictPane } from "./ConflictPane"
import { LockedDialog } from "./LockedDialog"
import { SaveNote } from "./SaveNote"
import { type BodyComments, type SelectionAnchor, type ThreadRange } from "./threads"
import { LOST_REASON, useBodyLock } from "./use-body-lock"

type EditorBlock = components["schemas"]["EditorBlock"]

// How long an edit may be in memory alone
const KEEP_MS = 1000

/** The blocks of a stored draft, or null when it holds none */
function draftBlocks(raw: string): EditorBlock[] | null {
  try {
    const blocks: unknown = JSON.parse(raw)
    return Array.isArray(blocks) ? (blocks as EditorBlock[]) : null
  } catch {
    return null
  }
}

/**
 * The edit page of a document or rule body (WL-REQ-1868). A task edits through its form (WL-REQ-1892). It loads
 * the body as blocks, edits it under the body lock, and saves on Save or
 * Ctrl/Cmd+S against the body_sha256 it loaded. `viewHref` is the
 * subject's cockpit page, where Close goes.
 */
export function EditBodyPage({ target, viewHref }: { target: BodyTarget; viewHref: string }) {
  const subject = useBodySubject(target)
  if (subject.error instanceof HttpError && subject.error.status === 404) return <NotFound />
  return (
    <main className="flex flex-col gap-6 p-5 pt-8 text-text-primary lg:p-page">
      {subject.isPending ? (
        <LoadingBlock label="Loading" className="h-80" />
      ) : subject.isError ? (
        <LoadError message="Couldn't load it." onRetry={() => void subject.refetch()} />
      ) : (
        <BodyEditPage
          key={subject.data.lockId}
          target={target}
          loaded={subject.data}
          viewHref={viewHref}
          reload={async () => (await subject.refetch()).data}
        />
      )}
    </main>
  )
}

function BodyEditPage({
  target,
  loaded,
  viewHref,
  reload,
}: {
  target: BodyTarget
  loaded: BodySubject
  viewHref: string
  reload: () => Promise<BodySubject | undefined>
}) {
  // The browser draft (WL-REQ-1813): unsaved blocks and the hash they were loaded against
  const actor = useMe().id ?? ""
  const draft = useDraft({ actor, form: `body:${target.kind}`, recordId: loaded.lockId, initial: { blocks: "", sha: "" } })
  const [stored] = useState(() => (draft.restored ? draftBlocks(draft.values.blocks) : null))
  // The blocks the editor was mounted with and the hash the next save is checked against
  const [base, setBase] = useState({ blocks: stored ?? loaded.blocks, sha: stored ? draft.values.sha : loaded.body_sha256, key: 0 })
  const current = useRef<EditorBlock[]>(stored ?? loaded.blocks)
  // The hash of the text the current blocks were made from, as soon as a save has it
  const sha = useRef(base.sha)
  function rebase(next: { blocks: EditorBlock[]; sha: string }) {
    current.current = next.blocks
    sha.current = next.sha
    setBase((b) => ({ ...next, key: b.key + 1 }))
  }
  const [dirty, setDirty] = useState(stored !== null)
  const [offer, setOffer] = useState(stored !== null)
  const [saving, setSaving] = useState(false)
  // Set while a save is in flight: state would lag behind a quick second Ctrl+S
  const inFlight = useRef(false)
  const [conflict, setConflict] = useState<BodyConflict | null>(null)
  const [problem, setProblem] = useState<SaveProblem>()
  const [dialog, setDialog] = useState(true)
  const [leaveError, setLeaveError] = useState<string>()
  const [editor, setEditor] = useState<BodyEditorInstance | null>(null)
  // A spec's text changes through its rules (WL-REQ-1300); the server refuses its blocks
  const spec = loaded.docKind === "spec"
  const keepTimer = useRef<ReturnType<typeof setTimeout>>(undefined)
  const keepDraft = () => {
    clearTimeout(keepTimer.current)
    keepTimer.current = undefined
    draft.flush({ blocks: JSON.stringify(current.current), sha: sha.current })
  }
  const dropDraft = () => {
    clearTimeout(keepTimer.current)
    keepTimer.current = undefined
    draft.clear()
  }
  // Leaving drops the edits or has saved them
  useEffect(() => () => clearTimeout(keepTimer.current), [])
  // For the timer, which outlives the render it was set in
  const keep = useRef(keepDraft)
  useEffect(() => {
    keep.current = keepDraft
  })
  const lock = useBodyLock(target.kind, loaded.lockId, { dirty, onBeforeRelease: keepDraft })
  const lost = lock.status === "lost"
  useEffect(() => {
    if (lost && dirty) keepDraft()
    // eslint-disable-next-line react-hooks/exhaustive-deps -- runs once per loss
  }, [lost])
  // The blocks held when the lock was lost, captured on the transition
  const [kept, setKept] = useState<EditorBlock[] | null>(null)
  if (lost !== (kept !== null)) setKept(lost ? current.current : null)
  const guard = useLeaveGuard({ dirty, onClose: () => browser.assign(viewHref) })
  const editable = lock.status === "held" && !spec
  // Threads on the body (WL-REQ-1317)
  const threads = useThreads(loaded.threads)
  const [pending, setPending] = useState<SelectionAnchor | null>(null)
  const highlights = useMemo(() => openRanges(threads.data ?? [], loaded), [threads.data, loaded])
  // Anchors count into the body as loaded: a reloaded body has its own blocks
  const comments: BodyComments | undefined =
    base.blocks === loaded.blocks ? { source: loaded.blocks, body: loaded.body, highlights, onSelect: setPending } : undefined

  /** Whether the text is stored as it is shown, with nothing typed since */
  async function save(against?: string): Promise<boolean> {
    if (lock.status !== "held" || inFlight.current) return false
    inFlight.current = true
    setSaving(true)
    setProblem(undefined)
    const sent = current.current
    try {
      const result = await saveBody(target, loaded, { blocks: sent, if_body_sha256: against ?? sha.current, lock_session: lock.session })
      if (result.ok) {
        sha.current = result.sha
        setConflict(null)
        setOffer(false)
        setProblem(result.problem)
        // What was typed while the save ran is not in it
        const done = !result.problem && current.current === sent
        setDirty(!done)
        if (done) dropDraft()
        else keepDraft()
        return done
      }
      if ("conflict" in result) setConflict(result.conflict)
      else {
        setConflict(null)
        if ("refused" in result) setProblem({ kind: "refused", block: result.refused })
        else lock.lose({ reason: "held", by: "", lock: result.lock })
      }
    } catch (e) {
      toast.error(`Couldn't save: ${(e as Error).message}`)
    } finally {
      inFlight.current = false
      setSaving(false)
    }
    if (dirty) keepDraft()
    return false
  }

  function discardDraft() {
    dropDraft()
    rebase({ blocks: loaded.blocks, sha: loaded.body_sha256 })
    setDirty(false)
    setOffer(false)
  }

  function takeAgain() {
    // The editor comes back with the blocks kept at the loss, checked against the hash it loaded
    rebase({ blocks: current.current, sha: sha.current })
    if (lock.status === "lost") lock.retry()
  }

  async function takeTheirs() {
    const fresh = await reload()
    if (!fresh) return
    rebase({ blocks: fresh.blocks, sha: fresh.body_sha256 })
    setDirty(false)
    setConflict(null)
    setProblem(undefined)
    dropDraft()
  }

  return (
    <div
      className="flex flex-col gap-6"
      onKeyDown={(e) => {
        if (e.key === "s" && (e.metaKey || e.ctrlKey)) {
          e.preventDefault()
          void save()
        }
      }}
    >
      <h1 className="text-2xl md:text-3xl">{loaded.title}</h1>
      <div className="flex items-center gap-4">
        <BodyToolbar editor={editor} disabled={!editable} />
        <Button type="button" disabled={!editable || !dirty || saving} onClick={() => void save()}>
          {saving ? "Saving…" : "Save"}
        </Button>
        <Button type="button" variant="outline" onClick={guard.requestClose}>
          Close
        </Button>
      </div>
      {problem && <SaveNote problem={problem} />}
      {spec && <p className="text-sm">A spec's text changes through its rules, so this is read-only.</p>}
      {lock.status === "locked" && !dialog && <p role="status">Read only: someone else is editing this.</p>}
      {lock.status === "lost" && (
        <div role="status" className="flex flex-wrap items-center gap-4">
          <p>
            You no longer hold the lock ({LOST_REASON[lock.lost.reason ?? ""] ?? "it was lost"}), so this is read-only. Your changes are kept in this browser.
          </p>
          <Button type="button" variant="outline" onClick={takeAgain}>
            Take the lock again
          </Button>
        </div>
      )}
      {offer && lock.status !== "lost" && (
        <div role="status" className="flex flex-wrap items-center gap-4">
          <p>Draft restored: these are your unsaved changes from earlier.</p>
          <Button type="button" variant="outline" onClick={discardDraft}>
            Discard draft
          </Button>
        </div>
      )}
      {lock.status === "failed" && (
        <div role="status" className="flex flex-wrap items-center gap-4">
          <p>Couldn't take the lock, so this is read-only.</p>
          <Button type="button" variant="outline" onClick={lock.retry}>
            Retry
          </Button>
        </div>
      )}
      <div className="grid gap-6 lg:grid-cols-4">
      <div className={cn(conflict && "grid gap-6 lg:grid-cols-2", "lg:col-span-3")}>
        {lock.status === "lost" && kept ? (
          <section aria-label="Your unsaved changes">
            <BodyView key={base.key} blocks={kept as Blocks} />
          </section>
        ) : (
        <BodyEditor
          anchors
          key={base.key}
          blocks={base.blocks as Blocks}
          readOnly={!editable}
          onEditor={setEditor}
          comments={comments}
          onChange={(blocks) => {
            current.current = blocks as unknown as EditorBlock[]
            setDirty(true)
            keepTimer.current ??= setTimeout(() => keep.current(), KEEP_MS)
            if (lock.status === "held") lock.touch()
          }}
        />
        )}
        {conflict && (
          <ConflictPane conflict={conflict} saving={saving} onKeepMine={() => void save(conflict.body_sha256 ?? "")} onTakeTheirs={() => void takeTheirs()} />
        )}
      </div>
      <CommentPanel subject={loaded.threads} version={loaded.version} threads={threads.data ?? []} pending={pending} onOpened={() => setPending(null)} />
      </div>
      {lock.status === "locked" && dialog && (
        <LockedDialog
          open
          kind={target.kind}
          id={loaded.lockId}
          lock={lock.lock}
          onClose={() => setDialog(false)}
          onReadOnly={() => setDialog(false)}
          onGoToDocument={() => {
            setDialog(true)
            lock.retry()
          }}
        />
      )}
      <UnsavedChangesDialog
        open={guard.held}
        saving={saving}
        error={leaveError}
        onSave={() =>
          void save().then((ok) => {
            if (ok) guard.proceed()
            else setLeaveError("Couldn't save everything. Your text is still in the editor.")
          })
        }
        onDiscard={guard.proceed}
        onKeepEditing={() => {
          setLeaveError(undefined)
          guard.stay()
        }}
      />
    </div>
  )
}

/**
 * The byte ranges of the open threads anchored to this subject's loaded
 * version. A spec's threads on its arranged rules carry rule bytes, which do
 * not map onto the rendered body, so they are listed without a highlight.
 */
function openRanges(threads: ReviewThread[], loaded: BodySubject): ThreadRange[] {
  const subject = loaded.threads
  return threads.flatMap((t) => {
    const a = t.anchor
    const mine = subject?.kind === "doc" ? a?.doc === subject.id && !a?.rule : a?.rule === subject?.id
    if (t.status !== "open" || !mine || a?.version !== loaded.version || a.byte_end == null || a.byte_start == null) return []
    return [{ id: t.id ?? 0, start: a.byte_start, end: a.byte_end }]
  })
}
