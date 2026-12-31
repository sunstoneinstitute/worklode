// guide.js is the sheet over the app: what works at each stage, a place to
// try it as the right person, and what the owner is asked for. Kept current
// by hand; a claim here is one somebody checked. The questions and what is not
// proven yet come with the build (build.mjs --notes), not from this repository.
import { el } from "./dialog.js"

/** go is where a try starts: the person, and the path or the idea's title. */
const STAGES = [
  {
    name: "Discovery",
    does: "Anyone writes an idea. It stays private until they share it.",
    tries: [{ as: "nora", to: "/ideas/new", say: "Write an idea and share it" }],
  },
  {
    name: "Selection",
    does: "One person adopts the idea and takes it through the litmus test, Gate 1, pre-research and Gate 2. No step can be skipped.",
    tries: [
      { as: "lena", idea: "Are cod getting smaller in the North Sea?", say: "Adopt the cod idea" },
      { as: "lena", idea: "Which harbours flood more often than their tide tables say?", say: "Answer Gate 1 on the harbour idea" },
    ],
  },
  {
    name: "Editorial Evaluation",
    does: "An Editor and the Science Lead approve the same version. The second approval creates the project with its Crew, two milestones, five deliverables and ten sign-offs. If one of them refuses, that role says what happens next: revise, park or close.",
    tries: [
      { as: "emil", idea: "Do evening clinics shorten hospital waiting times?", say: "Approve the clinics idea as Editor" },
      { as: "sofia", idea: "Do evening clinics shorten hospital waiting times?", say: "Then approve it as Science Lead, or send it back" },
    ],
  },
  {
    name: "Research",
    does: "The Crew submits versions. Each sign-off covers one exact version, and a new version asks again. A piece takes its first version once the work it is built on is signed off. In the heat project the dataset changed after the analysis was approved, so its author first explains what that means.",
    tries: [
      { as: "sofia", to: "/projects/heat", say: "Sign off the methodology" },
      { as: "david", to: "/projects/heat", say: "Explain what the new dataset means for the analysis" },
      { as: "ben", to: "/projects/heat", say: "Then say if the approval still holds" },
      { as: "david", to: "/projects/heat", say: "Submit a new version of the analysis" },
    ],
  },
  {
    name: "Report",
    does: "A Report buddy, a Domain Expert and a Journalist sign the report. If something it was built on changes, they are asked if it still holds.",
    tries: [{ as: "lena", to: "/projects/heat", say: "See what still holds the project in Research" }],
  },
  {
    name: "Story",
    does: "An Editor, a Domain Expert, a Data Scientist and a Publisher sign the story. Reporting it as published is refused until all four have.",
    missing: "The website’s own publish button does not ask Worklode yet.",
    tries: [{ as: "paula", to: "/projects/rent", say: "Give the last sign-off, then report it published" }],
  },
  {
    name: "External Distribution",
    does: "The lead moves the project on once everything is live, then closes it for good. From then on it can only be read.",
    missing: "Putting data live waits for an access key.",
    tries: [{ as: "lena", to: "/projects/rent", say: "Move on, then close the project" }],
  },
]

const KEY = "trypage.answers"
function stored() {
  try {
    return JSON.parse(localStorage.getItem(KEY)) ?? {}
  } catch {
    return {}
  }
}
/** Reads what is stored first: another tab may have saved other answers. */
function save(id, text) {
  try {
    localStorage.setItem(KEY, JSON.stringify({ ...stored(), [id]: text }))
  } catch {
    // The copy button still works
  }
}

/**
 * Fills host. start(try) shows the app at that place, close() hides the sheet,
 * and keeps says whether this browser keeps the answers after a reload.
 */
export function guide(host, { personas, version, notes: { asks, open }, keeps, start, close }) {
  const who = (username) => personas.find((p) => p.username === username)
  const stage = ({ name, does, missing, tries }) =>
    el(
      "li",
      {},
      el(
        "div",
        {},
        el("h3", { textContent: name }),
        el("p", { className: missing ? "state gap" : "state", textContent: missing ? "Works, one part missing" : "Works" }),
      ),
      el("div", {}, el("p", { textContent: does }), ...(missing ? [el("p", { className: "missing", textContent: missing })] : [])),
      el(
        "div",
        {},
        ...tries.map((t) =>
          el(
            "button",
            { type: "button", onclick: () => start(t) },
            el("b", { textContent: t.say }),
            el("span", { textContent: `as ${who(t.as).name}, ${who(t.as).role.toLowerCase()}` }),
          ),
        ),
      ),
    )

  const fields = new Map()
  const answer = (id) => fields.get(id).value.trim()
  const showStored = () => {
    const all = stored()
    for (const [id, field] of fields) if (field.value !== (all[id] ?? "")) field.value = all[id] ?? ""
  }
  addEventListener("storage", (event) => event.key === KEY && showStored()) // another tab saved
  const ask = ({ id, ask, why, list }) => {
    const field = el("textarea", { id: `answer-${id}`, rows: 2, oninput: () => save(id, field.value) })
    fields.set(id, field)
    return el(
      "li",
      {},
      el("label", { htmlFor: field.id, textContent: ask }),
      el("p", { textContent: why }),
      ...(list ? [el("ul", {}, ...list.map((text) => el("li", { textContent: text })))] : []),
      field,
    )
  }
  const said = el("p", { className: "said", role: "status" })
  const copy = el("button", { type: "button", className: "primary", textContent: "Copy my answers" })
  copy.onclick = async () => {
    const text = asks.map((a, i) => `${i + 1}. ${a.ask}\n${answer(a.id) || "(no answer yet)"}`).join("\n\n")
    try {
      await navigator.clipboard.writeText(text)
      said.textContent = "Copied. Paste them into the chat."
    } catch {
      const box = el("textarea", { value: text, rows: 12, readOnly: true, ariaLabel: "Your answers" })
      said.replaceChildren("Copy this text and paste it into the chat.", box)
      box.select()
    }
  }

  host.replaceChildren(
    el(
      "div",
      { className: "sheet" },
      el(
        "header",
        {},
        el("h2", { textContent: "From idea to published story" }),
        el("p", {
          textContent:
            "All seven stages can be walked here without a command line. Pick a step below: the page opens in the right place, as the right person. The people and projects are made up, and a reload starts over.",
        }),
        el("button", { type: "button", className: "primary", textContent: "Open Worklode", onclick: close }),
      ),
      el("h2", { textContent: "The seven stages" }),
      el("ol", { className: "stages" }, ...STAGES.map(stage)),
      ...(asks.length
        ? [
            el("h2", { textContent: "What we need from you" }),
            el("p", {
              id: "guide-keeps",
              textContent: `Building goes on meanwhile. ${keeps ? "Your answers stay in this browser until you copy them." : "Copy your answers before you reload or start over."}`,
            }),
            el("ol", { className: "asks" }, ...asks.map(ask)),
            copy,
            said,
          ]
        : []),
      ...(open.length
        ? [el("h2", { textContent: "Not proven yet" }), el("ul", { className: "open" }, ...open.map((text) => el("li", { textContent: text })))]
        : []),
      el("p", { className: "version", textContent: version }),
    ),
  )
  showStored()
  return {
    /** Whether a reload would lose an answer */
    wouldLose: () => !keeps && asks.some((a) => answer(a.id)),
    toCopy: () => copy.focus(),
  }
}
