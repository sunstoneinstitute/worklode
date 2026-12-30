import { spawn } from "node:child_process"
import { mkdtempSync, readFileSync, readdirSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import path from "node:path"
import { endWithUs } from "./build.mjs"

// One Chromium with one page, driven over the DevTools protocol's own pipe.
// Playwright's API waits for every event in turn; here a batch of input goes
// out at once, and the page is asked for the next one when it has taken it.

const CODES = { Enter: 13, Tab: 9, Backspace: 8, Delete: 46, Escape: 27, Control: 17, ArrowUp: 38, ArrowDown: 40, ArrowLeft: 37, ArrowRight: 39, Home: 36, End: 35, " ": 32 }
const TEXT = { Enter: "\r", Tab: "\t" }

function keyEvents(key, mods = 0) {
  const single = key.length === 1
  const letter = /^[a-z0-9]$/i.test(key)
  const code = CODES[key] ?? (letter ? key.toUpperCase().charCodeAt(0) : 0)
  const text = mods & 7 ? undefined : (TEXT[key] ?? (single ? key : undefined))
  const base = {
    key,
    code: single ? (letter ? (/\d/.test(key) ? `Digit${key}` : `Key${key.toUpperCase()}`) : key === " " ? "Space" : "") : key,
    windowsVirtualKeyCode: code,
    modifiers: mods,
  }
  return [
    ["Input.dispatchKeyEvent", { ...base, type: text ? "keyDown" : "rawKeyDown", text, unmodifiedText: text }],
    ["Input.dispatchKeyEvent", { ...base, type: "keyUp" }],
  ]
}

const mouse = (type, [x, y], more = {}) => ["Input.dispatchMouseEvent", { type, x, y, button: "left", ...more }]

export async function connect(executable, url) {
  const profile = mkdtempSync(path.join(tmpdir(), "body-sim-chrome-"))
  const child = spawn(
    executable,
    [
      "--headless", "--no-sandbox", "--remote-debugging-pipe", `--user-data-dir=${profile}`, "--window-size=1300,900", "--disable-gpu", "--no-first-run",
      "--disable-background-networking", "--disable-extensions", "--disable-component-update", "--disable-sync", "--mute-audio", "--hide-scrollbars",
      "--disable-features=Translate,PaintHolding", "--disable-renderer-backgrounding", "--no-proxy-server", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1", "about:blank",
    ],
    { stdio: ["ignore", "ignore", "ignore", "pipe", "pipe"] },
  )
  endWithUs(child)
  const exited = new Promise((resolve) => child.once("exit", resolve))
  const pending = new Map()
  let id = 0
  let session
  let intercepted
  let rest = ""
  child.stdio[4].setEncoding("utf8")
  child.stdio[4].on("data", (chunk) => {
    const messages = (rest + chunk).split("\0")
    rest = messages.pop()
    for (const raw of messages) {
      const message = JSON.parse(raw)
      if (message.id) {
        const wait = pending.get(message.id)
        pending.delete(message.id)
        if (message.error) wait.reject(new Error(`${wait.method}: ${message.error.message}`))
        else wait.resolve(message.result)
      } else if (message.method === "Input.dragIntercepted") {
        // One that comes when nobody waits any more must be ended, or the page takes no input after it
        if (intercepted) intercepted(message.params.data)
        else void send("Input.dispatchDragEvent", { type: "dragCancel", x: 0, y: 0, data: message.params.data }).catch(() => {})
      }
    }
  })
  function send(method, params = {}, sessionId = session) {
    return new Promise((resolve, reject) => {
      pending.set(++id, { resolve, reject, method })
      child.stdio[3].write(`${JSON.stringify({ id, method, params, sessionId })}\0`)
    })
  }
  const all = (calls) => Promise.all(calls.map(([method, params]) => send(method, params)))

  async function evaluate(expression) {
    const { result, exceptionDetails } = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true, userGesture: true })
    if (exceptionDetails) throw new Error(exceptionDetails.exception?.description ?? exceptionDetails.text)
    return result.value
  }

  async function drag([x1, y1, x2, y2], native) {
    const data = native ? new Promise((resolve) => (intercepted = resolve)) : null
    await all([
      mouse("mouseMoved", [x1, y1], { button: "none" }),
      mouse("mousePressed", [x1, y1], { clickCount: 1 }),
      mouse("mouseMoved", [x1 + 6, y1 + 6], { buttons: 1 }),
      mouse("mouseMoved", [x2, y2], { buttons: 1 }),
    ])
    const dragged = data && (await Promise.race([data, new Promise((resolve) => setTimeout(resolve, 400))]))
    intercepted = undefined
    if (dragged) for (const type of ["dragEnter", "dragOver", "drop"]) await send("Input.dispatchDragEvent", { type, x: x2, y: y2, data: dragged })
    await all([mouse("mouseReleased", [x2, y2], { clickCount: 1 })])
  }

  async function perform(input) {
    let calls = []
    for (const step of input) {
      if (step.key) calls.push(...keyEvents(step.key, step.mods))
      else if (step.type) for (const [i, ch] of [...step.type].entries()) {
        // React stops at 50 updates in a row, which no hands reach: let the page breathe
        if (i && i % 20 === 0) {
          await all(calls)
          await send("Runtime.evaluate", { expression: "new Promise((r) => setTimeout(r))", awaitPromise: true })
          calls = []
        }
        calls.push(...(ch.length > 1 ? [["Input.insertText", { text: ch }]] : keyEvents(ch))) // no key types an emoji
      }
      else if (step.click) {
        const count = step.count ?? 1
        for (let i = 1; i <= count; i++) calls.push(mouse("mousePressed", step.click, { clickCount: i, modifiers: step.mods }), mouse("mouseReleased", step.click, { clickCount: i, modifiers: step.mods }))
      } else if (step.move) calls.push(mouse("mouseMoved", step.move, { button: "none" }))
      else if (step.compose) {
        for (const text of step.compose) calls.push(["Input.imeSetComposition", { text, selectionStart: text.length, selectionEnd: text.length }])
        calls.push(["Input.insertText", { text: step.compose.at(-1) }])
      } else if (step.drag) {
        await all(calls)
        calls = []
        await drag(step.drag, step.native)
      }
    }
    await all(calls)
  }

  let opened = 0
  async function open() {
    const query = `?${++opened}`
    await send("Page.navigate", { url: url + query })
    for (let i = 0; !(await evaluate(`location.search === "${query}" && !!window.sim?.ready`).catch(() => false)); i++) {
      if (i > 400) throw new Error("the page did not start")
      await new Promise((resolve) => setTimeout(resolve, 50))
    }
  }

  const { targetInfos } = await send("Target.getTargets", {}, undefined)
  const { targetId } = targetInfos.find((t) => t.type === "page")
  session = (await send("Target.attachToTarget", { targetId, flatten: true }, undefined)).sessionId
  await all([["Page.enable"], ["Emulation.setFocusEmulationEnabled", { enabled: true }], ["Input.setInterceptDrags", { enabled: true }]])
  await open()

  return {
    evaluate,
    perform,
    /** CPU seconds Chromium has used */
    cpu() {
      const stats = new Map()
      for (const pid of readdirSync("/proc").filter((d) => /^\d+$/.test(d))) {
        try {
          const f = readFileSync(`/proc/${pid}/stat`, "utf8").split(") ").at(-1).split(" ")
          stats.set(Number(pid), { parent: Number(f[1]), ticks: Number(f[11]) + Number(f[12]) })
        } catch { /* gone */ }
      }
      const mine = (pid) => pid === child.pid || (stats.has(pid) && mine(stats.get(pid).parent))
      return [...stats].reduce((sum, [pid, s]) => sum + (mine(pid) ? s.ticks : 0), 0) / 100
    },
    reload: open,
    async drive(specs, settings) {
      let timer
      const late = new Promise((_, reject) => (timer = setInterval(() => Date.now() - alive > 20_000 && reject(new Error("no answer for 20 s")), 2000)))
      let alive = Date.now()
      try {
        let reply = await Promise.race([evaluate(`sim.begin(${JSON.stringify(specs)}, ${JSON.stringify(settings)})`), late])
        while (reply.input) {
          alive = Date.now()
          await Promise.race([perform(reply.input), late])
          reply = await Promise.race([evaluate("sim.next()"), late])
        }
        return reply
      } catch (e) {
        const results = await Promise.race([evaluate("sim.results()"), new Promise((resolve) => setTimeout(resolve, 1000, []))]).catch(() => [])
        return { results: results ?? [], broken: e.message.split("\n")[0] }
      } finally {
        clearInterval(timer)
      }
    },
    async close() {
      child.kill()
      await exited
      rmSync(profile, { recursive: true, force: true, maxRetries: 3 })
    },
  }
}
