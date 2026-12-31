import { HttpResponse, delay } from "msw"
import { Refusal } from "../investigation"

const LATENCY_MS = import.meta.env.MODE === "test" ? 0 : 150

/** Runs an act and answers its refusal the way the server does */
export async function act(run: () => Response | Promise<Response>): Promise<Response> {
  await delay(LATENCY_MS)
  try {
    return await run()
  } catch (e) {
    if (e instanceof Refusal) return HttpResponse.json({ error: e.message, fields: e.fields, changed: e.changed }, { status: e.status })
    throw e
  }
}

export const handlers = []
