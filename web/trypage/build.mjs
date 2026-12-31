#!/usr/bin/env node
// build.mjs builds the "try Worklode" page into a folder:
//
//   node web/trypage/build.mjs <folder> [--notes <file>]
//
// The notes are a JSON file for one reader: {"asks": [{"id", "ask", "why",
// "list"}], "open": ["..."]}, the questions the guide asks them and what is not
// proven yet. Without the file the guide shows the stages alone.
//
// The page is this checkout's React app (web/app), this checkout's server
// (internal/api over internal/store) compiled to WebAssembly by
// internal/trypage, and a PGlite database that lode-migrate migrated and
// seed.js filled. It needs Go, Node.js 22 and pnpm. check.mjs tries it out.
import { execFileSync, spawn } from "node:child_process"
import fs from "node:fs"
import { createRequire } from "node:module"
import os from "node:os"
import path from "node:path"
import { pathToFileURL } from "node:url"
import { parseArgs } from "node:util"
import zlib from "node:zlib"

const here = import.meta.dirname
const repo = path.resolve(here, "../..")
const app = path.join(repo, "web/app")
const { values, positionals } = parseArgs({ allowPositionals: true, options: { notes: { type: "string" } } })
const out = path.resolve(positionals[0] ?? usage())
const notes = values.notes ? JSON.parse(fs.readFileSync(values.notes, "utf8")) : { asks: [], open: [] }
const work = fs.mkdtempSync(path.join(os.tmpdir(), "trypage-"))
process.on("exit", () => fs.rmSync(work, { recursive: true, force: true }))

function usage() {
  console.error("usage: build.mjs <folder> [--notes <file>]")
  process.exit(2)
}

const run = (cmd, args, options = {}) => execFileSync(cmd, args, { cwd: repo, stdio: "inherit", ...options })
let lap = Date.now()
function done(what) {
  console.log(`${what} (${((Date.now() - lap) / 1000).toFixed(1)} s)`)
  lap = Date.now()
}

// --- dependencies ------------------------------------------------------------

for (const dir of [app, here]) run("pnpm", ["install", "--frozen-lockfile", "--silent"], { cwd: dir })
done("Installed packages")

const { PGlite } = await import("@electric-sql/pglite")
const { vector } = await import("@electric-sql/pglite-pgvector")
const { PGLiteSocketServer } = await import("@electric-sql/pglite-socket")
const { boot } = await import("./core.js")
const { INTAKE_PROJECT, seed, seedIntake } = await import("./seed.js")
const personas = JSON.parse(fs.readFileSync(path.join(here, "personas.json"), "utf8"))
const pglite = path.dirname(createRequire(import.meta.url).resolve("@electric-sql/pglite"))
const pgvector = path.dirname(createRequire(import.meta.url).resolve("@electric-sql/pglite-pgvector"))

// --- the server --------------------------------------------------------------

const wasmFile = path.join(work, "server.wasm")
run("go", ["build", "-trimpath", "-tags", "trypage", "-ldflags=-s -w", "-o", wasmFile, "./internal/trypage"], {
  env: { ...process.env, GOOS: "js", GOARCH: "wasm" },
})
const migrateBin = path.join(work, "lode-migrate")
run("go", ["build", "-trimpath", "-o", migrateBin, "./cmd/lode-migrate"])
const goroot = execFileSync("go", ["env", "GOROOT"], { cwd: repo, encoding: "utf8" }).trim()
const wasmExec = path.join(goroot, "lib/wasm/wasm_exec.js")
done("Built the server")

// --- the app and the worker --------------------------------------------------

/** Imports a package that only web/app has. */
function fromApp(name) {
  const dir = path.join(app, "node_modules", name)
  const { exports: e, main, module } = JSON.parse(fs.readFileSync(path.join(dir, "package.json"), "utf8"))
  let entry = typeof e === "object" ? (e["."] ?? e) : e
  while (typeof entry === "object") entry = entry.import ?? entry.default ?? entry.node
  return import(pathToFileURL(path.join(dir, entry ?? module ?? main)))
}
const { build } = await fromApp("vite")
const { default: react } = await fromApp("@vitejs/plugin-react")
const { default: tailwindcss } = await fromApp("@tailwindcss/vite")

