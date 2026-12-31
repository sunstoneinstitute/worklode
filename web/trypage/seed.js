// seed.js fills the database the page ships with, through the server's own
// API, as the people of personas.json. A step the server refuses is reported
// by the build and skipped, except where the page cannot work without it.

/** The project shared ideas land in (LODE_INTAKE_PROJECT). */
export const INTAKE_PROJECT = "intake"

/** Runs before the server knows the intake project: it has to exist first. */
export async function seedIntake({ as }) {
  const admin = await as("admin")
  await admin.must("POST", "/api/v1/projects", {
    id: INTAKE_PROJECT,
    key: "IDEA",
    name: "Idea intake",
    horizon: "standing",
  })
}

export async function seed({ as, personas }) {
  // Everybody has signed in once, so everybody can be named and picked
  const person = {}
  for (const { username } of personas) person[username] = await as(username)
  const { nora, ben, lena, emil, sofia, david, ingrid, paula } = person
  const today = new Date().toISOString().slice(0, 10)
  const inDays = (n) => new Date(Date.now() + n * 86_400_000).toISOString().slice(0, 10)

  /** One idea, shared; answers its intake task's id and its own. */
  async function pitch(writer, body) {
    const { id } = await writer.must("POST", "/api/v1/ideas", body)
    const { task } = await writer.must("POST", `/api/v1/ideas/${id}/share`, {})
    return { id, task }
  }
  /** Lena adopts it and tests it: it waits for Gate 1. */
  async function select(idea, { litmus }) {
    await lena.must("POST", `/api/v1/tasks/${idea.task}/assign`, { assignee: "lena" })
    await lena.must("POST", `/api/v1/intake/${idea.task}/selection`, {})
    await lena.must("POST", `/api/v1/ideas/${idea.id}/litmus-tests`, { date: today, summary: litmus, recommendations: [] })
  }
  /** Both gates say yes: it waits for the Editor and the Science Lead. */
  async function evaluate(idea, { findings, project }) {
    await lena.must("POST", `/api/v1/intake/${idea.task}/gate1`, { value: "yes" })
    await lena.must("PUT", `/api/v1/ideas/${idea.id}/pre-research`, { date: today, findings })
    const crew = [["nora", "reporter"], ["david", "data-scientist"], ["ingrid", "domain-expert"], ["emil", "editor"], ["paula", "member"]]
    await lena.must("POST", `/api/v1/intake/${idea.task}/gate2`, {
      picked: "accept",
      proposal: { ...project, lead: "lena", crew: crew.map(([actor, role]) => ({ actor, role })), review_due: inDays(60), publication_due: inDays(90) },
    })
  }
  /** Both approve the dossier as it stands: the project exists. */
  async function promote(idea) {
    let project
    for (const [who, lane] of [[emil, "editorial/editor"], [sofia, "editorial/science-lead"]]) {
      const { approvals, revision } = await who.must("GET", `/api/v1/intake/${idea.task}`)
      const row = approvals.find((a) => a.lane === lane && a.subject_revision === revision)
      project = (await who.must("POST", `/api/v1/approvals/${row.id}/decide`, { verdict: "approve", revision })).promoted_to
    }
    await lena.must("POST", `/api/v1/projects/${project}/stage`, { stage: "research" })
    return project
  }
  /** Submits a version of a deliverable and has these people sign it. */
  async function submit(project, name, who, version, signers = []) {
    const { deliverables } = await who.must("GET", `/api/v1/projects/${project}/stage`)
    const { deliverable } = deliverables.find((d) => d.name === name)
    const url = `https://example.org/${project}/${deliverable}/${encodeURIComponent(version.ref)}`
    await who.must("POST", `/api/v1/deliverables/${deliverable}/versions`, { url, ...version })
    for (const [signer, lane] of signers) {
      const gate = await signer.must("GET", `/api/v1/deliverables/${deliverable}/publish-gate`)
      const row = gate.sign_offs.find((a) => a.lane === lane)
      await signer.must("POST", `/api/v1/approvals/${row.id}/decide`, { verdict: "approve", revision: row.subject_revision })
    }
    return deliverable
  }
  const live = (id, who) => who.must("POST", `/api/v1/deliverables/${id}/report`, { state: "published", note: "" })
  const commit = (seed) => seed.repeat(40).slice(0, 40)

  // 1. Waits for somebody to adopt it
  await pitch(nora, {
    title: "Are cod getting smaller in the North Sea?",
    body: "Fishers say the cod they land today are smaller than twenty years ago. Survey data on length and age goes back to the 1980s, so we can check.",
    type: "story-pitch",
    story_type: "data-story",
  })
  // Nora's own draft: nobody else sees it
  await nora.must("POST", "/api/v1/ideas", {
    title: "What happens to old wind turbine blades?",
    body: "Still collecting sources. The first large wind farms are being taken down now.",
    type: "story-pitch",
    story_type: "short-story",
  })
  // 2. Waits for Lena's answer at Gate 1
  const tides = await pitch(ben, {
    title: "Which harbours flood more often than their tide tables say?",
    body: "Tide gauges publish hourly readings. Compare them with the predicted tides for the last ten years.",
    type: "general",
    story_type: "",
  })
  await select(tides, { litmus: "Harbour towns plan with these tables. The readings are open, and nobody has compared them across countries." })
  // 3. Waits for the Editor and the Science Lead
  const clinics = await pitch(nora, {
    title: "Do evening clinics shorten hospital waiting times?",
    body: "Several regions opened clinics in the evening. Waiting times are published every month, before and after.",
    type: "story-pitch",
    story_type: "data-story",
  })
  await select(clinics, { litmus: "Many people wait. Regions started at different times, so we can compare them fairly." })
  await evaluate(clinics, {
    findings: ["Monthly waiting times exist for 41 hospitals since 2015.", "Waits fell in 7 of the 9 regions with evening clinics."],
    project: { key: "CLINIC", name: "Evening clinics and waiting times" },
  })
  // 4. A project in Research: the methodology waits for two sign-offs
  const heat = await pitch(nora, {
    title: "How much cooler are streets with trees?",
    body: "Ten cities publish street temperatures. Tree cover maps are open too.",
    type: "story-pitch",
    story_type: "data-story",
  })
  await select(heat, { litmus: "Heat kills in cities, and streets can be changed. The data is open." })
  await evaluate(heat, {
    findings: ["Shaded streets are 3 to 5 degrees cooler on the hottest days in two test cities."],
    project: { key: "HEAT", name: "City heat and tree cover" },
  })
  const heatProject = await promote(heat)
  await submit(heatProject, "Dataset / data product", david, { ref: "2026-summer", note: "Street temperatures and tree cover for ten cities." })
  await submit(heatProject, "Reproducible analysis", david, { ref: commit("4e1f"), note: "First full run." }, [[ben, "analysis/peer"]])
  await submit(heatProject, "Methodology", david, { ref: "draft 1", note: "How the streets were picked and compared." })
  // The analysis Ben approved used the first dataset: David or Lena says what the second one means for it, then Ben answers
  await submit(heatProject, "Dataset / data product", david, { ref: "2026-summer-2", note: "Oslo had two broken sensors. Their readings are out." })
  for (const title of ["Collect summer temperature readings for ten cities", "Match readings with tree cover maps", "Write the first draft of the report"]) {
    await lena.may("POST", "/api/v1/tasks", { project: heatProject, title, kind: "chore", priority: "medium" })
  }
  // 5. A project in Story: one sign-off is missing before the story may go out
  const rent = await pitch(nora, {
    title: "Why does rent rise faster near new train stations?",
    body: "Rents are registered by postcode. Eleven stations opened in the last ten years.",
    type: "story-pitch",
    story_type: "data-story",
  })
  await select(rent, { litmus: "Rent is the largest cost for most tenants. The register is open." })
  await evaluate(rent, {
    findings: ["Rent rose 1.8 times faster within a kilometre of a new station."],
    project: { key: "RENT", name: "Rent near new stations" },
  })
  const rentProject = await promote(rent)
  const dataset = await submit(rentProject, "Dataset / data product", david, { ref: "2026-10" })
  const analysis = await submit(rentProject, "Reproducible analysis", david, { ref: commit("9c2b") }, [[ben, "analysis/peer"]])
  const method = await submit(rentProject, "Methodology", david, { ref: "final" }, [[sofia, "methodology/science-lead"], [ingrid, "methodology/domain-expert"]])
  await lena.must("POST", `/api/v1/projects/${rentProject}/stage`, { stage: "report" })
  const report = await submit(rentProject, "Scientific report", david, { ref: "final" }, [[ben, "report/buddy"], [ingrid, "report/expert"], [nora, "report/journalist"]])
  await lena.must("POST", `/api/v1/projects/${rentProject}/stage`, { stage: "story" })
  for (const id of [dataset, analysis, method, report]) await live(id, david)
  await submit(rentProject, "Story + social", nora, { ref: "draft 3", note: "The story and four posts." }, [
    [emil, "story/editor"],
    [ingrid, "story/expert"],
    [david, "story/data-scientist"],
  ])
}
