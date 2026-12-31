import { act, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { QueryClient, QueryClientProvider, useMutation } from "@tanstack/react-query"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { useState } from "react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { ApprovalDecision } from "@/components/approval/ApprovalDecision"
import { ReasonForm } from "@/components/approval/ReasonForm"
import { DecisionForm } from "@/components/investigation/DecisionForm"
import { ActForm } from "@/components/investigation/fields"
import { ConfirmDialog } from "@/components/ui/confirm-dialog"
import { AIM } from "@/hooks/use-aimed"
import { useSeenVersion } from "@/hooks/use-seen-version"
import { refuseChanged, shaOf } from "@/mocks/as-read"
import { server } from "@/mocks/node"
import { TwoStepButton } from "./two-step-button"

const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }))

describe("two clicks on one button", () => {
  /** A mutation says that it runs only some time after the click */
  function Form({ write }: { write: (what: string) => Promise<unknown> }) {
    const act = useMutation({ mutationFn: write })
    return (
      <>
        <DecisionForm label="Decision" approve="Approve" refuse="Refuse" refuseHint="" pending={act.isPending} onDecide={(verdict) => act.mutateAsync(verdict)} />
        <TwoStepButton confirm="Close it" onConfirm={() => act.mutateAsync("close")}>
          Close
        </TwoStepButton>
      </>
    )
  }
  const open = (write: (what: string) => Promise<unknown>) =>
    render(
      <QueryClientProvider client={new QueryClient()}>
        <Form write={write} />
      </QueryClientProvider>,
    )

  for (const name of ["Approve", "Refuse", "Confirm"]) {
    it(`send once: ${name}`, async () => {
      let answer: (() => void)[] = []
      const write = vi.fn(() => new Promise<void>((resolve) => answer.push(resolve)))
      open(write)
      fireEvent.change(screen.getByLabelText("Note"), { target: { value: "No" } })
      if (name === "Confirm") click("Close")
      const button = screen.getByRole("button", { name })
      fireEvent.click(button)
      fireEvent.click(button)
      await waitFor(() => expect(write).toHaveBeenCalled())
      expect(write).toHaveBeenCalledOnce()
      // It takes the next act once the first has its answer
      answer.forEach((done) => done())
      answer = []
      await waitFor(() => expect(screen.getByRole("button", { name: "Approve" })).not.toHaveAttribute("aria-disabled"))
      click("Approve")
      await waitFor(() => expect(write).toHaveBeenCalledTimes(2))
      answer.forEach((done) => done())
      await screen.findByRole("button", { name: "Approve" })
    })
  }
})

describe("a focus move that comes a moment after the act", () => {
  const frame = () => act(() => new Promise<void>((resolve) => requestAnimationFrame(() => setTimeout(resolve))))
  function Fields({ act: taken }: { act?: () => Promise<unknown> }) {
    const [checked, setChecked] = useState(false)
    return (
      <>
        <ActForm
          label="Source"
          submit="Add it"
          pending={false}
          onSubmit={() => {
            setChecked(true)
            return undefined
          }}
        >
          <input aria-label="Title" aria-invalid={checked} />
          <input aria-label="Link" />
        </ActForm>
        <TwoStepButton confirm="Remove it" onConfirm={taken ?? (async () => {})}>
          Remove
        </TwoStepButton>
      </>
    )
  }

  it("shows the field that is missing, unless the reader is already in another one", async () => {
    render(<Fields />)
    const add = screen.getByRole("button", { name: "Add it" })
    add.focus()
    fireEvent.click(add)
    await frame()
    expect(screen.getByLabelText("Title")).toHaveFocus()
    add.focus()
    fireEvent.click(add)
    screen.getByLabelText("Link").focus()
    await frame()
    expect(screen.getByLabelText("Link")).toHaveFocus()
  })

  it("goes back to a button whose act is done, unless the reader is already somewhere else", async () => {
    let answer = () => {}
    render(<Fields act={() => new Promise<void>((resolve) => (answer = resolve))} />)
    for (const elsewhere of [false, true]) {
      click("Remove")
      click("Confirm")
      if (elsewhere) screen.getByLabelText("Link").focus()
      answer()
      const button = await screen.findByRole("button", { name: "Remove" })
      expect(elsewhere ? screen.getByLabelText("Link") : button).toHaveFocus()
    }
  })
})

