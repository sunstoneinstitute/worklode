import { useId, useState } from "react"
import { perform, serverErrors } from "@/api/intake"
import { useSubmitVersion } from "@/api/stage"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { PROBLEM_TEXT } from "@/components/view/why"
import { type FreeFocus } from "@/lib/focus"
import { commitIn, fingerprint } from "@/lib/signoffs"
import { ActForm, TextArea, TextField } from "./fields"

const SHORTENED = "This link has a shortened commit hash. Open the commit on GitHub and copy the address from your browser."

/**
 * A new version of a deliverable: a link people can open, and the exact
 * version they sign off. A GitHub commit link fills in its full hash; a file
 * gives its fingerprint without leaving the computer.
 */
export function SubmitVersion({ deliverable, name, needsCommit, onDone }: { deliverable: string; name: string; needsCommit: boolean; onDone: (free: FreeFocus) => void }) {
  const submit = useSubmitVersion(deliverable)
  const [url, setUrl] = useState("")
  // undefined until typed: then the link's commit hash fills it in
  const [typedRef, setTypedRef] = useState<string>()
  const [note, setNote] = useState("")
  const [checked, setChecked] = useState(false)

  const link = commitIn(url)
  const ref = (typedRef ?? link.hash).trim()
  const refCommit = commitIn(ref)
  const problem = !ref
    ? needsCommit
      ? link.shortened
        ? SHORTENED
        : "Paste the link to the commit on GitHub above. The full hash is taken from it."
      : "Say which version this is: a version name, a date, a commit hash or a file's fingerprint."
    : needsCommit && !refCommit.hash
      ? "The analysis needs the full commit hash, 40 characters. Paste the link to the commit on GitHub above."
      : ""
  // Whoever signs it off opens it there, so no version goes in without one (WL-REQ-1994)
  const urlProblem = !url.trim()
    ? needsCommit
      ? "Paste the link to the commit on GitHub, starting with https://"
      : "Paste the link where people can open this version, starting with https://"
    : /^https:\/\/[^\s/?#]\S*$/i.test(url.trim())
      ? ""
      : "Paste the whole address, starting with https://"
  const fromServer = serverErrors(submit.error)

  return (
    <ActForm
      label={`New version of ${name}`}
      submit="Submit this version"
      pending={submit.isPending}
      onSubmit={() => {
        setChecked(true)
        if (problem || urlProblem) return
        return perform(submit, { ref: refCommit.hash && needsCommit ? refCommit.hash : ref, url: url.trim(), note: note.trim() }, (free) => {
          setUrl("")
          setTypedRef(undefined)
          setNote("")
          setChecked(false)
          onDone(free)
        })
      }}
    >
      <TextField
        label="Link"
        type="url"
        hint={needsCommit ? "The commit on GitHub that holds exactly this analysis." : "Where the people who sign it off can open it: a document, a dataset page or a commit on GitHub."}
        value={url}
        onChange={setUrl}
        error={urlProblem && checked ? urlProblem : link.shortened && typedRef === undefined ? SHORTENED : fromServer.url}
      />
      <TextField
        label="Exact version"
        hint={
          needsCommit
            ? "The full commit hash. It is filled in from the link."
            : "What makes this version different from every other: a commit hash, “Draft 2”, a date, or a file's fingerprint."
        }
        value={typedRef ?? link.hash}
        onChange={setTypedRef}
        error={checked && problem ? problem : fromServer.ref}
      />
      {needsCommit ? null : <Fingerprint typed={ref} onFingerprint={setTypedRef} />}
      <TextArea label="What changed?" hint="For the people who sign it off. One or two sentences." rows={2} value={note} onChange={setNote} error={fromServer.note} />
    </ActForm>
  )
}

/** Fills in a chosen file's SHA-256. The file is read here and sent nowhere. */
function Fingerprint({ typed, onFingerprint }: { typed: string; onFingerprint: (ref: string) => void }) {
  const id = useId()
  const [state, setState] = useState<"" | "reading" | "failed">("")
  // Said only while its fingerprint is what stands above
  const [file, setFile] = useState({ name: "", ref: "" })
  const status = {
    "": file.ref && file.ref === typed ? `Fingerprint of ${file.name} filled in above.` : "",
    reading: "Reading the file…",
    failed: "This file could not be read. Type a version name above instead.",
  }[state]
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <Label htmlFor={id} className="text-sm font-medium">
        Or use a file as the exact version
      </Label>
      <p id={`${id}-hint`} className="text-13 text-text-primary/75">
        The file stays on your computer and is not uploaded. Only its fingerprint is written above: anyone with the same file gets the same one.
      </p>
      <Input
        id={id}
        type="file"
        aria-describedby={`${id}-hint`}
        className="h-11 cursor-pointer px-4 py-2.5"
        onChange={async (e) => {
          const input = e.currentTarget
          const picked = input.files?.[0]
          if (!picked) return
          setState("reading")
          try {
            const ref = await fingerprint(picked)
            onFingerprint(ref)
            setFile({ name: picked.name, ref })
            setState("")
          } catch {
            setState("failed")
          }
          // Emptied, so the same file counts as picked again after it changed
          input.value = ""
        }}
      />
      <p role="status" className={state === "failed" ? `text-13 ${PROBLEM_TEXT}` : "text-13 text-text-primary/75"}>
        {status}
      </p>
    </div>
  )
}
