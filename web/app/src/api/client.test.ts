import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import { server } from "@/mocks/node"
import { api } from "./client"
import { pageSession } from "./session"

describe("api", () => {
  it("a write carries the page header and a JSON content type", async () => {
    let seen: { xRequestedWith: string | null; contentType: string | null } | undefined
    server.use(
      http.post("/api/v1/projects", ({ request }) => {
        seen = {
          xRequestedWith: request.headers.get("X-Requested-With"),
          contentType: request.headers.get("Content-Type"),
        }
        return HttpResponse.json({ id: "p1" }, { status: 201 })
      }),
    )
    await api.POST("/api/v1/projects", { body: { name: "Test" } })
    expect(seen).toEqual({ xRequestedWith: "lode-web", contentType: "application/json" })
  })

  it("a GET carries neither header", async () => {
    let seen: { xRequestedWith: string | null; contentType: string | null } | undefined
    server.use(
      http.get("/api/v1/projects", ({ request }) => {
        seen = {
          xRequestedWith: request.headers.get("X-Requested-With"),
          contentType: request.headers.get("Content-Type"),
        }
        return HttpResponse.json([])
      }),
    )
    await api.GET("/api/v1/projects")
    expect(seen).toEqual({ xRequestedWith: null, contentType: null })
  })

  it("names who the page was loaded for in every request but the one that asks who is signed in", async () => {
    const named: (string | null)[] = []
    server.use(
      http.all("/api/v1/*", ({ request }) => {
        named.push(request.headers.get("X-Lode-Actor"))
        return HttpResponse.json(new URL(request.url).pathname === "/api/v1/whoami" ? { id: "åse:2" } : {})
      }),
    )
    await api.GET("/api/v1/projects")
    await api.GET("/api/v1/whoami")
    await api.GET("/api/v1/projects")
    await api.POST("/api/v1/projects", { body: { name: "Test" } })
    await api.GET("/api/v1/whoami")
    expect(named).toEqual([null, null, "%C3%A5se%3A2", "%C3%A5se%3A2", null])
  })

  it("deletes every draft in the browser each time a request is answered with a 401", async () => {
    const drafts = () => {
      for (const who of ["ada", "zoe"]) localStorage.setItem(`worklode:v1:draft:${who}:idea`, "{}")
      localStorage.setItem("worklode.theme", "dark")
    }
    pageSession.isFor("ada")
    server.use(http.all("/api/v1/*", () => HttpResponse.json({ error: "unauthorized" }, { status: 401 })))
    for (const path of ["/api/v1/projects", "/api/v1/whoami", "/api/v1/whoami"] as const) {
      drafts()
      await api.GET(path)
      expect(Object.keys(localStorage)).toEqual(["worklode.theme"])
    }
    localStorage.clear()
  })

  it("does not take the answer to a request that anyone may make for the end of being signed out", async () => {
    pageSession.isFor("ada")
    pageSession.refused(pageSession.sends())
    server.use(http.delete("/api/v1/locks/rule/7", () => new HttpResponse(null, { status: 204 })))
    await api.DELETE("/api/v1/locks/{kind}/{id}", { params: { path: { kind: "rule", id: "7" }, query: { session: "s" } } })
    expect(pageSession.lasts()).toBe(false)
  })

  it("names nobody on an instance without sign-in", async () => {
    pageSession.isFor("")
    server.use(http.get("/api/v1/projects", ({ request }) => HttpResponse.json({ projects: [{ name: String(request.headers.has("X-Lode-Actor")) }] })))
    expect((await api.GET("/api/v1/projects")).data).toEqual({ projects: [{ name: "false" }] })
  })

  // openapi-fetch gives no error for the first, and "" for the second
  it.each<{ answer: string; body: string | null; headers?: Record<string, string> }>([
    { answer: "nothing", body: null, headers: { "Content-Length": "0" } },
    { answer: "an empty body", body: "" },
    { answer: "a proxy's page", body: "<html><h1>502 Bad Gateway</h1></html>", headers: { "Content-Type": "text/html" } },
  ])("a write answered with an error status and $answer has failed, in words", async ({ body, headers }) => {
    server.use(http.post("/api/v1/projects", () => new HttpResponse(body, { status: 502, headers })))
    const { data, error, response } = await api.POST("/api/v1/projects", { body: { name: "Test" } })
    expect(data).toBeUndefined()
    expect(response.status).toBe(502)
    expect(error).toEqual({ error: "The server could not finish this (error 502), so it is not known whether it was recorded." })
  })

  it.each([
    ["internal error", "The server could not finish this (error 500), so it is not known whether it was recorded."],
    ["github could not be reached", "Github could not be reached. It is not known whether this was recorded."],
  ])("a write that the server failed at with “%s” is not called refused", async (said, sentence) => {
    server.use(http.post("/api/v1/projects", () => HttpResponse.json({ error: said }, { status: 500 })))
    const { error } = await api.POST("/api/v1/projects", { body: { name: "Test" } })
    expect(error).toEqual({ error: sentence })
  })

  it("a write without a session was not recorded", async () => {
    server.use(http.post("/api/v1/projects", () => HttpResponse.json({ error: "unauthorized" }, { status: 401 })))
    const { error } = await api.POST("/api/v1/projects", { body: { name: "Test" } })
    expect(error).toEqual({ error: "Your session has ended, so nothing was recorded." })
  })

  it("a read that the server failed at says so and no more", async () => {
    server.use(http.get("/api/v1/projects", () => new HttpResponse(null, { status: 502 })))
    const { error } = await api.GET("/api/v1/projects")
    expect(error).toEqual({ error: "The server cannot answer now (error 502). Try again in a moment." })
  })

  it("a write that got no answer has failed, in words", async () => {
    server.use(http.post("/api/v1/projects", () => HttpResponse.error()))
    await expect(api.POST("/api/v1/projects", { body: { name: "Test" } })).rejects.toThrow("The server did not answer, so it is not known whether this was recorded.")
  })

  it("a request the page called off stays as it is", async () => {
    const off = new AbortController()
    off.abort()
    await expect(api.GET("/api/v1/projects", { signal: off.signal })).rejects.toHaveProperty("name", "AbortError")
  })

  it("keeps what the server said about a refusal", async () => {
    const said = { error: "a name is taken", fields: { name: "taken" } }
    server.use(http.post("/api/v1/projects", () => HttpResponse.json(said, { status: 409 })))
    const { error, response } = await api.POST("/api/v1/projects", { body: { name: "Test" } })
    expect(error).toEqual(said)
    expect(response.status).toBe(409)
  })

  it.each([
    [401, "You are signed out. Load the page again to sign in."],
    [403, "You are not allowed to do this."],
    [404, "The server does not have this."],
    [413, "This is too large to send."],
    [429, "The server is busy. Try again in a moment."],
    [418, "The server refused this without a reason (error 418)."],
  ])("a %i without words reads as a sentence", async (status, sentence) => {
    server.use(http.get("/api/v1/projects", () => new HttpResponse(null, { status })))
    const { error } = await api.GET("/api/v1/projects")
    expect(error).toEqual({ error: sentence })
  })
})