describe("a click that was on its way before the act was there", () => {
  let start = 0
  beforeEach(() => {
    AIM.ms = 600
    vi.useFakeTimers({ toFake: ["performance"] })
    // The clock of a page only goes forward
    vi.advanceTimersByTime((start += 60_000))
  })
  afterEach(() => {
    AIM.ms = 0
    vi.useRealTimers()
  })
  const later = () => vi.advanceTimersByTime(600)

  it("does not count for the act that took the first one's place", async () => {
    const acts: string[] = []
    /** The same form, in the same place, for one act after the other */
    function Acts() {
      const [at, setAt] = useState(0)
      const act = ["Authorize AI pre-research", "Accept", "Archive"][at]
      return (
        <ActForm
          label={act}
          submit={act}
          pending={false}
          onSubmit={async () => {
            acts.push(act)
            setAt(at + 1)
          }}
        >
          {null}
        </ActForm>
      )
    }
    render(<Acts />)
    later()
    click("Authorize AI pre-research")
    fireEvent.click(await screen.findByRole("button", { name: "Accept" }))
    vi.advanceTimersByTime(500)
    click("Accept")
    expect(acts).toEqual(["Authorize AI pre-research"])
    later()
    click("Accept")
    expect(await screen.findByRole("button", { name: "Archive" })).toBeInTheDocument()
    expect(acts).toEqual(["Authorize AI pre-research", "Accept"])
  })

  it("does not count for an act that moved up when the one above it was done", async () => {
    const acts: string[] = []
    function Acts() {
      const [done, setDone] = useState(false)
      return (
        <>
          {done ? null : (
            <TwoStepButton
              confirm="Approve the first"
              onConfirm={async () => {
                acts.push("first")
                setDone(true)
              }}
            >
              First
            </TwoStepButton>
          )}
          <DecisionForm label="Second" approve="Approve the second" refuse="Refuse it" refuseHint="" pending={false} onDecide={async (verdict) => acts.push(verdict)} />
        </>
      )
    }
    render(<Acts />)
    later()
    click("First")
    later()
    click("Confirm")
    await waitFor(() => expect(screen.queryByRole("button", { name: "First" })).not.toBeInTheDocument())
    fireEvent.change(screen.getByLabelText("Note"), { target: { value: "No" } })
    click("Approve the second")
    click("Refuse it")
    expect(acts).toEqual(["first"])
    later()
    click("Refuse it")
    await waitFor(() => expect(acts).toEqual(["first", "refuse"]))
  })

  it("does not count for an act that the first click made possible", async () => {
    const acts: string[] = []
    const act = (name: string) => async () => acts.push(name)
    /** What cannot be done before the change is read, and what could be all along and moves up under the pointer */
    function Page() {
      const [version, setVersion] = useState("v1")
      const seen = useSeenVersion(version)
      const wait = seen.changed ? "Read it first." : ""
      return (
        <>
          <button onClick={() => setVersion("v2")}>Somebody else submits</button>
          {seen.changed ? <button onClick={seen.markSeen}>I have read it</button> : null}
          <DecisionForm label="Sign-off" approve="Approve" refuse="Refuse" refuseHint="" pending={false} paused={wait} onDecide={act("sign-off")} />
          <TwoStepButton confirm="Publish it now" disabledReason={wait || undefined} onConfirm={act("publish")}>
            Publish
          </TwoStepButton>
          <ActForm label="Source" submit="Add the source" pending={false} onSubmit={act("source")}>
            {null}
          </ActForm>
        </>
      )
    }
    render(<Page />)
    fireEvent.change(screen.getByLabelText("Note"), { target: { value: "No" } })
    click("Somebody else submits")
    later()
    click("I have read it")
    for (const button of ["Approve", "Refuse", "Publish", "Add the source"]) click(button)
    expect(acts).toEqual([])
    expect(screen.queryByRole("group", { name: "Publish it now" })).not.toBeInTheDocument()
    later()
    click("Approve")
    expect(acts).toEqual(["sign-off"])
    await waitFor(() => expect(screen.getByRole("button", { name: "Approve" })).not.toHaveAttribute("aria-disabled"))
    later()
    click("Publish")
    expect(screen.getByRole("group", { name: "Publish it now" })).toBeInTheDocument()
  })

  it("does not count for an act that became possible by itself just before", () => {
    const send = vi.fn(async () => {})
    const form = (paused: string) => (
      <>
        <DecisionForm label="Sign-off" approve="Approve" refuse="Refuse" refuseHint="" pending={false} paused={paused} onDecide={send} />
        <TwoStepButton confirm="Publish it now" disabledReason={paused || undefined} onConfirm={send}>
          Publish
        </TwoStepButton>
      </>
    )
    const { rerender } = render(form("It is loading."))
    later()
    rerender(form(""))
    click("Approve")
    click("Publish")
    expect(send).not.toHaveBeenCalled()
    expect(screen.queryByRole("group", { name: "Publish it now" })).not.toBeInTheDocument()
    later()
    click("Approve")
    expect(send).toHaveBeenCalledOnce()
  })

  it("asks first, however fast the second click comes, and leaves the question open", async () => {
    const send = vi.fn(async () => {})
    render(
      <TwoStepButton confirm="Close this project for good" onConfirm={send}>
        Close
      </TwoStepButton>,
    )
    click("Close")
    expect(screen.getByRole("button", { name: "Close" })).toBeInTheDocument()
    later()
    click("Close")
    click("Confirm")
    click("Cancel")
    expect(send).not.toHaveBeenCalled()
    expect(screen.getByRole("group", { name: "Close this project for good" })).toBeInTheDocument()
    later()
    click("Confirm")
    expect(await screen.findByRole("button", { name: "Close" })).toBeInTheDocument()
    expect(send).toHaveBeenCalledOnce()
  })

  it("does not answer the question while the key that asked it is still held", async () => {
    const user = userEvent.setup()
    const send = vi.fn(async () => {})
    render(
      <TwoStepButton confirm="Close this project for good" onConfirm={send}>
        Close
      </TwoStepButton>,
    )
    AIM.ms = 0
    await user.tab()
    await user.keyboard("{Enter>5/}")
    expect(send).not.toHaveBeenCalled()
    await user.keyboard("{Enter}")
    expect(send).toHaveBeenCalledOnce()
  })

  it("does not replace somebody else's words that came in just before", async () => {
    const save = vi.fn(async () => {})
    const form = (stored: string) => <ReasonForm label="What does it mean?" submit="Save" initial={stored} onSubmit={save} />
    const { rerender } = render(form(""))
    fireEvent.change(screen.getByRole("textbox"), { target: { value: "Mine" } })
    later()
    rerender(form("Theirs"))
    click("Save")
    expect(save).not.toHaveBeenCalled()
    later()
    rerender(form("Theirs, again"))
    click("Save")
    expect(save).not.toHaveBeenCalled()
    later()
    click("Save")
    expect(save).toHaveBeenCalledExactlyOnceWith("Mine")
    await waitFor(() => expect(screen.getByRole("button", { name: "Save" })).toBeEnabled())
  })

  it("does not answer an impact review whose note came in just before", async () => {
    const sent: unknown[] = []
    let answer = () => {}
    server.use(
      http.post("/api/v1/approvals/5/decide", async ({ request }) => {
        sent.push(((await request.json()) as { note_sha256?: string }).note_sha256)
        await new Promise<void>((resolve) => (answer = resolve))
        return refuseChanged("decided", "acme/site#8")
      }),
    )
    const client = new QueryClient()
    const about = (note: string) => (
      <QueryClientProvider client={client}>
        <ApprovalDecision approval={{ id: 5, review_kind: "impact", state: "awaiting", subject_revision: "1", note, note_sha256: shaOf(note), decide: { allowed: true } }} />
      </QueryClientProvider>
    )
    const { rerender } = render(about("Old"))
    later()
    click("Confirm decision holds")
    later()
    click("Confirm")
    await waitFor(() => expect(sent).toHaveLength(1))
    rerender(about("New"))
    answer()
    await screen.findByRole("alert")
    click("Confirm decision holds")
    expect(screen.queryByRole("button", { name: "Confirm" })).not.toBeInTheDocument()
    later()
    click("Confirm decision holds")
    later()
    click("Confirm")
    await waitFor(() => expect(sent).toEqual([shaOf("Old"), shaOf("New")]))
    answer()
    await waitFor(() => expect(screen.getByRole("button", { name: "Confirm decision holds" })).toBeInTheDocument())
  })

  it("does not decide over somebody else's decision that came in just before", async () => {
    const sent: unknown[] = []
    server.use(
      http.post("/api/v1/approvals/6/decide", async ({ request }) => {
        sent.push(((await request.json()) as { decision_sha256?: string }).decision_sha256)
        return HttpResponse.json({ id: 6 })
      }),
    )
    const client = new QueryClient()
    const about = (decision: string) => (
      <QueryClientProvider client={client}>
        <ApprovalDecision approval={{ id: 6, state: decision ? "changes_requested" : "awaiting", subject_revision: "1", decision_note: decision, decision_sha256: shaOf(decision), decide: { allowed: true } }} />
      </QueryClientProvider>
    )
    const { rerender } = render(about(""))
    later()
    click("Approve")
    later()
    rerender(about("Cite the source."))
    // The question about the approval as it was is gone, and the button under the pointer does not ask the next one yet
    expect(screen.queryByRole("button", { name: "Confirm" })).not.toBeInTheDocument()
    click("Approve")
    expect(screen.queryByRole("button", { name: "Confirm" })).not.toBeInTheDocument()
    later()
    click("Approve")
    later()
    click("Confirm")
    await waitFor(() => expect(sent).toEqual([shaOf("Cite the source.")]))
    await waitFor(() => expect(screen.getByRole("button", { name: "Approve" })).toBeInTheDocument())
  })

  it("does not send a reason or say yes in a dialog", async () => {
    const reason = vi.fn(async () => {})
    const yes = vi.fn()
    render(
      <>
        <ReasonForm label="Why?" submit="Withdraw" onSubmit={reason} />
        <ConfirmDialog open message="Share it?" onConfirm={yes} onOpenChange={() => {}} />
      </>,
    )
    const withdraw = screen.getByRole("button", { name: "Withdraw", hidden: true })
    fireEvent.click(withdraw)
    click("Yes")
    expect(reason).not.toHaveBeenCalled()
    expect(yes).not.toHaveBeenCalled()
    later()
    fireEvent.click(withdraw)
    click("Yes")
    expect(reason).toHaveBeenCalledOnce()
    expect(yes).toHaveBeenCalledOnce()
    await waitFor(() => expect(withdraw).toBeEnabled())
  })
})
