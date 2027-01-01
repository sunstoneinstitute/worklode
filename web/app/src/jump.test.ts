import { fireEvent, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { http, HttpResponse } from "msw"
import { createElement } from "react"
import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { pageSession } from "@/api/session"
import { server } from "@/mocks/node"
// The jump box (WL-REQ-1246)
import "@/jump.js"

type Entry = { ref: string; state?: string; title: string; fill?: string }

const tasks: Entry[] = [
  { ref: "WL-512", state: "ready", title: "Five hundred and twelve" },
  { ref: "WL-5", state: "merged", title: "Five" },
]

// The queries the box asked for, and the links it clicked
let asked: string[] = []
let went: string[] = []

function answer(entries: (q: string) => Entry[]) {
  server.use(
    http.get("/api/v1/jump", ({ request }) => {
      const q = new URL(request.url).searchParams.get("q") ?? ""
      asked.push(q)
      return HttpResponse.json({ entries: entries(q) })
    }),
  )
}

function catchClick(event: MouseEvent) {
  const a = (event.target as Element).closest("a")
  if (!a) return
  went.push(a.getAttribute("href")!)
  event.preventDefault()
}

const shortcut = (init: KeyboardEventInit = {}) =>
  fireEvent.keyDown(document.body, { key: "k", ctrlKey: true, ...init })
const box = () => screen.queryByRole("dialog", { name: "Jump to a reference" })
const input = () => screen.getByRole<HTMLInputElement>("combobox")
const press = (key: string) => fireEvent.keyDown(input(), { key })
const type = (value: string) => fireEvent.input(input(), { target: { value } })
const options = () => screen.queryAllByRole("option")
const status = () => screen.getByRole("status")

beforeEach(() => {
  asked = []
  went = []
  answer(() => tasks)
  document.addEventListener("click", catchClick)
})

afterEach(() => {
  document.querySelector("dialog")?.close()
  document.removeEventListener("click", catchClick)
})

async function open() {
  shortcut()
  await waitFor(() => expect(options()).toHaveLength(2))
}

describe("jump box", () => {
  it("opens on the shortcut, and closes on it again", async () => {
    expect(box()).toBeNull()
    await open()
    expect(box()).not.toBeNull()
    expect(input()).toHaveFocus()
    expect(options()[0]).toHaveTextContent("WL-512 ready Five hundred and twelve")
    expect(shortcut()).toBe(false) // default prevented
    expect(box()).toBeNull()
  })

  it("leaves a prevented event alone", () => {
    const event = new KeyboardEvent("keydown", {
      key: "k",
      ctrlKey: true,
      bubbles: true,
      cancelable: true,
    })
    event.preventDefault()
    document.body.dispatchEvent(event)
    expect(box()).toBeNull()
  })

  it("closes on Escape", async () => {
    await open()
    press("Escape")
    expect(box()).toBeNull()
  })

  it("prefers a complete typed reference over the first entry", async () => {
    await open()
    type("wl-5")
    await waitFor(() => expect(asked).toContain("wl-5"))
    press("Enter")
    expect(went).toEqual(["/WL-5"])
    expect(box()).toBeNull()
  })

  it("goes to a typed reference whose infix has no completions", async () => {
    answer(() => [])
    shortcut()
    type("WL-MILE-2")
    press("Enter")
    expect(went).toEqual(["/WL-MILE-2"])
  })

  it("follows the arrow keys, which wrap", async () => {
    await open()
    expect(input()).not.toHaveAttribute("aria-activedescendant")
    press("ArrowDown")
    expect(input()).toHaveAttribute("aria-activedescendant", options()[0].id)
    expect(options()[0]).toHaveAttribute("aria-selected", "true")
    press("ArrowDown")
    press("ArrowDown")
    expect(input()).toHaveAttribute("aria-activedescendant", options()[0].id)
    press("ArrowUp")
    expect(input()).toHaveAttribute("aria-activedescendant", options()[1].id)
    expect(options()[0]).toHaveAttribute("aria-selected", "false")
    type("W")
    expect(input()).not.toHaveAttribute("aria-activedescendant")
  })

  it("goes to the selected entry", async () => {
    await open()
    type("WL-5")
    await waitFor(() => expect(asked).toContain("WL-5"))
    await waitFor(() => expect(options()).toHaveLength(2))
    press("ArrowDown")
    press("Enter")
    expect(went).toEqual(["/WL-512"])
  })

  it("goes to the first entry for an incomplete reference, once it is listed", async () => {
    await open()
    answer(() => [tasks[1]])
    type("WL-")
    press("Enter") // the list is still the one for the previous input
    expect(went).toEqual([])
    await waitFor(() => expect(options()).toHaveLength(1))
    press("Enter")
    expect(went).toEqual(["/WL-5"])
  })

  it("chooses a clicked entry", async () => {
    await open()
    fireEvent.click(options()[1])
    expect(went).toEqual(["/WL-5"])
  })

  it("fills the input from a fill entry and asks again", async () => {
    answer((q) =>
      q === "" ? [{ ref: "WL", title: "Worklode", fill: "WL-" }, tasks[0]] : tasks,
    )
    await open()
    press("Enter")
    expect(input()).toHaveValue("WL-")
    await waitFor(() => expect(asked).toEqual(["", "WL-"]))
    expect(went).toEqual([])
    expect(box()).not.toBeNull()
  })

  it("says when nothing matches", async () => {
    answer(() => [])
    shortcut()
    await waitFor(() => expect(status()).toHaveTextContent("No match"))
    expect(input()).toHaveAttribute("aria-expanded", "false")
  })

  it("says when the request fails, and still goes to a typed reference", async () => {
    server.use(http.get("/api/v1/jump", () => new HttpResponse(null, { status: 500 })))
    shortcut()
    await waitFor(() =>
      expect(status()).toHaveTextContent("Couldn't load suggestions"),
    )
    type("WL-REQ-12")
    press("Enter")
    expect(went).toEqual(["/WL-REQ-12"])
  })

  it("asks as the person the page was loaded for, and tells the page when nobody is signed in", async () => {
    pageSession.isFor("ada")
    let named: string | null = null
    server.use(
      http.get("/api/v1/jump", ({ request }) => {
        named = request.headers.get("X-Lode-Actor")
        return HttpResponse.json({ error: "unauthorized" }, { status: 401 })
      }),
    )
    shortcut()
    await waitFor(() => expect(status()).toHaveTextContent("Couldn't load suggestions"))
    expect(named).toBe("ada")
    expect(pageSession.lasts()).toBe(false)
  })

  it("sets server values as text", async () => {
    answer(() => [{ ref: "WL-1", state: "ready", title: "<img src=x>" }])
    shortcut()
    await waitFor(() => expect(options()).toHaveLength(1))
    expect(options()[0].querySelector("img")).toBeNull()
    expect(options()[0]).toHaveTextContent("<img src=x>")
  })
})

describe("jump box over a Radix dialog (WL-REQ-1246)", () => {
  const under = () => screen.queryByRole("textbox", { name: "URL", hidden: true })

  function openUnder() {
    // Radix hides what is already on the page from role queries
    document.querySelector("dialog.jump")?.remove()
    render(
      createElement(
        Dialog,
        { defaultOpen: true },
        createElement(
          DialogContent,
          { "aria-describedby": undefined },
          createElement(DialogTitle, null, "Link"),
          createElement("input", { "aria-label": "URL", defaultValue: "https://example.org" }),
        ),
      ),
    )
  }

  it("takes the first Escape and leaves the second to the dialog", async () => {
    openUnder()
    await open()
    // On the box's input: jsdom has no inert, so the dialog's focus trap takes focus
    press("Escape")
    expect(box()).toBeNull()
    expect(under()).toHaveValue("https://example.org")
    await userEvent.keyboard("{Escape}")
    expect(under()).toBeNull()
  })

  it("keeps the Escape that ends an IME composition from the dialog", async () => {
    openUnder()
    await open()
    fireEvent.keyDown(input(), { key: "Escape", isComposing: true })
    expect(box()).not.toBeNull()
    expect(under()).not.toBeNull()
  })

  it("leaves Escape to the dialog after the box closed another way", async () => {
    openUnder()
    await open()
    shortcut()
    expect(box()).toBeNull()
    await userEvent.keyboard("{Escape}")
    expect(under()).toBeNull()
  })
})
