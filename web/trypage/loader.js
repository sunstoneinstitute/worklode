// loader.js starts the page. The build inlines it into index.html, so the
// download and its progress begin before the app has arrived.
{
  const { files, layout, intakeProject, personas, version } = window.TRYPAGE
  const $ = (id) => document.getElementById(id)
  const total = Object.values(files).reduce((sum, size) => sum + size, 0)
  const mb = (bytes) => (bytes / 1e6).toFixed(1)
  let loaded = 0
  let stopped = false
  $("load-version").textContent = version

  const step = (text) => void ($("load-step").textContent = text)
  function received(bytes) {
    loaded += bytes
    $("load-bar").value = Math.min(1, loaded / total)
    $("load-bytes").textContent = `${mb(Math.min(loaded, total))} of ${mb(total)} MB`
    if (loaded >= total) step("Compiling the server")
  }
  function failed(why) {
    if (stopped) return
    stopped = true
    $("load").hidden = false
    $("load").dataset.failed = ""
    step("Something stopped working")
    $("load-bytes").textContent = why
    $("load-again").hidden = false
  }

  /** Streams one file into sink, a chunk at a time. */
  async function stream(name, sink) {
    const response = await fetch(name)
    if (!response.ok) throw new Error(`${name}: ${response.status}`)
    const reader = response.body.getReader()
    for (;;) {
      const { value, done } = await reader.read()
      if (done) return
      received(value.length)
      sink(value)
    }
  }

  /** Puts the app's stylesheet or script on the page. */
  function add(tag, attributes, name) {
    return new Promise((resolve, reject) => {
      const el = Object.assign(document.createElement(tag), attributes)
      el.onload = () => resolve(received(files[name]))
      el.onerror = () => reject(new Error(`${name} did not load`))
      document.head.append(el)
    })
  }

  async function startWorker() {
    const code = []
    await stream("worker.js", (chunk) => code.push(chunk))
    // From a blob, because a sandboxed page's origin is not its files' origin
    const worker = new Worker(URL.createObjectURL(new Blob(code, { type: "text/javascript" })))
    const ready = new Promise((resolve, reject) => {
      worker.onerror = (event) => reject(new Error(event.message || "the worker did not start"))
      worker.onmessage = ({ data }) => {
        if (data.type === "ready") resolve()
        else if (data.type === "step") step(data.step)
        else if (data.type === "failed") reject(failed(data.why))
      }
    })
    worker.postMessage({ type: "start", layout, personas, intakeProject, username: personas[0].username })
    const downloads = Object.keys(files)
      .filter((name) => name.endsWith(".bin"))
      .map(async (name) => {
        await stream(name, (chunk) => worker.postMessage({ type: "bytes", name, bytes: chunk.buffer }, [chunk.buffer]))
        worker.postMessage({ type: "eof", name })
      })
    await Promise.all([ready, ...downloads])
    return worker
  }

  window.TRYPAGE.failed = failed
  window.TRYPAGE.worker = startWorker()
  const app = [
    add("link", { rel: "stylesheet", href: "app.css" }, "app.css"),
    add("script", { src: "app.js" }, "app.js"),
  ]
  Promise.all([window.TRYPAGE.worker, ...app]).catch((err) => failed(String(err?.message ?? err)))
}
