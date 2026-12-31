#!/usr/bin/env node
// check.mjs tries a built page in headless Chrome, under the rules of the
// host it is for: a sandboxed frame, a strict content security policy, and
// nothing but a static file server behind it.
//
//   node web/trypage/check.mjs <folder> [--port 22080] [--opaque] [--phone] [--unsafe-eval] [--shots <folder>] [--serve]
//
// --opaque leaves allow-same-origin out of the sandbox; --serve only serves.
// Playwright comes from the global npm folder (npm install -g playwright).
import { execFileSync } from "node:child_process"
import fs from "node:fs"
import http from "node:http"
import { createRequire } from "node:module"
import path from "node:path"
import { parseArgs } from "node:util"

const { values: flags, positionals } = parseArgs({
  allowPositionals: true,
  options: {
    port: { type: "string", default: "22080" },
    opaque: { type: "boolean" },
    "unsafe-eval": { type: "boolean" },
    phone: { type: "boolean" },
    shots: { type: "string" },
    serve: { type: "boolean" },
  },
})
const root = path.resolve(positionals[0])
const cdn = "https://cdn.jsdelivr.net/npm/ https://unpkg.com https://cdnjs.cloudflare.com"
const policy = [
  "default-src 'none'",
  `script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval' ${flags["unsafe-eval"] ? "'unsafe-eval' " : ""}blob: ${cdn}`,
  `style-src 'self' 'unsafe-inline' ${cdn}`,
  "img-src 'self' data: blob:",
  "font-src 'self' data:",
  "connect-src 'self' blob: data:",
  "worker-src 'self' blob:",
  "base-uri 'none'",
  "form-action 'none'",
].join("; ")
const types = { ".html": "text/html; charset=utf-8", ".js": "text/javascript", ".css": "text/css", ".bin": "application/octet-stream" }
const sandbox = `allow-scripts${flags.opaque ? "" : " allow-same-origin"}`
let served = 0
const server = http.createServer((req, res) => {
  const { pathname } = new URL(req.url, "http://x")
  if (pathname === "/host") {
    res.setHeader("Content-Type", types[".html"])
    return res.end(`<!doctype html><meta name="viewport" content="width=device-width"><style>body{margin:0}iframe{border:0;width:100vw;height:100dvh;display:block}</style><iframe sandbox="${sandbox}" src="/page/index.html"></iframe>`)
  }
  if (pathname === "/favicon.ico") return res.writeHead(204).end()
  const file = path.join(root, pathname.replace(/^\/page\//, ""))
  if (!pathname.startsWith("/page/") || !file.startsWith(root) || !fs.existsSync(file)) return res.writeHead(404).end()
  res.setHeader("Content-Type", types[path.extname(file)] ?? "application/octet-stream")
  res.setHeader("Content-Security-Policy", policy)
  // An opaque origin may read a file only when the host allows any origin to
  if (flags.opaque) res.setHeader("Access-Control-Allow-Origin", "*")
  served += fs.statSync(file).size
  fs.createReadStream(file).pipe(res)
})
await new Promise((resolve) => server.listen(Number(flags.port), "127.0.0.1", resolve))
const url = `http://127.0.0.1:${flags.port}/host`
if (flags.serve) {
  console.log(url)
  await new Promise(() => {})
}

const globalModules = execFileSync("npm", ["root", "-g"], { encoding: "utf8" }).trim()
const { chromium, devices } = createRequire(path.join(globalModules, "x.js"))("playwright")
const args = ["--enable-precise-memory-info"]
// Phone emulation gives a frame in a process of its own the wrong width
if (flags.phone) args.push("--disable-features=IsolateSandboxedIframes")
const browser = await chromium.launch({ channel: "chrome", args })
const context = await browser.newContext(flags.phone ? devices["Pixel 7"] : { viewport: { width: 1280, height: 800 } })
const tab = await context.newPage()
const complaints = []
tab.on("console", (m) => ["error", "warning"].includes(m.type()) && complaints.push(`${m.type()}: ${m.text()}`))
tab.on("pageerror", (e) => complaints.push(`uncaught: ${e}`))
const outside = []
tab.on("request", (r) => /^https?:/.test(r.url()) && !r.url().startsWith(`http://127.0.0.1:${flags.port}/`) && outside.push(r.url()))

let failure
const step = async (what, act) => {
  const started = performance.now()
  await act()
  console.log(`${(performance.now() - started).toFixed(0).padStart(6)} ms  ${what}`)
}
// A click on an act that only just appeared does not count: it could be the second half of a double click
const press = async (button) => {
  await button.waitFor()
  await tab.waitForTimeout(700)
  await button.click()
}
const shot = async (name) => flags.shots && tab.screenshot({ path: path.join(flags.shots, `${name}.png`) })
if (flags.shots) fs.mkdirSync(flags.shots, { recursive: true })
const page = tab.frameLocator("iframe").first()
// The address field is hidden on a phone, so its form is submitted by script
const open = (path) => () =>
  page.locator("#bar-path").evaluate((input, value) => {
    input.value = value
    input.form.dispatchEvent(new Event("submit", { cancelable: true }))
  }, path)
const ready = async () => {
  await page.locator("html[data-trypage=ready]").waitFor({ timeout: 120_000 })
  await page.getByRole("heading", { name: "The seven stages" }).waitFor()
}
const title = `Why is bread dearer in the north? ${Date.now() % 1000}`
try {
  await step("page opens and the server answers", async () => {
    await tab.goto(url)
    await page.locator("#load-bar").waitFor()
    await shot("0-loading")
    await ready()
  })
  await shot("0-guide")
  await step("no key reaches the app behind the guide", async () => {
    for (const key of [...Array(40).fill("Tab"), ...Array(80).fill("Shift+Tab")]) {
      await tab.keyboard.press(key)
      const reached = await page.locator("html").evaluate(() => document.activeElement.closest("#root, #cockpit") && document.activeElement.outerHTML)
      if (reached) throw new Error(`${key} reached ${reached.slice(0, 200)}`)
    }
    await page.locator("#guide").press("Escape")
    await page.locator("#bar-guide:focus").waitFor()
    await page.locator("#bar-guide").press("Enter")
  })
  // Only a page built with --notes asks something
  const answer = page.locator("#guide textarea").first()
  if (await answer.count()) await step("an answer is kept, or the visitor is told it is not", async () => {
    await answer.fill("Sofia")
    if (flags.opaque) {
      await page.getByText("Copy your answers before you reload or start over.").waitFor()
      if (flags.phone) return // it has no Start over
      await page.getByRole("button", { name: "Start over" }).click()
      await shot("0-start-over")
      await page.getByRole("dialog").getByRole("button", { name: "Back to my answers" }).click()
    } else {
      await page.getByText("Your answers stay in this browser until you copy them.").waitFor()
      await tab.reload()
      await ready()
    }
    if ((await answer.inputValue()) !== "Sofia") throw new Error("the answer is gone")
  })
  await step("the analysis has an impact question to explain", async () => {
    await page.getByRole("button", { name: "Explain what the new dataset means for the analysis" }).click()
    await page.getByLabel("What does the change mean here?").fill("Two of 400 sensors are gone. No figure changes.")
    await shot("0-impact")
    await press(page.getByRole("button", { name: "Save the explanation" }))
    await page.getByText("What it means here").waitFor()
  })
  await page.locator("#bar-guide").click()
  await step("the guide opens a step as the right person", async () => {
    await page.getByRole("button", { name: "Approve the clinics idea as Editor" }).click()
    await page.getByRole("button", { name: "Approve this version" }).waitFor()
  })
  await step("the editor sends the idea back, and then has it revised", async () => {
    const decision = page.getByRole("form", { name: "Editor decision" })
    await decision.getByLabel("Note").fill("Too wide.")
    await press(decision.getByRole("button", { name: "Send it back" }))
    await page.getByText("The Editor sent this back. An Editor says what happens next.").waitFor()
    await shot("0-sent-back")
    await page.getByText("Have it revised").click()
    await press(page.getByRole("button", { name: "Start another round of Selection" }))
    await page.getByText(/adds the litmus test result/).first().waitFor()
  })
  await page.locator("#bar-who").selectOption({ label: "Nora Lind, journalist" })
  await open("/ideas")()
  await shot("1-ideas")
  const list = page.locator("table")
  await page.getByRole("button", { name: "New idea" }).or(page.getByRole("link", { name: "New idea" })).first().click()
  await page.getByLabel("Title").fill(title)
  await page.getByLabel("Idea", { exact: true }).fill("Shop prices are published every week.")
  await shot("2-new-idea")
  await step("the journalist saves an idea", async () => {
    await page.getByRole("button", { name: "Submit" }).click()
    await list.getByText(title).waitFor()
  })
  const row = list.locator("tr", { hasText: title })
  const confirm = () => press(page.getByRole("dialog").or(page.getByRole("alertdialog")).getByRole("button", { name: /share|confirm|yes/i }))
  await step("the journalist shares it", async () => {
    await row.hover()
    await row.getByRole("button", { name: "Share idea" }).click()
    await shot("3-share")
    await confirm()
    await row.getByText("Intake").waitFor()
  })
  await step("the visitor becomes the editor", async () => {
    await page.locator("#bar-who").selectOption({ label: "Emil Hart, editor" })
    await page.getByText("EH", { exact: true }).waitFor()
    await list.getByText(title).waitFor()
  })
  await step("the editor opens it", async () => {
    await row.getByRole("link", { name: title }).click()
    await page.getByRole("heading", { name: title }).waitFor()
  })
  await shot("4-editor")
  const frame = page.frameLocator("#cockpit iframe")
  await step("one of the server's own pages opens", async () => {
    await open("/auth/callback?error=access_denied")()
    await frame.getByText("You are not signed in").waitFor()
  })
  await shot("5-cockpit")
  await step("a project page opens", async () => {
    await open("/projects/heat")()
    await page.getByText("Project Summary", { exact: true }).waitFor()
  })
  await shot("6-project")
  const { processInfo } = await (await browser.newBrowserCDPSession()).send("SystemInfo.getProcessInfo")
  for (const { id } of processInfo.filter((p) => p.type === "renderer")) {
    const status = fs.readFileSync(`/proc/${id}/status`, "utf8")
    const mb = (key) => Math.round(Number(new RegExp(`${key}:\\s+(\\d+)`).exec(status)?.[1] ?? 0) / 1024)
    if (mb("VmRSS") > 200) console.log(`${String(mb("VmRSS")).padStart(6)} MB of memory in the page's process, ${mb("VmHWM")} MB at its highest`)
  }
} catch (err) {
  failure = err
}
await shot("9-last")
console.log(`${(served / 1e6).toFixed(1)} MB served; asked for elsewhere: ${outside.length ? outside.join(", ") : "nothing"}`)
for (const c of new Set(complaints)) console.log(`browser ${c}`)
await browser.close()
server.close()
if (failure) throw failure
