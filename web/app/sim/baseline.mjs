// Measures how often the body editor stores something else than it showed.
//
//   node web/app/sim/baseline.mjs --checkout <path> [--seed 1] [--docs <dir,dir>] [--limit 0] [--json out.json] [--verbose]
//
// The real BlockNote editor of that checkout runs in jsdom, on the checkout's
// public corpus of rules, and the checkout's own Go converter saves and reads
// back. Takes about a minute.
import { mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import path from "node:path"
import { args, buildServer, bundle, startServer } from "./build.mjs"
import { installDom } from "./jsdom.mjs"

const here = import.meta.dirname
const repo = path.resolve(here, "../../..")
const opts = args({ checkout: repo, seed: 1, docs: path.join(repo, "internal/mdblocks/testdata/corpus"), pattern: "^WL-(REQ|RULE)-", limit: 0, json: "", verbose: false })
const checkout = path.resolve(opts.checkout)
const work = mkdtempSync(path.join(tmpdir(), "body-baseline-"))
let api
try {
  const checked = buildServer(checkout, path.join(work, "bodysave"))
  await bundle(checkout, "headless.tsx", path.join(work, "app"), { browser: false })
  api = await startServer(path.join(work, "bodysave"), [], { GOMAXPROCS: "1" })
  installDom()
  const { measure } = await import(path.join(work, "app/headless.js"))
  let docs = opts.docs.split(",").flatMap((dir) =>
    readdirSync(dir)
      .filter((f) => f.endsWith(".md") && new RegExp(opts.pattern).test(f))
      .sort()
      .map((f) => ({ name: f, md: readFileSync(path.join(dir, f), "utf8"), subject: "rule" })),
  )
  if (opts.limit) docs = docs.slice(0, opts.limit)
  const started = Date.now()
  const { rows, unopened } = await measure(api.url, docs, opts.seed)
  console.log(`checkout ${checkout}\nseed ${opts.seed}, ${docs.length} bodies, server save ${checked ? "checked (mdblocks.Save)" : "unchecked (Write, Normalize)"}, ${((Date.now() - started) / 1000).toFixed(0)} s`)
  if (unopened.length) console.log(`${unopened.length} bodies the editor cannot open, left out: ${unopened.join(" ")}`)
  const pct = (n, of) => `${n} (${of ? ((100 * n) / of).toFixed(1) : 0}%)`
  console.table(
    rows.map((r) => ({
      edit: r.name,
      "earlier, by hand": r.earlier,
      sessions: r.sessions,
      "text wrong": pct(r.wrong, r.sessions),
      refused: pct(r.refused, r.sessions),
      "editor threw": r.crashed,
      "text right, rest wrong": JSON.stringify(r.other),
    })),
  )
  if (opts.verbose) for (const r of rows) console.log(`\n${r.name}\n  ${r.examples.join("\n  ")}`)
  if (opts.json) writeFileSync(opts.json, JSON.stringify(rows, null, 1))
} finally {
  api?.stop()
  rmSync(work, { recursive: true, force: true })
}
process.exit(0)
