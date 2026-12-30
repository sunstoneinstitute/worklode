// Types, pastes and drags in the body editor in a real browser, saves, and
// checks that what is stored reads as what was on the screen.
//
//   node web/app/sim/browser.mjs [--checkout <path>] [--sessions 1000] [--from 1] [--workers 2]
//       [--actions 1-8] [--docs <dir,dir>] [--out <dir>] [--shrink 60]
//   node web/app/sim/browser.mjs --seed 1234,99         these sessions, shrunk and told step by step
//
// Playwright and its Chromium come from the machine, not from package.json.
// --out holds progress.jsonl, one line for each finished batch: the same
// command continues a run that was stopped, and more --sessions extend it.
import { appendFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync } from "node:fs"
import { createRequire } from "node:module"
import { tmpdir } from "node:os"
import path from "node:path"
import { args, buildServer, bundle, startServer } from "./build.mjs"
import { connect } from "./cdp.mjs"

const here = import.meta.dirname
const repo = path.resolve(here, "../../..")
const opts = args({
  checkout: repo, sessions: 1000, from: 1, workers: 2, actions: "1-8", docs: path.join(repo, "internal/mdblocks/testdata/corpus"),
  out: "", shrink: 60, seed: "", batch: 50, remount: 0.01, whole: 0.1, only: "", short: false,
})
const { chromium } = createRequire(import.meta.url)("playwright")
const [minActions, maxActions = minActions] = opts.actions.split("-").map(Number)
const settings = { minActions, maxActions, remount: opts.remount, whole: opts.whole, weights: opts.only ? Object.fromEntries(opts.only.split(",").map((k) => [k, 1])) : undefined }

const work = mkdtempSync(path.join(tmpdir(), "body-sim-"))
const out = opts.out ? path.resolve(opts.out) : work
mkdirSync(out, { recursive: true })
const progress = path.join(out, "progress.jsonl")

const checkout = path.resolve(opts.checkout)
const checked = buildServer(checkout, path.join(work, "bodysave"))
await bundle(checkout, "page.tsx", path.join(work, "app"), { browser: true })
const api = await startServer(path.join(work, "bodysave"), checked, ["-static", path.join(work, "app"), "-docs", opts.docs])
console.log(`checkout ${checkout}, server save ${checked ? "checked (mdblocks.Save)" : "unchecked (Write, Normalize)"}`)

// Playwright's own headless build, which paints no window
function shell(full) {
  const root = full.slice(0, full.indexOf("/chromium-"))
  const dir = readdirSync(root).find((d) => d.startsWith("chromium_headless_shell-"))
  const bin = dir && path.join(root, dir, "chrome-headless-shell-linux64/chrome-headless-shell")
  return bin && existsSync(bin) ? bin : full
}

const closers = []
async function worker() {
  const browser = await connect(shell(chromium.executablePath()), `${api.url}/page.html`)
  closers.push(browser.close)
  /** Runs specs; a page that hangs or breaks is opened again and the rest go on */
  const run = async (specs) => {
    const results = []
    let left = specs
    while (left.length) {
      const reply = await browser.drive(left, settings)
      results.push(...reply.results)
      left = left.slice(reply.results.length)
      if (reply.broken) {
        results.push({ seed: left[0].seed, body: "", blockCount: 0, actions: [], said: [], missed: [], problems: [{ kind: `page broke: ${reply.broken}`, before: "", after: "" }] })
        left = left.slice(1)
      }
      if (process.env.PROFILE && left.length) console.log("RELOAD", left[0].seed, String(reply.reload ?? reply.broken).slice(0, 90))
      if (left.length) await browser.reload()
    }
    return results
  }
  run.browser = browser
  return run
}

/** A refusal without the words and numbers of one body */
const reasonOf = (refused) => refused.replace(/"(?:[^"\\]|\\.)*"/g, "“…”").replace(/\d+/g, "N")

const failure = (r) => ({ seed: r.seed, kinds: [...new Set(r.problems.map((p) => p.kind))], actions: r.actions, first: { ...r.problems[0], after: r.problems[0].after.slice(0, 400), before: r.problems[0].before.slice(0, 200) } })
const bad = (r) => r.problems.length > 0

