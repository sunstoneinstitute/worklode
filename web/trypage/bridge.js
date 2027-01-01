// bridge.js puts a window's fetch, EventSource and XMLHttpRequest over a
// message port to the worker, where the server is. The page and the frame
// that shows the server's own pages both use it. It imports nothing: the
// build also inlines its text into that frame.

/**
 * @param {Promise<MessagePort>} arriving
 * @param {{origin: string, path: () => string}} at what a relative URL is relative to
 */
export function connect(arriving, at) {
  let last = 0
  const waiting = new Map()
  const port = arriving.then((p) => {
    p.onmessage = ({ data }) => waiting.get(data.id)?.(data)
    return p
  })

  function send(message, onAnswer, transfer = []) {
    const id = ++last
    waiting.set(id, (data) => {
      if (data.end) waiting.delete(id)
      onAnswer(data)
    })
    void port.then((p) => p.postMessage({ ...message, id }, transfer))
    return () => {
      waiting.delete(id)
      void port.then((p) => p.postMessage({ type: "cancel", id }))
    }
  }

  /** The server path a URL means, or null when it is not this server's. */
  function serverPath(url) {
    const u = new URL(url, at.origin + at.path())
    if (!/^https?:$/.test(u.protocol)) return null
    return u.origin === at.origin || u.origin === location.origin ? u.pathname + u.search : null
  }

  /** One request and its answer, without following redirects. */
  function once(method, path, headers, body, signal) {
    return new Promise((resolve, reject) => {
      if (signal?.aborted) return reject(signal.reason)
      let controller
      const stream = new ReadableStream({ start: (c) => (controller = c), cancel: () => drop() })
      const drop = send({ type: "request", method, url: path, headers, body }, (data) => {
        if (data.status) {
          const init = { status: data.status, headers: data.headers }
          resolve(new Response([204, 205, 304].includes(data.status) ? null : stream, init))
        }
        if (data.bytes) controller.enqueue(data.bytes)
        if (data.end) {
          signal?.removeEventListener("abort", abort)
          controller.close()
        }
      })
      const abort = () => {
        drop()
        controller.error(signal.reason)
        reject(signal.reason)
      }
      signal?.addEventListener("abort", abort, { once: true })
    })
  }

  const network = globalThis.fetch.bind(globalThis)

  /** fetch(), answered by the server in this page. */
  async function pageFetch(input, init) {
    const fromRequest = input instanceof Request
    let path = serverPath(fromRequest ? input.url : input)
    if (path === null) return network(input, init)
    // A relative URL has no base in a srcdoc frame, so Request gets a full one
    const request = fromRequest && !init ? input : new Request(fromRequest ? input : at.origin + path, init)
    let { method } = request
    let headers = [...request.headers]
    let body = method === "GET" || method === "HEAD" ? null : new Uint8Array(await request.arrayBuffer())
    for (let hops = 0; ; hops++) {
      const answer = await once(method, path, headers, body, request.signal)
      const next = answer.headers.get("Location")
      const follow = [301, 302, 303, 307, 308].includes(answer.status) && next && request.redirect === "follow"
      const nextPath = follow && hops < 10 ? serverPath(new URL(next, at.origin + path).href) : null
      if (nextPath === null) {
        Object.defineProperty(answer, "url", { value: at.origin + path })
        Object.defineProperty(answer, "redirected", { value: hops > 0 })
        return answer
      }
      path = nextPath
      if (answer.status < 307 && method !== "HEAD") [method, headers, body] = ["GET", [], null]
    }
  }

  /** EventSource over pageFetch, with the browser's reconnect and Last-Event-ID. */
  class PageEventSource extends EventTarget {
    static CONNECTING = 0
    static OPEN = 1
    static CLOSED = 2
    readyState = 0
    onopen = null
    onmessage = null
    onerror = null
    #abort = new AbortController()
    #lastId = ""

    constructor(url) {
      super()
      this.url = String(url)
      void this.#follow()
    }

    close() {
      this.readyState = 2
      this.#abort.abort()
    }

    #emit(event) {
      this[`on${event.type}`]?.(event)
      this.dispatchEvent(event)
    }

    async #follow() {
      while (this.readyState !== 2) {
        try {
          const headers = { Accept: "text/event-stream", ...(this.#lastId && { "Last-Event-ID": this.#lastId }) }
          const answer = await pageFetch(this.url, { headers, signal: this.#abort.signal })
          if (!answer.ok) this.readyState = 2
          else await this.#read(answer.body)
        } catch {
          // Dropped: reconnect below, unless close() did it
        }
        if (this.readyState === 2 && this.#abort.signal.aborted) return
        this.#emit(new Event("error"))
        if (this.readyState === 2) return
        this.readyState = 0
        await new Promise((resolve) => setTimeout(resolve, 2000))
      }
    }

    async #read(body) {
      this.readyState = 1
      this.#emit(new Event("open"))
      const reader = body.pipeThrough(new TextDecoderStream()).getReader()
      let buffer = ""
      for (;;) {
        const { value, done } = await reader.read()
        if (done) return
        buffer += value
        const frames = buffer.split(/\r?\n\r?\n/)
        buffer = frames.pop()
        for (const frame of frames) this.#dispatch(frame)
      }
    }

    #dispatch(frame) {
      let type = "message"
      const data = []
      for (const line of frame.split(/\r?\n/)) {
        const [, field, value] = /^([^:]*):? ?(.*)$/.exec(line)
        if (field === "event") type = value
        else if (field === "data") data.push(value)
        else if (field === "id") this.#lastId = value
      }
      if (data.length) this.#emit(new MessageEvent(type, { data: data.join("\n"), lastEventId: this.#lastId }))
    }
  }

  /** The part of XMLHttpRequest that htmx uses. */
  class PageXHR extends EventTarget {
    upload = new EventTarget()
    status = 0
    statusText = ""
    responseText = ""
    response = ""
    responseURL = ""
    readyState = 0
    timeout = 0
    withCredentials = false
    #headers = []
    #answered = new Headers()
    #abort = new AbortController()

    open(method, url) {
      Object.assign(this, { method, url, readyState: 1 })
    }
    overrideMimeType() {}
    setRequestHeader(name, value) {
      this.#headers.push([name, value])
    }
    getResponseHeader(name) {
      return this.#answered.get(name)
    }
    getAllResponseHeaders() {
      return [...this.#answered].map(([k, v]) => `${k}: ${v}\r\n`).join("")
    }
    abort() {
      this.#abort.abort()
    }
    #emit(type) {
      const event = new ProgressEvent(type)
      this[`on${type}`]?.(event)
      this.dispatchEvent(event)
    }
    async send(body = null) {
      this.#emit("loadstart")
      try {
        const init = { method: this.method, headers: this.#headers, signal: this.#abort.signal }
        if (body !== null && !/^(GET|HEAD)$/i.test(this.method)) init.body = body
        const answer = await pageFetch(this.url, init)
        this.responseText = this.response = await answer.text()
        this.#answered = answer.headers
        Object.assign(this, { status: answer.status, responseURL: answer.url, readyState: 4 })
        this.onreadystatechange?.()
        this.#emit("load")
      } catch {
        this.#emit(this.#abort.signal.aborted ? "abort" : "error")
      }
      this.#emit("loadend")
    }
  }

  /** A sandbox without allow-forms drops a form before its submit event; the app needs that event. */
  function ensureForms() {
    const probe = document.createElement("form")
    let fires = false
    probe.onsubmit = (event) => {
      event.preventDefault()
      fires = true
    }
    document.documentElement.append(probe)
    probe.requestSubmit()
    probe.remove()
    if (fires) return
    const submit = (form, submitter = null) => {
      if (!form.noValidate && !submitter?.formNoValidate && !form.reportValidity()) return
      form.dispatchEvent(new SubmitEvent("submit", { bubbles: true, cancelable: true, submitter }))
    }
    HTMLFormElement.prototype.requestSubmit = function (submitter) {
      submit(this, submitter)
    }
    addEventListener("click", (event) => {
      const button = event.target.closest?.("button, input")
      if (event.defaultPrevented || !button?.form || button.disabled || !["submit", "image"].includes(button.type)) return
      event.preventDefault()
      submit(button.form, button)
    })
    // Enter presses a form's submit button by itself; a form without one is submitted here
    addEventListener("keydown", (event) => {
      const { form } = event.target
      if (event.key !== "Enter" || event.isComposing || event.defaultPrevented || event.target.tagName !== "INPUT" || !form) return
      if (![...form.elements].some((el) => el.type === "submit" || el.type === "image")) submit(form)
    })
  }

  /**
   * Follows every link of this window, so that none loads another document
   * in its place and loses what was done here: inside(path) opens a path of
   * this server, outside(url) anything else.
   */
  function followLinks({ inside, outside }) {
    const follow = (url) => {
      const path = serverPath(url)
      if (path === null) outside(new URL(url, at.origin + at.path()).href)
      else inside(path + new URL(url, at.origin).hash)
    }
    const linkOf = (event) => {
      const link = event.target.closest?.("a, area")
      const href = link?.getAttribute("href") ?? link?.getAttribute("xlink:href") // a diagram's links
      if (!href || href.startsWith("#") || link.isContentEditable || !URL.canParse(href, at.origin + at.path())) return null
      return href
    }
    // A link elsewhere is caught before anything can stop its click
    addEventListener(
      "click",
      (event) => {
        const href = linkOf(event)
        if (!href || serverPath(href) !== null) return
        event.preventDefault()
        follow(href)
      },
      true,
    )
    // The app follows its own links; the rest come here
    addEventListener("click", (event) => {
      const href = event.defaultPrevented ? null : linkOf(event)
      if (!href) return
      event.preventDefault()
      follow(href)
    })
    globalThis.open = (url) => {
      if (url) follow(url)
      return null
    }
  }

  return {
    fetch: pageFetch,
    serverPath,
    followLinks,
    login: (username) =>
      new Promise((resolve, reject) =>
        send({ type: "login", username }, ({ why }) => (why ? reject(new Error(why)) : resolve())),
      ),
    install() {
      globalThis.fetch = pageFetch
      globalThis.EventSource = PageEventSource
      globalThis.XMLHttpRequest = PageXHR
      ensureForms()
    },
  }
}
