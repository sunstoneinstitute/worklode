// frame.js runs first inside the frame that shows one of the server's own
// (templ) pages. The page's document gives it `connect` (bridge.js) and
// `served`, the path this HTML came from. The frame has no URL of its own, so
// links, forms and reloads are handed to the page (cockpit.js).
const arriving = new Promise((resolve) => {
  addEventListener("message", function first(event) {
    if (event.source !== parent || !event.ports[0]) return
    removeEventListener("message", first)
    resolve(event.ports[0])
  })
})
const bridge = connect(arriving, { origin: served.origin, path: () => served.path })
bridge.install()

const tell = (message) => parent.postMessage({ trypage: message }, "*")
const go = (url) => tell({ go: bridge.serverPath(url) ?? url })

// The server's scripts read `location`; cockpit.js points them here.
globalThis.pageLocation = {
  get pathname() { return new URL(served.path, served.origin).pathname },
  get search() { return new URL(served.path, served.origin).search },
  get hash() { return location.hash },
  get href() { return served.origin + served.path },
  set href(url) { go(url) },
  assign: go,
  replace: go,
  reload: () => tell({ reload: true }),
}

addEventListener("click", (event) => {
  const link = event.target.closest?.("a[href]")
  if (!link || event.defaultPrevented || event.button) return
  const href = link.getAttribute("href")
  if (href.startsWith("#") || bridge.serverPath(href) === null) return
  event.preventDefault()
  go(href)
})

addEventListener("submit", (event) => {
  if (event.defaultPrevented) return
  event.preventDefault()
  const form = event.target
  const button = event.submitter
  tell({
    submit: {
      method: (button?.getAttribute("formmethod") ?? form.getAttribute("method") ?? "get").toUpperCase(),
      action: bridge.serverPath(button?.getAttribute("formaction") || form.getAttribute("action") || served.path),
      multipart: form.enctype === "multipart/form-data",
      entries: [...new FormData(form, button)],
    },
  })
})

addEventListener("load", () => document.getElementById(served.hash)?.scrollIntoView())
