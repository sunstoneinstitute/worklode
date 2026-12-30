#!/usr/bin/env node
// check.mjs tries a built page in headless Chrome, under the rules of the
// host it is for: a sandboxed frame, a strict content security policy, and
// nothing but a static file server behind it.
//
//   node web/trypage/check.mjs <folder> [--port 22080] [--opaque] [--unsafe-eval] [--shots <folder>] [--serve]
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
const browser = await chromium.launch({ channel: "chrome", args: ["--enable-precise-memory-info"] })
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
const shot = async (name) => flags.shots && tab.screenshot({ path: path.join(flags.shots, `${name}.png`) })
if (flags.shots) fs.mkdirSync(flags.shots, { recursive: true })
const page = tab.frameLocator("iframe").first()
const title = `Why is bread dearer in the north? ${Date.now() % 1000}`
try {
  await step("page opens and the server answers", async () => {
    await tab.goto(url)
    await page.locator("#load-bar").waitFor()
    await shot("0-loading")
    await page.locator("html[data-trypage=ready]").waitFor({ timeout: 120_000 })
    await page.getByRole("heading", { name: "The seven stages" }).waitFor()
  })
  await shot("0-guide")
  await step("the guide opens a step as the right person", async () => {
    await page.getByRole("button", { name: "Approve the clinics idea as Editor" }).click()
    await page.getByRole("button", { name: "Approve this version" }).waitFor()
  })
  await page.locator("#bar-who").selectOption({ label: "Nora Lind, journalist" })
  await page.locator("#bar-path").evaluate((input) => {
    input.value = "/ideas"
    input.form.dispatchEvent(new Event("submit", { cancelable: true }))
  })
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
  const confirm = () =>
    page.getByRole("dialog").or(page.getByRole("alertdialog")).getByRole("button", { name: /share|confirm|yes/i }).click()
  await step("the journalist shares it", async () => {
    if (flags.phone) {
      // The list pins its title column, and a long title covers the row's
      // Share button on a phone. The idea's own page has one too.
      await row.getByRole("link", { name: title }).click()
      await page.getByRole("button", { name: "Share", exact: true }).click()
      await shot("3-share")
      await confirm()
      await page.getByText("This idea is private").waitFor({ state: "detached" })
      return
    }
    await row.hover()
    await row.getByRole("button", { name: "Share idea" }).click()
    await shot("3-share")
    await confirm()
    await row.getByText("Intake").waitFor()
  })
  if (flags.phone) await page.locator("#bar-back").click()
  await step("the visitor becomes the editor", async () => {
    await page.locator("#bar-who").selectOption({ label: "Emil Hart, editor" })
    await page.getByText("EM", { exact: true }).waitFor()
    await list.getByText(title).waitFor()
  })
  await step("the editor opens it", async () => {
    await row.getByRole("link", { name: title }).click()
    await page.getByRole("heading", { name: title }).waitFor()
  })
  await shot("4-editor")
  const open = (path) => async () => {
    await page.locator("#bar-path").fill(path)
    await page.locator("#bar-path").press("Enter")
  }
  const frame = page.frameLocator("#cockpit iframe")
  await step("one of the server's own pages opens", async () => {
    await open("/")()
    await frame.locator("main").waitFor()
  })
  await shot("5-cockpit-home")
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
