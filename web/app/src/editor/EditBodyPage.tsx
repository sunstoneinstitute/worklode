import { useEffect, useMemo, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { type BodyConflict, saveBody } from "@/api/mutations"
import { type BodySubject, type BodyTarget, useBodySubject, useMe, useThreads } from "@/api/queries"
import { browser } from "@/api/session"
import { markStale } from "@/api/query-client"
import type { components } from "@/api/schema"
import { Button } from "@/components/ui/button"
import { UnsavedChangesDialog } from "@/components/ui/unsaved-changes-dialog"
import { Main } from "@/components/view/main"
import { QueryPage } from "@/components/view/page"
import { useDraft } from "@/hooks/use-draft"
import { useLeaveGuard } from "@/hooks/use-leave-guard"
import { usePageTitle } from "@/hooks/use-page-title"
import { cn } from "cn"
import { type Blocks, BodyEditor, type BodyEditorInstance } from "./BodyEditor"
import { BodyToolbar } from "./BodyToolbar"
import { BodyView } from "./BodyView"
import { CommentPanel } from "./CommentPanel"
import { ConflictPane } from "./ConflictPane"
import { LockedDialog } from "./LockedDialog"
import { LockedNote } from "./LockedNote"
import { PlanLength, usePlanLength } from "./PlanLength"
import { sha256Hex } from "./bytes"
import { type BodyComments, type SelectionAnchor, openRanges } from "./threads"
import { LOST_REASON, useBodyLock } from "./use-body-lock"

type EditorBlock = components["schemas"]["EditorBlock"]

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
  return (
    <QueryPage query={subject} noun="the text">
      {(loaded) => (
        <Main className="flex flex-col gap-6 p-5 pt-8 text-text-primary lg:p-page">
          <BodyEditPage key={loaded.lockId} target={target} loaded={loaded} viewHref={viewHref} reload={async () => (await subject.refetch()).data} />
        </Main>
      )}
    </QueryPage>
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
  usePageTitle(`Edit ${target.ref}`)
  // The browser draft (WL-REQ-1813): unsaved blocks and the hash they were loaded against
  const queryClient = useQueryClient()
  const actor = useMe().id ?? ""
  const draft = useDraft({ actor, form: `body:${target.kind}`, recordId: loaded.lockId, initial: { blocks: "", sha: "" } })
  const [stored] = useState(() => (draft.restored ? draftBlocks(draft.values.blocks) : null))
  // The blocks the editor was mounted with and the hash the next save is checked against
  const [base, setBase] = useState({ blocks: stored ?? loaded.blocks, sha: stored ? draft.values.sha : loaded.body_sha256, key: 0 })
  const current = useRef<EditorBlock[]>(stored ?? loaded.blocks)
  const [dirty, setDirty] = useState(stored !== null)
  const [offer, setOffer] = useState(stored !== null)
  const [saving, setSaving] = useState(false)
  const [conflict, setConflict] = useState<BodyConflict | null>(null)
  const [dialog, setDialog] = useState(true)
  const [leaveError, setLeaveError] = useState<string>()
  const [editor, setEditor] = useState<BodyEditorInstance | null>(null)
  // A spec's text changes through its rules (WL-REQ-1300); the server refuses its blocks
  const spec = loaded.docKind === "spec"
  const keepDraft = () => draft.flush({ blocks: JSON.stringify(current.current), sha: base.sha })
  const lock = useBodyLock(target.kind, loaded.lockId, { dirty, onBeforeRelease: keepDraft })
  const lost = lock.status === "lost"
  useEffect(() => {
    if (lost && dirty) keepDraft()
    // eslint-disable-next-line react-hooks/exhaustive-deps -- runs once per loss
  }, [lost])
  // The blocks held when the lock was lost, captured on the transition
  const [kept, setKept] = useState<EditorBlock[] | null>(null)
  if (lost !== (kept !== null)) setKept(lost ? current.current : null)
  const { length, measure } = usePlanLength(loaded.docKind === "plan" ? loaded.lockId : undefined)
  // The text an editor starts with: as loaded, from a draft, or newer
  useEffect(() => measure(current.current, 0), [measure, base.key])
  const guard = useLeaveGuard({ dirty, onClose: () => browser.assign(viewHref) })
  const editable = lock.status === "held" && !spec
  // Threads on the body (WL-REQ-1317)
  const threads = useThreads(loaded.threads)
  const [pending, setPending] = useState<SelectionAnchor | null>(null)
  const highlights = useMemo(() => openRanges(threads.data ?? [], loaded.threads, loaded.version), [threads.data, loaded])
  // Anchors count into the body as loaded: a reloaded body has its own blocks
  const comments: BodyComments | undefined =
    base.blocks === loaded.blocks ? { source: loaded.blocks, body: loaded.body, highlights, onSelect: setPending } : undefined

  async function save(against: string): Promise<boolean> {
    if (lock.status !== "held" || saving) return false
    setSaving(true)
    try {
      const result = await saveBody(target, loaded, { blocks: current.current, if_body_sha256: against, lock_session: lock.session })
      if (result.ok) {
        const sha = await sha256Hex(result.body)
        setBase((b) => ({ ...b, sha }))
        setDirty(false)
        setConflict(null)
        setOffer(false)
        draft.clear()
        // The page it was opened from, and every other that shows this text,
        // reads it again: Back must not show the text as it was
        for (const queryKey of [["rules"], ["docs"]]) queryClient.removeQueries({ queryKey, type: "inactive" })
        void markStale(queryClient)
        return true
      }
      if ("conflict" in result) setConflict(result.conflict)
      else {
        setConflict(null)
        lock.lose({ reason: "held", by: "", lock: result.lock })
      }
    } catch (e) {
      toast.error(`Couldn't save: ${(e as Error).message}`)
    } finally {
      setSaving(false)
    }
    return false
  }

  function discardDraft() {
    draft.clear()
    current.current = loaded.blocks
    setBase((b) => ({ blocks: loaded.blocks, sha: loaded.body_sha256, key: b.key + 1 }))
    setDirty(false)
    setOffer(false)
  }

  function takeAgain() {
    // The editor comes back with the blocks kept at the loss, checked against the hash it loaded
    setBase((b) => ({ ...b, blocks: current.current, key: b.key + 1 }))
    if (lock.status === "lost") lock.retry()
  }

  /** Puts the text as it is stored now in the editor; false when it could not be read */
  async function showStored() {
    const fresh = await reload()
    if (!fresh) return false
    current.current = fresh.blocks
    setBase((b) => ({ blocks: fresh.blocks, sha: fresh.body_sha256, key: b.key + 1 }))
    return true
  }

  /** Takes a lock that is free again. Whoever held it may have saved a newer text, so that is read first. */
  async function startEditing() {
    if (!dirty) await showStored()
    setDialog(true)
    if (lock.status === "locked") lock.retry()
  }

  async function takeTheirs() {
    if (!(await showStored())) return
    setDirty(false)
    setConflict(null)
    draft.clear()
  }

  return (
    <div
      className="flex flex-col gap-6"
      onKeyDown={(e) => {
        if (e.key === "s" && (e.metaKey || e.ctrlKey)) {
          e.preventDefault()
          void save(base.sha)
        }
      }}
    >
      <h1 className="text-2xl md:text-3xl">{loaded.title}</h1>
      <div className="flex items-center gap-4">
        <BodyToolbar editor={editor} disabled={!editable} />
        <Button type="button" disabled={!editable || !dirty || saving} onClick={() => void save(base.sha)}>
          {saving ? "Saving…" : "Save"}
        </Button>
        <Button type="button" variant="outline" onClick={guard.requestClose}>
          Close
        </Button>
      </div>
      {loaded.docKind === "plan" && <PlanLength length={length} />}
      {spec && <p className="text-sm">A spec's text changes through its rules, so this is read-only.</p>}
      {lock.status === "locked" && !dialog && <LockedNote lock={lock.lock} held="Read only: someone else is editing this." onEdit={() => void startEditing()} />}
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
      <div className="grid grid-cols-1 gap-6 lg:grid-cols-4">
      <div className={cn(conflict && "grid grid-cols-1 gap-6 lg:grid-cols-2", "min-w-0 lg:col-span-3")}>
        {lock.status === "lost" && kept ? (
          <section aria-label="Your unsaved changes">
            <BodyView key={base.key} blocks={kept as Blocks} anchors />
          </section>
        ) : (
        <BodyEditor
          key={base.key}
          blocks={base.blocks as Blocks}
          readOnly={!editable}
          onEditor={setEditor}
          comments={comments}
          onChange={(blocks) => {
            current.current = blocks as unknown as EditorBlock[]
            setDirty(true)
            measure(current.current)
            if (lock.status === "held") lock.touch()
          }}
        />
        )}
        {conflict && (
          <ConflictPane conflict={conflict} saving={saving} onKeepMine={() => void save(conflict.body_sha256 ?? "")} onTakeTheirs={() => void takeTheirs()} />
        )}
      </div>
      <CommentPanel subject={loaded.threads} version={loaded.version} threads={threads.data ?? []} pending={pending} onDone={() => setPending(null)} />
      </div>
      {lock.status === "locked" && dialog && (
        <LockedDialog
          open
          kind={target.kind}
          id={loaded.lockId}
          lock={lock.lock}
          onUnlocked={lock.freed}
          onClose={() => setDialog(false)}
          onReadOnly={() => setDialog(false)}
          onGoToDocument={() => void startEditing()}
        />
      )}
      <UnsavedChangesDialog
        open={guard.held}
        saving={saving}
        error={leaveError}
        onSave={() =>
          void save(base.sha).then((ok) => {
            if (ok) guard.proceed()
            else setLeaveError("Couldn't save. Your changes are still in the editor.")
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
