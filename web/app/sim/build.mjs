import { execFileSync, spawn } from "node:child_process"
import { mkdirSync, readFileSync, readdirSync, writeFileSync } from "node:fs"
import path from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { build } from "vite"

// Builds the simulator against any checkout of the repository, so old and new
// code are measured by the same tool. The checkout itself is never written to.

const here = import.meta.dirname

/** Bundles `entry` (a file in this directory) with `checkout`'s editor */
export async function bundle(checkout, entry, outDir, { browser }) {
  const app = path.join(checkout, "web/app")
  await build({
    configFile: false,
    root: app, // where Tailwind looks for class names
    logLevel: "error",
    mode: "production",
    define: { "process.env.NODE_ENV": '"production"' },
    plugins: [resolveInCheckout(app), react(), ...(browser ? [tailwindcss()] : [])],
    resolve: { alias: [{ find: /^@\//, replacement: `${app}/src/` }] },
    ssr: browser ? undefined : { noExternal: true, target: "node" },
    build: {
      outDir,
      emptyOutDir: true,
      minify: false,
      assetsInlineLimit: 0,
      ssr: browser ? undefined : path.join(here, entry),
      rolldownOptions: browser ? { input: path.join(here, entry), output: { entryFileNames: "page.js", assetFileNames: "[name][extname]" } } : undefined,
    },
  })
  if (!browser) return
  const styles = readdirSync(outDir).filter((f) => f.endsWith(".css"))
  writeFileSync(
    path.join(outDir, "page.html"),
    `<!doctype html><html lang="en"><head><meta charset="UTF-8"><title>Body editor simulator</title>${styles.map((f) => `<link rel="stylesheet" href="/${f}">`).join("")}</head><body><div id="root"></div><script type="module" src="/page.js"></script></body></html>`,
  )
}

/** This directory's own imports resolve in the checkout, so the bundle holds each package once */
function resolveInCheckout(app) {
  return {
    name: "resolve-in-checkout",
    enforce: "pre",
    resolveId(source, importer) {
      if (!importer?.startsWith(here) || !/^[a-z@][^:]*$/i.test(source) || source.startsWith("@/")) return null
      return this.resolve(source, path.join(app, "src/main.tsx"), { skipSelf: true })
    },
  }
}

/** Builds bodysave with `checkout`'s converter */
export function buildServer(checkout, out) {
  mkdirSync(path.dirname(out), { recursive: true })
  const save = readdirSync(path.join(checkout, "internal/mdblocks")).some(
    (f) => f.endsWith(".go") && !f.endsWith("_test.go") && /^func Save\(/m.test(readFileSync(path.join(checkout, "internal/mdblocks", f), "utf8")),
  )
  // An overlay puts this directory's command in a checkout that lacks it
  const Replace = {}
  for (const f of readdirSync(path.join(here, "bodysave"))) Replace[path.join(checkout, "web/app/sim/bodysave", f)] = path.join(here, "bodysave", f)
  const overlay = `${out}.overlay.json`
  writeFileSync(overlay, JSON.stringify({ Replace }))
  execFileSync("go", ["build", "-trimpath", "-overlay", overlay, ...(save ? ["-tags", "bodysave_checked"] : []), "-o", out, "./web/app/sim/bodysave"], {
    cwd: checkout,
    stdio: "inherit",
  })
  return save
}

/** Leaves no process behind when a run is stopped */
export function endWithUs(child) {
  process.once("exit", () => child.kill())
}
for (const signal of ["SIGINT", "SIGTERM", "SIGHUP"]) process.on(signal, () => process.exit(1))

// Text under a paragraph, which Markdown cannot hold: only a checked save refuses it
const UNSTORABLE = [{ type: "paragraph", content: [{ type: "text", text: "above" }], children: [{ type: "paragraph", content: [{ type: "text", text: "nested" }] }] }]

/** Starts bodysave and proves it saves the way `checked` says; resolves to its URL and a stop function */
export async function startServer(bin, checked, args = [], env = {}) {
  const child = spawn(bin, args, { stdio: ["ignore", "pipe", "inherit"], env: { ...process.env, ...env } })
  const url = await new Promise((resolve, reject) => {
    child.stdout.once("data", (d) => resolve(String(d).trim()))
    child.once("exit", (code) => reject(new Error(`bodysave exited with ${code}`)))
  })
  endWithUs(child)
  const probe = await fetch(`${url}/save`, { method: "POST", body: JSON.stringify({ blocks: UNSTORABLE, subject: "rule" }) })
  if ((probe.status === 422) !== checked) throw new Error(`the server save should be ${checked ? "checked" : "unchecked"}, and answered ${probe.status} to a nested paragraph`)
  return { url, stop: () => child.kill() }
}

/** `--name value` and `--flag` arguments */
export function args(defaults) {
  const out = { ...defaults }
  for (let i = 2; i < process.argv.length; i++) {
    const name = process.argv[i].replace(/^--/, "")
    if (!(name in defaults)) throw new Error(`unknown option --${name}; options: ${Object.keys(defaults).join(", ")}`)
    if (typeof defaults[name] === "boolean") out[name] = true
    else out[name] = typeof defaults[name] === "number" ? Number(process.argv[++i]) : process.argv[++i]
  }
  return out
}