/** The fewest actions and blocks that still go wrong the same way */
async function shrink(run, seed, kind) {
  const same = (r) => (kind.startsWith("refused: ") ? !!r.refused && reasonOf(r.refused) === kind.slice(9) : r.problems.some((p) => p.kind === kind))
  let spec = { seed }
  let [best] = await run([spec])
  if (!same(best)) return null
  const [early] = await run([{ ...spec, every: true }])
  const total = best.actions.length + best.missed.length + 8
  // Actions after the first that goes wrong are not needed
  if (same(early)) for (let last = total; last-- > 0; ) {
    const skip = [...new Set([...(spec.skip ?? []), last])]
    const [r] = await run([{ ...spec, skip }])
    if (!same(r)) continue
    spec = { ...spec, skip }
    best = r
  }
  else for (let i = total; i-- > 0; ) {
    const skip = [...(spec.skip ?? []), i]
    const [r] = await run([{ ...spec, skip }])
    if (same(r)) [spec, best] = [{ ...spec, skip }, r]
  }
  let blocks = Array.from({ length: best.blockCount }, (_, i) => i)
  for (let i = blocks.length; i-- > 0 && blocks.length > 1; ) {
    const kept = blocks.filter((b) => b !== i)
    const [r] = await run([{ ...spec, blocks: kept }])
    if (same(r)) [spec, best, blocks] = [{ ...spec, blocks: kept }, r, kept]
  }
  return { ...best, spec }
}

const tell = (r, kind) => {
  const p = r.problems.find((x) => x.kind === kind) ?? (kind ? undefined : r.problems[0])
  return [
    `  seed ${r.seed}, ${r.body}`,
    ...r.actions.map((a, i) => `    ${a}: ${r.said[i].join("; ")}`),
    ...(p ? [`    ${p.kind}`, `      on screen: ${p.before}`, `      stored:    ${p.after}`] : []),
    ...(r.refused ? [`    refused: ${r.refused}`] : []),
    ...(r.markdown !== undefined ? [`      Markdown:  ${JSON.stringify(r.markdown.slice(0, 300))}`] : []),
  ].join("\n")
}

try {
  if (opts.seed) {
    const run = await worker()
    for (const seed of opts.seed.split(",").map(Number)) {
      const [first] = await run([{ seed }])
      if (!opts.short || !first.problems.length) console.log(tell(first))
      for (const kind of new Set(first.problems.map((p) => p.kind))) {
        const small = await shrink(run, seed, kind)
        console.log(small ? `\nshrunk to ${JSON.stringify(small.spec)}\n${tell(small, kind)}` : `${kind}: not there on a second run`)
      }
    }
  } else await many()
} finally {
  for (const close of closers) await close()
  api.stop()
  rmSync(work, { recursive: true, force: true })
}
process.exit(0)

async function many() {
  const done = new Map()
  if (existsSync(progress)) for (const line of readFileSync(progress, "utf8").split("\n")) if (line) try { const b = JSON.parse(line); done.set(b.from, b) } catch { /* cut off by a kill */ }
  const batches = []
  for (let from = opts.from; from < opts.from + opts.sessions; from += opts.batch) if (!done.has(from)) batches.push(from)
  let started = Date.now()
  let sessions = 0
  let told = Date.now()
  const runs = await Promise.all(Array.from({ length: opts.workers }, worker))
  const before = runs.reduce((sum, run) => sum + run.browser.cpu(), 0)
  const cpuBefore = process.cpuUsage()
  started = Date.now()
  await Promise.all(
    runs.map(async (run) => {
      for (let from; (from = batches.shift()) !== undefined; ) {
        const size = Math.min(opts.batch, opts.from + opts.sessions - from)
        const results = await run(Array.from({ length: size }, (_, i) => ({ seed: from + i })))
        const line = { from, sessions: results.length, actions: {}, missed: {}, refused: {}, wrong: 0, failures: [], once: [] }
        // A session that went wrong runs again alone, in a new page
        for (const [i, r] of results.entries()) {
          if (!bad(r)) continue
          await run.browser.reload()
          const [again] = await run([{ seed: r.seed }])
          if (bad(again)) results[i] = again
          else {
            line.once.push(failure(r))
            r.problems = []
          }
        }
        line.wrong = results.filter(bad).length
        for (const r of results) {
          for (const a of r.actions) line.actions[a] = (line.actions[a] ?? 0) + 1
          for (const a of r.missed) line.missed[a] = (line.missed[a] ?? 0) + 1
          if (r.refused) {
            const reason = reasonOf(r.refused)
            line.refused[reason] ??= { count: 0, seeds: [] }
            line.refused[reason].count++
            line.refused[reason].seeds.push([r.seed, r.actions.length])
          }
          if (bad(r)) line.failures.push(failure(r))
        }
        appendFileSync(progress, `${JSON.stringify(line)}\n`)
        done.set(from, line)
        sessions += results.length
        if (Date.now() - told > 30_000) {
          told = Date.now()
          console.log(`${sessions} sessions, ${(sessions / ((told - started) / 1000)).toFixed(1)} a second, ${batches.length * opts.batch} to go`)
        }
      }
    }),
  )
  const seconds = (Date.now() - started) / 1000
  const cpu = runs.reduce((sum, run) => sum + run.browser.cpu(), 0) - before + process.cpuUsage(cpuBefore).user / 1e6
  if (process.env.PROFILE) console.log(Object.entries(await runs[0].browser.evaluate("sim.T")).sort((a, b) => b[1][1] - a[1][1]).slice(0, 45).map(([k, [n, t]]) => `${k}: ${n} x ${(t / n).toFixed(1)} ms = ${t.toFixed(0)}`).join("\n"))
  if (process.env.PROFILE) console.log(await runs[0].browser.profile())
  if (globalThis.TIMES) console.log(Object.entries(TIMES).sort((a, b) => b[1][1] - a[1][1]).slice(0, 25).map(([k, [n, t]]) => `${k}: ${n} x ${(t / n).toFixed(1)} ms = ${t.toFixed(0)}`).join("\n"))
  await report([...done.values()], runs)
  if (sessions) console.log(`\n${sessions} sessions in ${seconds.toFixed(0)} s: ${(sessions / seconds).toFixed(1)} a second with ${opts.workers} workers, ${(sessions / cpu).toFixed(1)} for each second of a core`)
}

