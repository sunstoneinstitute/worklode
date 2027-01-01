import { act, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { type ReactNode, useState } from "react"
import { describe, expect, it, vi } from "vitest"
import { LostAnswer } from "@/api/queries"
import { ReasonForm } from "@/components/approval/ReasonForm"
import { More } from "@/components/investigation/More"
import { ActForm, TextArea, TextField } from "@/components/investigation/fields"
import { KeepRefusals } from "./kept-refusal"
import { KeepWritten } from "./keep-written"

const GONE = "The page changed, and the form you were writing in is gone. This is what you had written."
const button = (name: string) => screen.getByRole("button", { name })

function Finding({ onSubmit = async () => {}, onCancel }: { onSubmit?: () => Promise<unknown>; onCancel?: () => void }) {
  const [text, setText] = useState("")
  const [on, setOn] = useState("")
  return (
    <ActForm label="Finding" submit="Save it" pending={false} onSubmit={onSubmit} onCancel={onCancel}>
      <TextArea label="What did you find?" value={text} onChange={setText} />
      <TextField label="On" type="date" value={on} onChange={setOn} />
    </ActForm>
  )
}

describe("what is written in a form that leaves the page", () => {
  /** A form that somebody else's act takes away */
  function Page({ children }: { children: (leave: () => void) => ReactNode }) {
    const [there, setThere] = useState(true)
    return (
      <KeepWritten>
        <button onClick={() => setThere(false)}>Somebody else was faster</button>
        <input aria-label="Another field" />
        {there ? children(() => setThere(false)) : null}
      </KeepWritten>
    )
  }

  it("stays to read and copy until its writer discards it", async () => {
    const user = userEvent.setup()
    render(<Page>{() => <Finding />}</Page>)
    await user.type(screen.getByLabelText("What did you find?"), "Two wells more.")
    await user.type(screen.getByLabelText("On"), "2025-11-02")
    await user.click(button("Somebody else was faster"))
    const kept = within(screen.getByRole("region", { name: "What you wrote under “Finding”" }))
    expect(kept.getByRole("alert")).toHaveTextContent(GONE)
    expect(kept.getByText("Two wells more.")).toBeInTheDocument()
    expect(kept.getByText("2 November 2025")).toBeInTheDocument()
    await user.click(kept.getByRole("button", { name: "Copy it" }))
    expect(await navigator.clipboard.readText()).toContain("Two wells more.")
    await user.click(kept.getByRole("button", { name: "Discard it" }))
    expect(screen.queryByText("Two wells more.")).not.toBeInTheDocument()
  })

  it("takes the focus of the writer, and of nobody who is somewhere else", async () => {
    const user = userEvent.setup()
    for (const elsewhere of [false, true]) {
      let leave = () => {}
      const { unmount } = render(
        <Page>
          {(go) => {
            leave = go
            return <Finding />
          }}
        </Page>,
      )
      await user.type(screen.getByLabelText("What did you find?"), "Two wells more.")
      if (elsewhere) await user.click(screen.getByLabelText("Another field"))
      act(() => leave())
      if (elsewhere) expect(screen.getByLabelText("Another field")).toHaveFocus()
      else expect(document.activeElement).toContainElement(screen.getByText("Two wells more."))
      unmount()
    }
  })

  it("says nothing when nothing was written, when it was saved or when its writer cancelled", async () => {
    const user = userEvent.setup()
    const write = () => user.type(screen.getByLabelText("What did you find?"), "Two wells more.")
    const gone = async () => {
      await waitFor(() => expect(screen.queryByLabelText("What did you find?")).not.toBeInTheDocument())
      expect(screen.queryByText(GONE)).not.toBeInTheDocument()
    }
    let page = render(<Page>{() => <Finding />}</Page>)
    await user.click(button("Somebody else was faster"))
    await gone()
    page.unmount()

    // The page has read its new state, without the form, before the act has its answer
    page = render(<Page>{(leave) => <Finding onSubmit={async () => leave()} />}</Page>)
    await write()
    await user.click(button("Save it"))
    await gone()
    page.unmount()

    render(<Page>{(leave) => <Finding onCancel={leave} />}</Page>)
    await write()
    await user.click(button("Cancel"))
    await gone()
  })

  it("stays beside the reason when the act was refused", async () => {
    const user = userEvent.setup()
    const refused = async (leave: () => void) => {
      leave()
      await Promise.resolve()
      throw new Error("somebody else saved it")
    }
    render(<KeepRefusals>{<Page>{(leave) => <ReasonForm label="Why?" submit="Send" act="Withdraw it" onSubmit={() => refused(leave)} />}</Page>}</KeepRefusals>)
    await user.type(screen.getByLabelText("Why?"), "Not needed")
    await user.click(button("Send"))
    const kept = await screen.findByRole("region", { name: "What you wrote under “Withdraw it”" })
    expect(kept).toHaveTextContent("Not needed")
    expect(screen.getByText(/Somebody else saved it/)).toBeInTheDocument()
  })

  it("goes again when it turns out to be recorded, and what was typed since stays", async () => {
    const user = userEvent.setup()
    let settle = () => {}
    const recorded = new Promise<void>((resolve) => (settle = resolve))
    const unheard = async () => {
      throw new LostAnswer(new Error("it is not known whether this was recorded"), recorded, async () => false)
    }
    render(
      <Page>
        {() => (
          <>
            <ReasonForm label="Why?" submit="Send" act="Withdraw it" onSubmit={unheard} />
            <ReasonForm label="What else?" submit="Send it" act="Ask for more" onSubmit={unheard} />
          </>
        )}
      </Page>,
    )
    const kept = (act: string) => screen.queryByRole("region", { name: `What you wrote under “${act}”` })
    await user.type(screen.getByLabelText("Why?"), "Not needed")
    await user.click(button("Send"))
    await user.type(screen.getByLabelText("What else?"), "A map")
    await user.click(button("Send it"))
    await waitFor(() => expect(button("Send it")).toBeEnabled())
    await user.type(screen.getByLabelText("What else?"), " of the wells")
    await user.click(button("Somebody else was faster"))
    await waitFor(() => expect(kept("Withdraw it")).toHaveTextContent("Not needed"))
    expect(kept("Ask for more")).toHaveTextContent(GONE)
    await act(async () => settle())
    expect(kept("Withdraw it")).not.toBeInTheDocument()
    expect(kept("Ask for more")).toHaveTextContent("“Ask for more” was recorded without your last changes. This is what you had written by then.")
    expect(kept("Ask for more")).toHaveTextContent("A map of the wells")
  })

  it("goes to the page when the part of it around the form has gone too", async () => {
    const user = userEvent.setup()
    render(
      <Page>
        {() => (
          <KeepRefusals>
            <Finding />
          </KeepRefusals>
        )}
      </Page>,
    )
    await user.type(screen.getByLabelText("What did you find?"), "Two wells more.")
    await user.click(button("Somebody else was faster"))
    expect(screen.getByRole("region", { name: "What you wrote under “Finding”" })).toHaveTextContent("Two wells more.")
  })
})

describe("More", () => {
  function Act({ gone = "", plain, onSubmit }: { gone?: string; plain?: boolean; onSubmit?: () => Promise<unknown> }) {
    return (
      <More title="Add a finding" gone={gone} plain={plain}>
        <Finding onSubmit={onSubmit} />
      </More>
    )
  }
  const field = () => screen.queryByLabelText("What did you find?")

  it("leaves with an act that is not possible any more, unless something is written in it", async () => {
    const user = userEvent.setup()
    const send = vi.fn(async () => {})
    const { rerender } = render(<Act onSubmit={send} />)
    rerender(<Act gone="Gate 1 has been answered." onSubmit={send} />)
    expect(screen.queryByText("Add a finding")).not.toBeInTheDocument()

    rerender(<Act onSubmit={send} />)
    await user.click(screen.getByText("Add a finding"))
    await user.type(field()!, "Two wells more.")
    const written = field()
    rerender(<Act gone="Gate 1 has been answered." onSubmit={send} />)
    expect(field()).toBe(written)
    expect(field()).toHaveValue("Two wells more.")
    expect(screen.getByRole("status")).toHaveTextContent("Gate 1 has been answered.")
    expect(button("Save it")).toBeDisabled()
    rerender(<Act onSubmit={send} />)
    expect(button("Save it")).toBeEnabled()

    rerender(<Act gone="Gate 1 has been answered." onSubmit={send} />)
    await user.click(button("Discard what you wrote"))
    expect(screen.queryByText("Add a finding")).not.toBeInTheDocument()
    expect(send).not.toHaveBeenCalled()
  })

  it("closes and empties its form once the act went through, and keeps it when it was refused", async () => {
    const user = userEvent.setup()
    const send = vi.fn(async () => {})
    send.mockRejectedValueOnce(new Error("too long"))
    render(<Act onSubmit={send} />)
    await user.click(screen.getByText("Add a finding"))
    await user.type(field()!, "Two wells more.")
    await user.click(button("Save it"))
    expect(await screen.findByRole("alert")).toHaveTextContent("Too long")
    expect(field()).toBeVisible()
    expect(field()).toHaveValue("Two wells more.")
    await user.click(button("Save it"))
    await waitFor(() => expect(field()).not.toBeVisible())
    expect(field()).toHaveValue("")
  })

  it("folds away an act that is no longer the main one, unless something is written in it", async () => {
    const user = userEvent.setup()
    const { rerender } = render(<Act plain />)
    expect(field()).toBeVisible()
    expect(screen.getByText("Add a finding")).not.toBeVisible()
    rerender(<Act />)
    expect(field()).not.toBeVisible()
    rerender(<Act plain />)
    await user.type(field()!, "Two wells more.")
    rerender(<Act />)
    expect(field()).toBeVisible()
    expect(field()).toHaveValue("Two wells more.")
    expect(screen.getByText("Add a finding")).toBeVisible()
  })
})
