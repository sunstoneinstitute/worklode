// One of baseline.mjs's processes: the measurements on its share of the bodies.
import { installDom } from "./jsdom.mjs"

process.once("message", async ({ bundle, url, docs, seed }) => {
  installDom()
  const { measure } = await import(bundle)
  process.send(await measure(url, docs, seed), () => process.exit(0))
})
