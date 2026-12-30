// guide.js is the sheet over the app: what works at each stage, a place to
// try it as the right person, and what the owner is asked for. Kept current
// by hand; a claim here is one somebody checked.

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
    does: "An Editor and the Science Lead approve the same version. The second approval creates the project with its Crew, two milestones, five deliverables and ten sign-offs.",
    tries: [
      { as: "emil", idea: "Do evening clinics shorten hospital waiting times?", say: "Approve the clinics idea as Editor" },
      { as: "sofia", idea: "Do evening clinics shorten hospital waiting times?", say: "Then approve it as Science Lead" },
    ],
  },
  {
    name: "Research",
    does: "The Crew submits versions. Each sign-off covers one exact version, and a new version asks again.",
    tries: [
      { as: "sofia", to: "/projects/heat", say: "Sign off the methodology" },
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
    does: "The lead moves the project on once everything is live, then closes it for good.",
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
      "The deputy may move stages and close, like the lead.",
      "A running project cannot be cancelled halfway.",
    ],
  },
  { id: "website", ask: "Who adds the check to the website’s publish button?", why: "It is in another repository. It has to ask Worklode one question before it publishes." },
  { id: "key", ask: "Who creates the access key for putting data live?", why: "The new check needs a secret named WORKLODE_API_TOKEN. Until it exists, every production release is refused." },
  { id: "intake", ask: "Which Worklode project should receive shared ideas?", why: "Suggestion: a new one named Idea intake." },
  { id: "pull-requests", ask: "How should we open pull requests?", why: "Suggestion: four or five small ones that build on each other, once the hidden tests pass. None is open now." },
]

const KEY = "trypage.answers"
const el = (tag, props = {}, ...children) => {
  const node = Object.assign(document.createElement(tag), props)
  node.append(...children)
  return node
}

function answers() {
  try {
    return JSON.parse(localStorage.getItem(KEY)) ?? {}
  } catch {
    return {}
  }
}
function save(all) {
  try {
    localStorage.setItem(KEY, JSON.stringify(all))
  } catch {
    // The copy button still works
  }
}

/** Fills host. start(try) shows the app at that place, close() hides the sheet. */
export function guide(host, { personas, version, start, close }) {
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

  const saved = answers()
  const ask = ({ id, ask, why, list }) => {
    const field = el("textarea", { id: `answer-${id}`, rows: 2, value: saved[id] ?? "" })
    field.oninput = () => save(Object.assign(saved, { [id]: field.value }))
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
    const text = ASKS.map((a, i) => `${i + 1}. ${a.ask}\n${saved[a.id]?.trim() || "(no answer yet)"}`).join("\n\n")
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
      el("p", { textContent: "Building goes on meanwhile. Your answers stay in this browser until you copy them." }),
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
}

const NOT_YET = [
  "The hidden test sequences have not run through to the end on this version.",
  "No real past project has been replayed, and no colleague has tried it.",
  "This is not in production. Nothing here is connected to your real Worklode.",
]
