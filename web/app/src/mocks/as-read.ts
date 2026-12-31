import { HttpResponse } from "msw"
import type { ErrorResponse } from "@/api/types"

// How the mocks keep an act on what its page showed (WL-REQ-1925): an act must
// name it, and the answer is a refusal once a test has changed it.

/** Stands for the server's hash of a text: another text has another */
export const shaOf = (text: unknown) => `sha of ${JSON.stringify(text)}`

export function refuseChanged(act: string, changed: string, why = `someone changed ${changed} after you read it`) {
  return HttpResponse.json<ErrorResponse>({ error: `nothing was ${act}, because ${why}`, changed }, { status: 409 })
}
