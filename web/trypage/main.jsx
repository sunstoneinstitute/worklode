// main.jsx is the page once loader.js has started the worker: it mounts the
// app, answers its requests from the server in the worker (bridge.js), and
// lets the visitor choose who they are.
import { StrictMode } from "react"
import { createRoot } from "react-dom/client"
import { QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory } from "@tanstack/react-router"
import "@/index.css"
import { createQueryClient } from "@/api/query-client"
import { browser, pageSession } from "@/api/session"
import { createAppRouter } from "@/router"
import spaRoutes from "@/routes.json"
import { connect } from "./bridge.js"
import { cockpit } from "./cockpit.js"
import { ask, el, leave } from "./dialog.js"
import { guide } from "./guide.js"
import "./page.css"

const { personas, version, notes, worker: starting, failed } = window.TRYPAGE // loader.js
const $ = (id) => document.getElementById(id)

/**
 * Storage that a sandboxed page may not have; the app keeps drafts in it.
 * Answers whether it is the browser's own, which outlives a reload.
 */
function ensureStorage(name) {
  try {
    window[name].setItem("trypage.probe", "")
    window[name].removeItem("trypage.probe")
    return true
  } catch {
    const store = {}
    const method = (value) => ({ value, enumerable: false })
    Object.defineProperties(store, {
      getItem: method((key) => (Object.hasOwn(store, key) ? store[key] : null)),
      setItem: method((key, value) => void (store[key] = String(value))),
      removeItem: method((key) => void delete store[key]),
      clear: method(() => Object.keys(store).forEach((key) => delete store[key])),
    })
    Object.defineProperty(window, name, { value: store, configurable: true })
    return false
  }
}

// --- the page --------------------------------------------------------------

const ORIGIN = location.origin
const onApp = new RegExp(`^(?:${spaRoutes.map((r) => r.replace(/\$\w+/g, "[^/]+")).join("|")})/?$`)

async function main() {
  const keeps = ensureStorage("localStorage")
  ensureStorage("sessionStorage")
  const worker = await starting
  const newPort = () => {
    const { port1, port2 } = new MessageChannel()
    worker.postMessage({ type: "port", port: port1 }, [port1])
    return port2
  }

  const history = createMemoryHistory({ initialEntries: ["/ideas"] })
  const bridge = connect(Promise.resolve(newPort()), { origin: ORIGIN, path: () => history.location.pathname })
  bridge.install()

  const pages = cockpit({
    host: $("cockpit"),
    origin: ORIGIN,
    bridge,
    newPort,
    go: (path) => history.push(path),
    landed(path) {
      here = path
      history.replace(path)
      return onApp.test(path.split(/[?#]/)[0])
    },
  })

  let here = "/ideas"
  function moved({ location: { pathname, href } }) {
    $("bar-path").value = href
    $("bar-back").disabled = !history.canGoBack()
    if (onApp.test(pathname)) pages.close()
    else if (href !== here || $("cockpit").hidden) void pages.open(href).catch((err) => failed(String(err)))
    here = href
  }
  history.subscribe(moved)

  let root
  function mount() {
    root?.unmount()
    pageSession.reset()
    root = createRoot($("root"))
    const queryClient = createQueryClient()
    root.render(
      <StrictMode>
        <QueryClientProvider client={queryClient}>
          <RouterProvider router={createAppRouter({ history, queryClient })} />
        </QueryClientProvider>
      </StrictMode>,
    )
    $("cockpit").hidden = true
    moved({ location: history.location })
  }

  async function become(username) {
    await bridge.login(username)
    mount()
  }
  // The app sends a visitor whose session ended to the login page, and loads
  // itself again when somebody else is signed in. A reload here would start the
  // server over, so the app is only mounted again.
  browser.assign = () => void become($("bar-who").value)
  browser.reload = mount

  $("bar-who").replaceChildren(...personas.map((p) => new Option(`${p.name}, ${p.role.toLowerCase()}`, p.username)))
  $("bar-who").onchange = (event) => {
    show(false)
    void become(event.target.value)
  }
  $("bar-back").onclick = () => history.back()
  $("bar-go").onsubmit = (event) => {
    event.preventDefault()
    show(false)
    history.push(`/${$("bar-path").value.replace(/^\/+/, "")}`)
  }
  bridge.followLinks({ inside: (path) => history.push(path), outside: leave })

  // The guide opens first, and again from the bar
  function show(open) {
    if (open !== $("guide").hidden) return
    const inBar = $("bar").contains(document.activeElement)
    $("guide").hidden = !open
    // It covers the app, which no key may then reach
    for (const id of ["root", "cockpit"]) $(id).inert = open
    $("bar-guide").setAttribute("aria-expanded", String(open))
    if (open) $("guide").focus({ preventScroll: true })
    else if (!inBar) $("bar-guide").focus()
  }
  async function start({ as, to, idea }) {
    show(false)
    $("bar-who").value = as
    await become(as)
    if (idea) {
      const { ideas } = await (await fetch("/api/v1/ideas")).json()
      const found = ideas.find((i) => i.title === idea)
      to = found ? `/ideas/${found.id}/intake` : "/intake"
    }
    history.push(to)
  }
  const sheet = guide($("guide"), {
    personas,
    version,
    notes,
    keeps,
    start: (what) => void start(what).catch((err) => failed(String(err))),
    close: () => show(false),
  })
  $("bar-guide").onclick = () => show($("guide").hidden)
  document.addEventListener("keydown", (event) => event.key === "Escape" && !event.target.closest?.("dialog") && show(false))

  function startOver() {
    if (!sheet.wouldLose()) return location.reload()
    ask("Start over without your answers?", [el("p", { textContent: "They are lost when the page starts over. Copy them first." })], [
      {
        say: "Back to my answers",
        act() {
          $("load").hidden = true // after a failure it covers the page
          show(true)
          sheet.toCopy()
        },
      },
      { say: "Start over", act: () => location.reload() },
    ])
  }
  $("bar-reset").onclick = $("load-again").onclick = startOver

  mount()
  show(true)
  $("bar").hidden = false
  $("load").hidden = true
  document.documentElement.dataset.trypage = "ready"
}

main().catch((err) => failed(String(err?.message ?? err)))
