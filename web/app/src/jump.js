// jump.js: the jump box (WL-REQ-1246). Cmd+K (Ctrl+K off Apple) opens it, and
// Enter goes to /<ref>. It draws its own dialog, outside React, so it opens over
// any page or modal. jump.css styles it.
import { api } from "@/api/client";

(() => {
  const apple = /Mac|iPhone|iPad/.test(navigator.platform);
  // A whole reference: <KEY>-<n> or <KEY>-<INFIX>-<n>
  const complete = /^[A-Z][A-Z0-9]{1,9}-(?:[A-Z]+-)?\d+$/;

  let dialog, input, list, status;
  let entries = [];
  let listed = null; // the input value the entries answer
  let selected = -1;
  let timer, request;

  function make(tag, attributes) {
    const el = document.createElement(tag);
    for (const [name, value] of Object.entries(attributes)) el.setAttribute(name, value);
    return el;
  }

  function build() {
    dialog = make("dialog", { class: "jump", "aria-label": "Jump to a reference" });
    input = make("input", {
      type: "text",
      role: "combobox",
      "aria-label": "Reference",
      "aria-expanded": "false",
      "aria-controls": "jump-list",
      "aria-autocomplete": "list",
      autocomplete: "off",
      autocapitalize: "characters",
      spellcheck: "false",
      placeholder: "Jump to a reference",
    });
    list = make("ul", { id: "jump-list", role: "listbox", "aria-label": "References" });
    status = make("p", { role: "status" });
    dialog.append(input, list, status);
    document.body.append(dialog);

    input.addEventListener("input", () => {
      select(-1);
      stop();
      timer = setTimeout(load, 120);
    });
    input.addEventListener("keydown", keydown);
    // A press on the list must not take focus from the input
    list.addEventListener("mousedown", (e) => e.preventDefault());
    list.addEventListener("click", (e) => {
      const li = e.target.closest("li");
      if (li) choose(entries[[...list.children].indexOf(li)]);
    });
    dialog.addEventListener("close", () => {
      stop();
      window.removeEventListener("keydown", escape, true);
    });
  }

  // stop drops the pending request, so a slow answer never replaces a newer one
  function stop() {
    clearTimeout(timer);
    request?.abort();
  }

  async function load() {
    stop();
    request = new AbortController();
    const { signal } = request;
    const q = input.value;
    let found = [];
    let message = "";
    try {
      const { data, response } = await api.GET("/api/v1/jump", { params: { query: { q } }, signal });
      if (!data) throw new Error(response.statusText);
      found = data.entries;
      if (!found.length) message = "No match";
    } catch {
      message = "Couldn't load suggestions";
    }
    if (signal.aborted) return;
    listed = q;
    show(found, message);
  }

  function show(found, message) {
    entries = found;
    list.replaceChildren(
      ...entries.map((entry, i) => {
        const li = make("li", { id: "jump-option-" + i, role: "option", "aria-selected": "false" });
        for (const part of ["ref", "state", "title"]) {
          const span = make("span", { class: "jump-" + part });
          span.textContent = entry[part] ?? "";
          li.append(span, " ");
        }
        return li;
      }),
    );
    status.textContent = message;
    input.setAttribute("aria-expanded", String(entries.length > 0));
    select(-1);
  }

  function select(i) {
    list.children[selected]?.setAttribute("aria-selected", "false");
    selected = i;
    const li = list.children[i];
    if (!li) return input.removeAttribute("aria-activedescendant");
    li.setAttribute("aria-selected", "true");
    input.setAttribute("aria-activedescendant", li.id);
    li.scrollIntoView?.({ block: "nearest" });
  }

  function keydown(e) {
    if (e.isComposing) return;
    const n = entries.length;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      if (!n) return;
      const down = e.key === "ArrowDown";
      select(selected < 0 ? (down ? 0 : n - 1) : (selected + (down ? 1 : n - 1)) % n);
    } else if (e.key === "Enter") {
      e.preventDefault();
      const typed = input.value.trim().toUpperCase();
      if (selected >= 0) choose(entries[selected]);
      else if (complete.test(typed)) go(typed);
      // Not while the list still answers an earlier input
      else if (n && listed === input.value) choose(entries[0]);
    }
  }

  // escape takes the key on window, ahead of a dialog under the box that listens
  // on document. It keeps an IME's Escape from that dialog too.
  function escape(e) {
    // The close event lags close(), so the box may already be shut
    if (e.key !== "Escape" || !dialog.open) return;
    e.stopImmediatePropagation();
    if (e.isComposing) return;
    e.preventDefault();
    dialog.close();
  }

  function choose(entry) {
    if (!entry.fill) return go(entry.ref);
    input.value = entry.fill;
    input.focus();
    select(-1);
    load();
  }

  // go clicks a link, so the browser navigates and a test can watch it
  function go(ref) {
    dialog.close();
    const a = make("a", { href: "/" + encodeURIComponent(ref) });
    document.body.append(a);
    a.click();
    a.remove();
  }

  function open() {
    if (!dialog?.isConnected) build();
    input.value = "";
    listed = null;
    show([], "");
    dialog.showModal();
    window.addEventListener("keydown", escape, true); // added once however often
    input.focus();
    load();
  }

  document.addEventListener("keydown", (e) => {
    // A handler that took the key, such as the body editor's link shortcut, keeps it
    if (e.defaultPrevented || e.altKey || e.shiftKey) return;
    if (!(apple ? e.metaKey : e.ctrlKey) || String(e.key).toLowerCase() !== "k") return;
    e.preventDefault();
    if (dialog?.open) dialog.close();
    else open();
  });
})();
