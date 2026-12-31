import { act, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { useState } from "react"
import { describe, expect, it } from "vitest"
import { HttpError } from "@/api/queries"
import { ActForm } from "@/components/investigation/fields"
import { KeepRefusals } from "./kept-refusal"
import { TwoStepButton } from "./two-step-button"

/** Two acts; the first goes from the page as soon as it is refused, or some time later */
function Card({ goes }: { goes: "at once" | "later" }) {
  const [gone, setGone] = useState(false)
  return (
    <KeepRefusals>
      {gone ? null : (
        <TwoStepButton
          confirm="Approve it"
          onConfirm={async () => {
            if (goes === "at once") setGone(true)
            await Promise.resolve()
            throw new HttpError(409, "somebody else approved it")
          }}
        >
          Approve
        </TwoStepButton>
      )}
      <button onClick={() => setGone(true)}>Read again</button>
      <ActForm label="Other" submit="Send" pending={false} onSubmit={() => undefined}>
        <input aria-label="Reason" />
      </ActForm>
    </KeepRefusals>
  )
}

describe("KeepRefusals", () => {
  for (const goes of ["at once", "later"] as const) {
    it(`keeps a refusal whose button leaves the page ${goes}, until the next act`, async () => {
      const user = userEvent.setup()
      render(<Card goes={goes} />)
      await user.click(screen.getByRole("button", { name: "Approve" }))
      await user.click(screen.getByRole("button", { name: "Confirm" }))
      expect(await screen.findByRole("alert")).toHaveTextContent(/somebody else approved it/i)
      await user.click(screen.getByRole("button", { name: "Read again" }))
      expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument()
      expect(screen.getAllByRole("alert")).toHaveLength(1)
      expect(screen.getByRole("alert")).toHaveTextContent("Somebody else approved it. Nothing was recorded.")
      await user.type(screen.getByLabelText("Reason"), "x")
      expect(screen.getByRole("alert")).toBeInTheDocument()
      await user.click(screen.getByRole("button", { name: "Send" }))
      await act(async () => {})
      expect(screen.queryByRole("alert")).not.toBeInTheDocument()
    })
  }
})