async function report(lines, runs) {
  const total = (pick) => {
    const sum = {}
    for (const l of lines) for (const [k, v] of Object.entries(pick(l))) sum[k] = (sum[k] ?? 0) + (v.count ?? v)
    return Object.entries(sum).sort((a, b) => b[1] - a[1])
  }
  const sessions = lines.reduce((n, l) => n + l.sessions, 0)
  const wrong = lines.reduce((n, l) => n + l.wrong, 0)
  const refused = total((l) => l.refused)
  console.log(`\n${sessions} sessions: ${wrong} wrong, ${refused.reduce((n, [, c]) => n + c, 0)} refused`)
  const once = lines.flatMap((l) => l.once)
  if (once.length) console.log(`${once.length} more went wrong once, and not when run again alone in a new page: ${once.slice(0, 20).map((f) => `${f.seed} ${f.kinds.join("/")}`).join(", ")}`)
  console.log(`actions: ${total((l) => l.actions).map(([k, n]) => `${k} ${n}`).join(", ")}`)
  console.log(`could not be done: ${total((l) => l.missed).map(([k, n]) => `${k} ${n}`).join(", ") || "none"}`)
  for (const [reason, n] of refused) console.log(`refused ${n}: ${reason} (seed ${lines.find((l) => l.refused[reason]).refused[reason].seeds[0][0]})`)

  // Shrink the shortest of each kind, and name a group after the actions it needs
  const kinds = {}
  for (const l of lines) for (const f of l.failures) for (const kind of f.kinds) (kinds[kind] ??= []).push(f)
  for (const [k, f] of Object.entries(kinds).sort((a, b) => b[1].length - a[1].length)) console.log(`${k}: ${f.length}`)
  const queue = Object.entries(kinds).flatMap(([kind, f]) =>
    f.sort((a, b) => a.actions.length - b.actions.length).slice(0, opts.shrink && Math.max(2, Math.ceil((opts.shrink * f.length) / Math.max(wrong, 1)))).map(({ seed }) => ({ kind, seed })),
  )
  for (const [reason, n] of refused) {
    const seeds = lines.flatMap((l) => l.refused[reason]?.seeds ?? []).sort((a, b) => a[1] - b[1])
    queue.push(...seeds.slice(0, opts.shrink ? Math.max(2, Math.min(8, Math.ceil(n / 5))) : 0).map(([seed]) => ({ kind: `refused: ${reason}`, seed })))
  }
  const groups = new Map()
  let flaky = 0
  await Promise.all(
    runs.map(async (run) => {
      for (let job; (job = queue.shift()); ) {
        const small = await shrink(run, job.seed, job.kind)
        if (!small) {
          flaky++
          continue
        }
        const name = `${job.kind} after ${small.actions.join(" + ") || "nothing"}`
        const group = groups.get(name) ?? { count: 0, example: small, kind: job.kind }
        group.count++
        if (tell(small, job.kind).length < tell(group.example, job.kind).length) group.example = small
        groups.set(name, group)
      }
    }),
  )
  if (flaky) console.log(`${flaky} did not go wrong again when shrunk`)
  for (const [name, g] of [...groups].sort((a, b) => b[1].count - a[1].count)) console.log(`\n${name} (${g.count} of those shrunk)\n${tell(g.example, g.kind)}`)
}
