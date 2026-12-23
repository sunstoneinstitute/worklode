import { expect, test } from "vitest"
import { Toaster } from "@/components/ui/sonner"
import { BodyEditor } from "@/editor/BodyEditor"
import styleHashes from "@/style-hashes.json"
import { renderWithRouter } from "@/test/render"

async function sha256(text: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text))
  return `sha256-${btoa(String.fromCharCode(...new Uint8Array(digest)))}`
}

// The server's policy allows only these injected stylesheets (WL-REQ-1304). If a
// library upgrade fails this test, update the JSON file and spaStyleHashes in
// internal/api/spa.go.
test("style-hashes.json lists every stylesheet the libraries inject", async () => {
  await renderWithRouter(
    <>
      <Toaster />
      <BodyEditor blocks={[{ type: "paragraph", content: "hi" }]} onChange={() => {}} />
    </>,
  )
  const injected = await Promise.all([...document.querySelectorAll("style")].map((s) => sha256(s.textContent)))
  expect([...new Set(injected)].sort()).toEqual([...styleHashes].sort())
})
