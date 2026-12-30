// cockpit.js shows the server's own (templ) pages. The app covers only some
// paths; for the rest the browser would load a new document, and a claude.ai
// page has only one. So each is fetched from the server in the page and put,
// with its stylesheets, scripts and pictures inlined, in a frame.
import { leave } from "./dialog.js"
import bridgeText from "./bridge.js?raw"
import frameText from "./frame.js?raw"

/**
 * @param {object} o
 * @param {HTMLElement} o.host where the frame goes
 * @param {string} o.origin
 * @param {ReturnType<import("./bridge.js").connect>} o.bridge
 * @param {() => MessagePort} o.newPort a new port to the worker
 * @param {(path: string) => void} o.go open a path, as a followed link does
 * @param {(path: string) => void} o.landed a redirect ended somewhere else
 */
export function cockpit({ host, origin, bridge, newPort, go, landed }) {
  let current = 0
  let frame = null
  let shown = "/"
  const assets = new Map()

  async function asset(path) {
    if (!assets.has(path)) assets.set(path, bridge.fetch(path).then((r) => (r.ok ? r.blob() : null)))
    return assets.get(path)
  }
  async function dataURL(path) {
    const blob = await asset(path)
    if (!blob) return ""
    return new Promise((resolve) => {
      const reader = new FileReader()
      reader.onload = () => resolve(reader.result)
      reader.readAsDataURL(blob)
    })
  }
  async function text(path) {
    return (await asset(path))?.text() ?? ""
  }

  /** The server's HTML as one self-contained document. */
  async function inline(html, path, hash) {
    const doc = new DOMParser().parseFromString(html, "text/html")
    const local = (el, name) => bridge.serverPath(new URL(el.getAttribute(name), origin + path).href)
    for (const link of doc.querySelectorAll('link[rel="stylesheet"]')) {
      const href = local(link, "href")
      const style = doc.createElement("style")
      let css = href ? await text(href) : ""
      for (const [whole, url] of [...css.matchAll(/url\("?(\/[^")]+)"?\)/g)]) {
        css = css.replaceAll(whole, `url("${await dataURL(url)}")`)
      }
      style.textContent = css
      link.replaceWith(style)
    }
    for (const el of doc.querySelectorAll("link[rel~=icon], link[rel=preload], meta[http-equiv]")) el.remove()
    for (const img of doc.querySelectorAll("img[src]")) {
      const src = local(img, "src")
      if (src) img.src = await dataURL(src)
    }
    for (const old of doc.querySelectorAll("script[src]")) {
      const src = local(old, "src")
      const script = doc.createElement("script")
      // A frame's location cannot be set or read as the server's path
      const code = (src ? await text(src) : "").replace(/(?<![\w$.])(?:window\.|document\.)?location\.(?=(pathname|search|href|assign|replace|reload)\b)/g, "pageLocation.")
      script.textContent = code.replaceAll("</script", "<\\/script")
      // They are all deferred: run them after the document, in order
      old.remove()
      doc.body.append(script)
    }
    const first = doc.createElement("script")
    const served = JSON.stringify({ origin, path, hash }).replaceAll("<", "\\u003c")
    first.textContent = `{const served=${served};${bridgeText.replace("export function connect", "function connect")}\n${frameText}}`
    doc.head.prepend(first)
    return `<!doctype html>${doc.documentElement.outerHTML}`
  }

  function show(html, turn) {
    if (turn !== current) return
    const next = document.createElement("iframe")
    next.title = "Page served by the Worklode server"
    next.srcdoc = html
    next.addEventListener("load", () => next.contentWindow.postMessage({}, "*", [newPort()]), { once: true })
    host.replaceChildren(next)
    host.hidden = false
    frame = next
  }

  function note(message) {
    const p = document.createElement("p")
    p.className = "cockpit-note"
    p.textContent = message
    host.replaceChildren(p)
    host.hidden = false
    frame = null
  }

  /** Shows what the server answers for path; init makes it a form's request. */
  async function open(target, init) {
    const [path, hash = ""] = target.split("#")
    const turn = ++current
    const answer = await bridge.fetch(path, init)
    if (turn !== current) return
    const at = bridge.serverPath(answer.url)
    if ((init ? answer.redirected : at !== path) && landed(hash ? `${at}#${hash}` : at)) return
    shown = at
    const type = answer.headers.get("Content-Type") ?? ""
    if (type.startsWith("text/html")) return show(await inline(await answer.text(), at, hash), turn)
    if (type.startsWith("text/plain") || type.startsWith("application/json")) return note(await answer.text())
    note("This address is a file, which this page cannot open.")
  }

  addEventListener("message", ({ source, data }) => {
    if (!frame || source !== frame.contentWindow || !data?.trypage) return
    const { go: target, outside, reload, submit } = data.trypage
    if (outside) return leave(outside)
    if (target) return go(target)
    if (reload) return void open(shown)
    if (!submit) return
    const { method, action, multipart, entries } = submit
    const params = () => new URLSearchParams(entries.map(([k, v]) => [k, typeof v === "string" ? v : v.name]))
    if (method === "GET") return go(`${action.split("?")[0]}?${params()}`)
    let body = params()
    if (multipart) {
      body = new FormData()
      for (const [name, value] of entries) body.append(name, value)
    }
    void open(action, { method, body })
  })

  return {
    open,
    close() {
      current++
      frame = null
      host.hidden = true
      host.replaceChildren()
    },
  }
}
