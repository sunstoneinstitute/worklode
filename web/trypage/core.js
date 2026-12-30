// core.js runs the real server: lode-server compiled to WebAssembly over a
// PGlite database, both in this thread. The page's Web Worker and the build's
// seeding step (Node) both start it through boot().

/** The page's stand-in for LODE_PUBLIC_URL. Nothing is ever sent there. */
export const ORIGIN = "https://worklode.invalid"

/**
 * @param {object} o
 * @param {import("@electric-sql/pglite").PGlite} o.db
 * @param {WebAssembly.Module} o.server
 * @param {object[]} o.personas
 * @param {(why: string) => void} [o.onExit] the server stopped
 */
export async function boot({ db, server, personas, onExit }) {
  // The Go side calls this once per batch of wire-protocol messages. It is
  // synchronous: PGlite is one Postgres session in this same thread.
  globalThis.trypageDB = { exec: (message) => db.execProtocolRawSync(message) }

  const go = new globalThis.Go()
  const instance = await WebAssembly.instantiate(server, go.importObject)
  go.run(instance).then(
    () => onExit?.("The server stopped."),
    (err) => onExit?.(String(err)),
  )

  /** Starts a server over the database; a second call starts another. */
  async function start({ intakeProject = "", background = true } = {}) {
    const serve = await globalThis.trypageStart(
      JSON.stringify({ origin: ORIGIN, intake_project: intakeProject, personas, background }),
    )
    return client(serve)
  }
  return { start, memory: () => instance.exports.mem.buffer.byteLength }
}

/** A client of one server, holding the cookies of whoever is signed in. */
function client(serve) {
  const jar = new Map()

  /**
   * One request. sink gets head(status, headers), chunk(bytes)..., end().
   * Returns a function that drops the request.
   */
  function request({ method, url, headers = [], body = null }, sink) {
    const target = new URL(url, ORIGIN)
    const sent = [...headers]
    if (target.origin === ORIGIN) {
      // What a browser would add to a same-origin request
      sent.push(["Sec-Fetch-Site", "same-origin"], ["Origin", ORIGIN])
      if (jar.size) sent.push(["Cookie", [...jar].map(([k, v]) => `${k}=${v}`).join("; ")])
    }
    return serve(
      { method, url: target.href, headers: sent, body },
      {
        head(status, answered) {
          for (const [name, value] of answered) if (name.toLowerCase() === "set-cookie") keep(jar, value)
          sink.head(status, answered.filter(([name]) => name.toLowerCase() !== "set-cookie"))
        },
        chunk: sink.chunk,
        end: sink.end,
      },
    )
  }

  /** request(), as a promise of the whole answer. */
  function ask(req) {
    return new Promise((resolve) => {
      const answer = { status: 0, headers: [], body: "" }
      const text = new TextDecoder()
      request(req, {
        head: (status, headers) => Object.assign(answer, { status, headers }),
        chunk: (bytes) => (answer.body += text.decode(bytes, { stream: true })),
        end: () => resolve(answer),
      })
    })
  }

  /** Signs in through the server's own login, answering the login page for the visitor. */
  async function login(username) {
    jar.clear()
    const hop = async (url) => {
      const answer = await ask({ method: "GET", url })
      const next = answer.headers.find(([name]) => name.toLowerCase() === "location")?.[1]
      if (answer.status !== 302 || !next) throw new Error(`login as ${username}: ${answer.status} ${answer.body}`)
      return next
    }
    const authorize = new URL(await hop("/auth/login?next=/ideas"))
    authorize.searchParams.set("login_hint", username)
    await hop(await hop(authorize.href))
  }

  return { request, ask, login }
}

function keep(jar, cookie) {
  const [pair, ...attributes] = cookie.split(";").map((s) => s.trim())
  const eq = pair.indexOf("=")
  const name = pair.slice(0, eq)
  const maxAge = attributes.find((a) => /^max-age=/i.test(a))
  if (maxAge && Number(maxAge.slice(8)) <= 0) jar.delete(name)
  else jar.set(name, pair.slice(eq + 1))
}
