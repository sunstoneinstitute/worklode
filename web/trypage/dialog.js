// dialog.js asks in the page itself: a sandboxed page has no alert or confirm.

export const el = (tag, props = {}, ...children) => {
  const node = Object.assign(document.createElement(tag), props)
  node.append(...children)
  return node
}

/** Shows title and body with one button per act; every button closes it first. */
export function ask(title, body, acts) {
  const dialog = el(
    "dialog",
    { className: "ask", ariaLabel: title, onclose: () => dialog.remove() },
    el("h2", { textContent: title }),
    ...body,
    el(
      "div",
      { className: "acts" },
      ...acts.map(({ say, act }) =>
        el("button", {
          type: "button",
          textContent: say,
          onclick() {
            dialog.close()
            act?.()
          },
        }),
      ),
    ),
  )
  document.body.append(dialog)
  dialog.showModal()
}

const openTab = globalThis.open.bind(globalThis)

/**
 * Opens an address outside this page in a new tab. A sandboxed page may not
 * have one, so then it shows the address to copy.
 */
export function leave(url) {
  const tab = /^https?:/i.test(url) ? openTab(url, "_blank") : null
  if (tab) {
    tab.opener = null
    return
  }
  const address = el("input", { value: url, readOnly: true, ariaLabel: "Address", onfocus: () => address.select() })
  ask("This link leads out of the page", [el("p", { textContent: "Copy the address and open it in a new tab." }), address], [{ say: "Close" }])
  address.focus()
}
