// Measures how often the body editor stores something else than it showed.
//
//   node web/app/sim/baseline.mjs --checkout <path> [--seed 1] [--docs <dir,dir>] [--limit 0] [--workers 2] [--json out.json] [--verbose]
//
// The real BlockNote editor of that checkout runs in jsdom, on the checkout's
// public corpus of rules, and the checkout's own Go converter saves and reads
// back. Takes about a minute.
import { fork } from "node:child_process"
import { mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import path from "node:path"
import { args, buildServer, bundle, endWithUs, startServer } from "./build.mjs"

const here = import.meta.dirname
const repo = path.resolve(here, "../../..")
const opts = args({ checkout: repo, seed: 1, docs: path.join(repo, "internal/mdblocks/testdata/corpus"), pattern: "^WL-(REQ|RULE)-", limit: 0, workers: 2, json: "", verbose: false })
const checkout = path.resolve(opts.checkout)
const work = mkdtempSync(path.join(tmpdir(), "body-baseline-"))
let api

const measured = (job) =>
  new Promise((resolve, reject) => {
    const child = fork(path.join(here, "baseline-shard.mjs"))
    endWithUs(child)
    child.once("message", resolve)
    child.once("exit", (code) => reject(new Error(`a shard exited with ${code}`)))
    child.send(job)
  })

/** Two shards' figures for one measurement */
function added(a, b) {
  const sum = { ...a, other: { ...a.other }, examples: [...a.examples, ...b.examples] }
  for (const k of ["sessions", "wrong", "refused", "crashed", "unchanged"]) sum[k] += b[k]
  for (const [k, n] of Object.entries(b.other)) sum.other[k] = (sum.other[k] ?? 0) + n
  return sum
}

try {
  const checked = buildServer(checkout, path.join(work, "bodysave"))
  await bundle(checkout, "headless.tsx", path.join(work, "app"), { browser: false })
  api = await startServer(path.join(work, "bodysave"), checked, [], { GOMAXPROCS: "1" })
  let docs = opts.docs.split(",").flatMap((dir) =>
    readdirSync(dir)
      .filter((f) => f.endsWith(".md") && new RegExp(opts.pattern).test(f))
      .sort()
      .map((f) => ({ name: f, md: readFileSync(path.join(dir, f), "utf8"), subject: "rule" })),
  )
  if (opts.limit) docs = docs.slice(0, opts.limit)
  const started = Date.now()
  const shares = Array.from({ length: opts.workers }, (_, n) => docs.filter((_doc, i) => i % opts.workers === n))
  const parts = await Promise.all(shares.map((share) => measured({ bundle: path.join(work, "app/headless.js"), url: api.url, docs: share, seed: opts.seed })))
  const unopened = parts.flatMap((p) => p.unopened)
  const rows = parts[0].rows.map((row, i) => parts.slice(1).reduce((sum, p) => added(sum, p.rows[i]), row))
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
      "edit did nothing": r.unchanged,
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
