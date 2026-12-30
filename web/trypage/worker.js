// worker.js is the page's Web Worker: it unpacks the three binaries the page
// streams in, starts PGlite and the server (core.js), and then answers
// requests that arrive on message ports (bridge.js).
import { PGlite } from "@electric-sql/pglite"
import { boot } from "./core.js"

// PGlite asks for its vector extension by URL. It is already here.
const VECTOR_URL = "https://page.invalid/vector.tar"
const parts = {}
let extension
self.fetch = async (url) => {
  if (String(url) !== VECTOR_URL) throw new TypeError(`this worker has no network: ${url}`)
  // The header tells PGlite the archive is unpacked already
  return new Response(extension, { headers: { "Content-Encoding": "gzip" } })
}
const vector = { name: "vector", setup: async (_pg, emscriptenOpts) => ({ emscriptenOpts, bundlePath: new URL(VECTOR_URL) }) }

/** A stream of what the page posts for one file, inflated. */
function incoming(name) {
  const stream = new ReadableStream({ start: (controller) => (parts[name] = controller) })
  return new Response(stream.pipeThrough(new DecompressionStream("deflate-raw")), {
    headers: { "Content-Type": "application/wasm" },
  })
}
const server = WebAssembly.compileStreaming(incoming("server.bin"))
const postgres = WebAssembly.compileStreaming(incoming("postgres.bin"))
let database = incoming("database.bin").arrayBuffer()
for (const p of [server, postgres, database]) p.catch(() => {}) // reported by start()

let client

async function start({ layout, personas, intakeProject, username }) {
  let data = await database
  const [fsBundle, vectorTar, dataDir] = layout.map(([from, size]) => new Blob([new Uint8Array(data, from, size)]))
  data = database = null // 40 MB that the Blobs hold a copy of
  extension = vectorTar
  progress("Starting the database")
  const db = await PGlite.create({
    pgliteWasmModule: await postgres,
    // initdb never runs: the data directory is loaded. An empty module keeps
    // PGlite from asking the network for it.
    initdbWasmModule: new WebAssembly.Module(new Uint8Array([0, 0x61, 0x73, 0x6d, 1, 0, 0, 0])),
    fsBundle,
    loadDataDir: dataDir,
    extensions: { vector },
  })
  extension = null
  progress("Starting the server")
  const app = await boot({ db, server: await server, personas, onExit: fail })
  client = await app.start({ intakeProject })
  await client.login(username)
  postMessage({ type: "ready", goMemory: app.memory() })
}

const progress = (step) => postMessage({ type: "step", step })
const fail = (why) => postMessage({ type: "failed", why: String(why?.message ?? why) })

/** Answers bridge.js's messages on one port. */
function answer(port) {
  const open = new Map()
  port.onmessage = async ({ data }) => {
    const { id } = data
    if (data.type === "cancel") {
      open.get(id)?.()
      open.delete(id)
      return
    }
    if (data.type === "login") {
      const why = await client.login(data.username).then(() => null, String)
      port.postMessage({ id, end: true, why })
      return
    }
    open.set(id, () => {})
    const cancel = client.request(data, {
      head: (status, headers) => port.postMessage({ id, status, headers }),
      chunk: (bytes) => port.postMessage({ id, bytes }, [bytes.buffer]),
      end: () => {
        open.delete(id)
        port.postMessage({ id, end: true })
      },
    })
    if (open.has(id)) open.set(id, cancel)
  }
}

self.onmessage = ({ data }) => {
  switch (data.type) {
    case "bytes":
      return parts[data.name].enqueue(new Uint8Array(data.bytes))
    case "eof":
      return parts[data.name].close()
    case "start":
      return void start(data).catch(fail)
    case "port":
      return answer(data.port)
  }
}
