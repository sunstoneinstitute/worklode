// guide.js is the sheet over the app: what works at each stage, a place to
// try it as the right person, and what the owner is asked for. Kept current
// by hand; a claim here is one somebody checked.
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
    does: "The Crew submits versions. Each sign-off covers one exact version, and a new version asks again. In the heat project the dataset changed after the analysis was approved, so its author first explains what that means.",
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
    missing: "Putting data live waits for an access key (question 7).",
    tries: [{ as: "lena", to: "/projects/rent", say: "Move on, then close the project" }],
  },
]

const ASKS = [
  { id: "science-lead", ask: "Who is Science Lead?", why: "Their approval is needed on every idea and every methodology." },
  {
    id: "groups",
    ask: "Which login groups hold these eight roles?",
    why: "Editors, science leads, analysis reviewers, domain experts, report buddies, journalists, data scientists, publishers. Until the names match, nobody can sign off.",
  },
  {
    id: "past-project",
    ask: "Which finished project may we replay?",
    why: "Its documents, or the name of a Worklode project we may open. Only the test agent reads them.",
  },
  { id: "colleagues", ask: "Which two or three colleagues will try it?", why: "One journalist, one editor and one data scientist would cover most steps." },
  {
    id: "rules",
    ask: "Are these choices right?",
    why: "The process file leaves them open. This is how it works now:",
    list: [
      "Whoever adopts an idea answers both gates, also when they wrote the idea.",
      "Whoever wrote or adopted an idea cannot approve it. The two approvals come from two different people.",
      "“Yes, with a narrower question” at Gate 2 goes on to Editorial Evaluation.",
      "The story needs four sign-offs on each version.",
      "A sign-off you add by hand holds publishing up too. Once somebody has answered it, it stays for that version.",
      "The deputy may move stages and close, like the lead.",
      "When the sign-off of a live piece is opened again, the piece counts as not published. The project cannot close until somebody signs it off again.",
      "A running project cannot be cancelled halfway.",
    ],
  },
  {
    id: "drafts",
    ask: "Do the nine rule drafts say what you want?",
    why: "Accept them in Worklode: WL-REQ-125, 1605, 1607, 1609, 1610, 1913, 1994, 1995 and WL-RULE-1996. WL-REQ-1995, on closing a project, waits for your answer on live pieces.",
  },
  { id: "website", ask: "Who adds the check to the website’s publish button?", why: "It is in another repository. It has to ask Worklode one question before it publishes." },
  { id: "key", ask: "Who creates the access key for putting data live?", why: "The new check needs a secret named WORKLODE_API_TOKEN. Until it exists, every production release is refused." },
  { id: "intake", ask: "Which Worklode project should receive shared ideas?", why: "Suggestion: a new one named Idea intake." },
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
export function guide(host, { personas, version, keeps, start, close }) {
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
    const text = ASKS.map((a, i) => `${i + 1}. ${a.ask}\n${answer(a.id) || "(no answer yet)"}`).join("\n\n")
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
      el("h2", { textContent: "What we need from you" }),
      el("p", {
        id: "guide-keeps",
        textContent: `Building goes on meanwhile. ${keeps ? "Your answers stay in this browser until you copy them." : "Copy your answers before you reload or start over."}`,
      }),
      el("ol", { className: "asks" }, ...ASKS.map(ask)),
      copy,
      said,
      el("h2", { textContent: "Not proven yet" }),
      el(
        "ul",
        { className: "open" },
        ...NOT_YET.map((text) => el("li", { textContent: text })),
      ),
      el("p", { className: "version", textContent: version }),
    ),
  )
  showStored()
  return {
    /** Whether a reload would lose an answer */
    wouldLose: () => !keeps && ASKS.some((a) => answer(a.id)),
    toCopy: () => copy.focus(),
  }
}

const NOT_YET = [
  "In the last hidden run, 9,554 of 9,556 made-up projects went exactly as the process says. No forbidden step was accepted. In the other two, an allowed step was refused. Both depend on your answer about pieces that have to be signed off again, under “Are these choices right?”. This page has a few newer fixes than the version those tests used, so they run once more.",
  "No real past project has been replayed, and no colleague has tried it.",
  "This is not in production. Nothing here is connected to your real Worklode.",
]
