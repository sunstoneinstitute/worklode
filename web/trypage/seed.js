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
  for (const { username } of personas) await as(username)

  const nora = await as("nora")
  const fish = await nora.must("POST", "/api/v1/ideas", {
    title: "Are cod getting smaller in the North Sea?",
    body: "Fishers say the cod they land today are smaller than twenty years ago. Survey data on length and age goes back to the 1980s, so we can check.",
    type: "story-pitch",
    story_type: "data-story",
  })
  await nora.must("POST", `/api/v1/ideas/${fish.id}/share`, {})
  await nora.must("POST", "/api/v1/ideas", {
    title: "What happens to old wind turbine blades?",
    body: "Still collecting sources. The first large wind farms are being taken down now.",
    type: "story-pitch",
    story_type: "short-story",
  })
  const ben = await as("ben")
  const tides = await ben.must("POST", "/api/v1/ideas", {
    title: "Which harbours flood more often than their tide tables say?",
    body: "Tide gauges publish hourly readings. Compare them with the predicted tides for the last ten years.",
    type: "general",
    story_type: "",
  })
  await ben.must("POST", `/api/v1/ideas/${tides.id}/share`, {})

  const admin = await as("admin")
  await admin.may("POST", "/api/v1/projects", { id: "city-heat", key: "HEAT", name: "City heat and tree cover" })
  for (const [actor, role, lead = false] of [
    ["lena", "member", true],
    ["nora", "reporter"],
    ["david", "data-scientist"],
    ["ingrid", "domain-expert"],
  ]) {
    await admin.may("POST", "/api/v1/projects/city-heat/participants", { actor, role, lead })
  }
  const lena = await as("lena")
  for (const title of [
    "Collect summer temperature readings for ten cities",
    "Match readings with tree cover maps",
    "Write the first draft of the story",
  ]) {
    await lena.may("POST", "/api/v1/tasks", { project: "city-heat", title, kind: "chore", priority: "medium" })
  }
}