fs.rmSync(out, { recursive: true, force: true })
fs.mkdirSync(out, { recursive: true })

/** One classic script (and stylesheet) from one entry: no module loading in the page. */
async function bundle(entry, name, options = {}) {
  await build({
    configFile: false,
    logLevel: "warn",
    root: app,
    mode: "production",
    publicDir: false,
    ...options,
    define: { "process.env.NODE_ENV": '"production"' },
    build: {
      outDir: path.join(work, name),
      emptyOutDir: true,
      // Fonts and pictures as data: URIs: a sandboxed page may not load them from its own files
      assetsInlineLimit: () => true,
      cssCodeSplit: false,
      chunkSizeWarningLimit: 1e6,
      lib: { entry: path.join(here, entry), formats: ["iife"], name: "trypage", fileName: () => `${name}.js`, cssFileName: name },
    },
  })
  for (const suffix of [".js", ".css"]) {
    const file = path.join(work, name, name + suffix)
    if (fs.existsSync(file)) fs.copyFileSync(file, path.join(out, name + suffix))
  }
}
await bundle("main.jsx", "app", {
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: { "@": path.join(app, "src") },
    // The entry is outside web/app, whose packages it uses
    dedupe: ["react", "react-dom", "@tanstack/react-query", "@tanstack/react-router"],
  },
})
await bundle("worker.js", "worker", {
  root: here,
  logLevel: "error", // PGlite's Node branches
  plugins: [
    {
      // PGlite's files are handed to it; without this Vite would inline all of them
      name: "no-pglite-files",
      enforce: "pre",
      transform: (code, id) =>
        id.includes("@electric-sql") ? code.replace(/new URL\(("[^"]+"),\s*import\.meta\.url\)/g, 'new URL($1,"https://page.invalid/")') : undefined,
    },
  ],
})
const worker = path.join(out, "worker.js")
fs.writeFileSync(worker, `${fs.readFileSync(wasmExec, "utf8")}\n${fs.readFileSync(worker, "utf8")}`)
done("Built the app")

// --- the database --------------------------------------------------------------

/** deploy/base/migrations with its NEW- files numbered, as the merge queue will. */
function numberedMigrations() {
  const from = path.join(repo, "deploy/base/migrations")
  const to = path.join(work, "migrations")
  fs.mkdirSync(to)
  const names = fs.readdirSync(from).filter((f) => f.endsWith(".sql")).sort()
  let last = Math.max(...names.map((f) => Number.parseInt(f, 10) || 0))
  const numbers = new Map()
  for (const file of names) {
    const [, slug, rest] = /^NEW\d*-(.*?)(\.(?:up|down)\.sql)$/.exec(file) ?? []
    if (slug && !numbers.has(slug)) numbers.set(slug, ++last)
    fs.copyFileSync(path.join(from, file), path.join(to, slug ? `${numbers.get(slug)}_${slug}${rest}` : file))
  }
  return to
}

// Small WAL segments: the default 16 MiB ones are half of the data directory
let db = await PGlite.create({ extensions: { vector }, initDbStartParams: ["--wal-segsize=1"] })
const socket = new PGLiteSocketServer({ db, path: path.join(work, ".s.PGSQL.5432"), maxConnections: 4 })
await socket.start()
await new Promise((resolve, reject) => {
  const dsn = `postgres://postgres:page@/postgres?host=${encodeURIComponent(work)}&sslmode=disable`
  spawn(migrateBin, ["--dsn", dsn, "--migrations-path", numberedMigrations()], { stdio: "inherit" }).on("exit", (code) =>
    code ? reject(new Error("lode-migrate failed")) : resolve(),
  )
})
await socket.stop()
const migrated = await db.dumpDataDir("none")
await db.close()
db = await PGlite.create({ extensions: { vector }, loadDataDir: migrated })
done("Migrated the database")

await import(pathToFileURL(wasmExec))
const server = await WebAssembly.compile(fs.readFileSync(wasmFile))
const runtime = await boot({ db, server, personas, onExit: (why) => fatal(`the server stopped: ${why}`) })
let skipped = 0

/** The API as one persona: must() throws on a refusal, may() reports it. */
function api(client) {
  return {
    personas,
    async as(username) {
      const call = async (method, url, body) => {
        await client.login(username) // one client, one set of cookies
        const headers = [["Content-Type", "application/json"], ["X-Requested-With", "lode-web"]]
        const answer = await client.ask({ method, url, headers, body: new TextEncoder().encode(JSON.stringify(body)) })
        if (answer.status >= 300) throw new Error(`${username}: ${method} ${url}: ${answer.status} ${answer.body.trim()}`)
        return answer.body ? JSON.parse(answer.body) : null
      }
      await client.login(username)
      return {
        must: call,
        may: (...args) =>
          call(...args).catch((err) => {
            skipped++
            console.warn(`  skipped: ${err.message}`)
          }),
      }
    },
  }
}
function fatal(why) {
  console.error(why)
  process.exit(1)
}
await seedIntake(api(await runtime.start({ background: false })))
await seed(api(await runtime.start({ intakeProject: INTAKE_PROJECT, background: false })))
await db.exec("CHECKPOINT")
const dataDir = Buffer.from(await (await db.dumpDataDir("none")).arrayBuffer())
done(`Filled the database${skipped ? `, ${skipped} steps skipped` : ""}`)

// --- packing -------------------------------------------------------------------

function pack(name, bytes) {
  fs.writeFileSync(path.join(out, name), zlib.deflateRawSync(bytes, { level: 9 }))
}
pack("server.bin", fs.readFileSync(wasmFile))
pack("postgres.bin", fs.readFileSync(path.join(pglite, "pglite.wasm")))
const database = [
  fs.readFileSync(path.join(pglite, "pglite.data")),
  zlib.gunzipSync(fs.readFileSync(path.join(pgvector, "vector.tar.gz"))),
  dataDir,
]
pack("database.bin", Buffer.concat(database))
let from = 0
const layout = database.map((part) => [(from += part.length) - part.length, part.length])

const files = {}
for (const name of ["app.css", "app.js", "worker.js", "server.bin", "postgres.bin", "database.bin"]) files[name] = fs.statSync(path.join(out, name)).size
const git = (...args) => execFileSync("git", args, { cwd: repo, encoding: "utf8" }).trim()
const changed = git("status", "--porcelain") ? " with changes" : ""
const version = `Version ${git("rev-parse", "--short", "HEAD")}${changed}, built ${new Date().toISOString().slice(0, 10)}.`
const config = JSON.stringify({ files, layout, intakeProject: INTAKE_PROJECT, personas, version, notes }).replaceAll("<", "\\u003c")
const index = fs
  .readFileSync(path.join(here, "index.html"), "utf8")
  .replace("window.TRYPAGE = {}", () => `window.TRYPAGE = ${config}`)
  .replace("/* loader.js */", () => fs.readFileSync(path.join(here, "loader.js"), "utf8"))
fs.writeFileSync(path.join(out, "index.html"), index)
done("Packed the page")

let sum = 0
for (const name of fs.readdirSync(out).sort()) {
  const { size } = fs.statSync(path.join(out, name))
  sum += size
  console.log(`${(size / 1e6).toFixed(2).padStart(8)} MB  ${name}`)
  if (size > 32 << 20) fatal(`${name} is over the host's 32 MiB a file`)
}
console.log(`${(sum / 1e6).toFixed(2).padStart(8)} MB  in all, in ${out}`)
if (sum > 64 << 20) fatal("the page is over the host's 64 MiB in all")
process.exit(0) // the server's goroutines would keep Node running
