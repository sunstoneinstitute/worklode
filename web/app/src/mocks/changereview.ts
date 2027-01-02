import designDiff from "./fixtures/change-design.diff?raw"
import serverDiff from "./fixtures/change-server.diff?raw"
import type { Review, ReviewThread } from "./db"

// Dummy change reviews (WL-REQ-1775): WL-61's change in two repositories with
// open findings, and one pull request no task names that needs a person.

const ago = (hours: number) => new Date(Date.now() - hours * 3_600_000).toISOString()

/** What GET /api/v1/reviews/{id}/diff answers, by "<repo>#<number>" */
export type MockDiff = { head_sha: string; diff: string }

const SERVER = {
  repo: "sunstoneinstitute/worklode", number: 1251, head_sha: "d6521ef6602f20bcc1622953f097a7d30df6e74a", base_ref: "main",
  title: "Bind a verdict to the commits it read (WL-61)", url: "https://github.com/sunstoneinstitute/worklode/pull/1251", author: "ada",
}
const DESIGN = {
  repo: "sunstoneinstitute/worklode-design", number: 88, head_sha: "29f6aa1338899214fbdb9ef694663050e5913b01", base_ref: "main",
  title: "Show whether a change may merge (WL-61)", url: "https://github.com/sunstoneinstitute/worklode-design/pull/88", author: "ada", draft: true,
}
const LONE = {
  repo: "sunstoneinstitute/worklode", number: 1249, head_sha: "8ee8a04ccc5b2f7c40f7b1c1a1d3f7d9d0d1a2b3", base_ref: "main",
  title: "Hold a verdict's commits in their own table", url: "https://github.com/sunstoneinstitute/worklode/pull/1249", author: "bob",
}
const head = ({ repo, number, head_sha, base_ref }: typeof SERVER) => ({ repo, number, head_sha, base_ref })

export function changeDiffs(): Record<string, MockDiff> {
  return {
    [`${SERVER.repo}#${SERVER.number}`]: { head_sha: SERVER.head_sha, diff: serverDiff },
    [`${DESIGN.repo}#${DESIGN.number}`]: { head_sha: DESIGN.head_sha, diff: designDiff },
    [`${LONE.repo}#${LONE.number}`]: { head_sha: LONE.head_sha, diff: serverDiff.slice(0, serverDiff.indexOf("diff --git a/docs/images")) },
  }
}

let messages = 100
function thread(id: number, intent: string, hours: number, anchor: { path: string; line: number; anchor_text: string; side?: string }, ...bodies: [string, string][]): ReviewThread {
  return {
    id, review: 3, intent, status: "open", author: bodies[0][0], created_at: ago(hours),
    anchor: { repo: SERVER.repo, side: "additions", blob_sha: "b1c956b", ...anchor },
    messages: bodies.map(([author, body], i) => ({ id: messages++, thread: id, seq: i + 1, author, role: author === "ada" ? "author" : "reviewer", body, created_at: ago(hours - i) })),
  }
}

export function changeReviews(): Review[] {
  const reviewer = "worklode-reviewer"
  return [
    {
      id: 3, subject: "change", task: "WL-61", project: "p1", subject_ref: "WL-61", subject_title: "Bind a verdict to the commits it read", subject_url: "/tasks/WL-61", state: "changes_requested", base_ref: SERVER.head_sha, round: 2, opened_by: "worklode", opened_at: ago(26), reviewers: [reviewer, "stig"],
      pulls: [SERVER, DESIGN],
      gate: {
        // As the server says it: no reasons for a person until it waits for one
        mode: "enforce", state: "rejected", summary: "2 change requests are open",
      },
      rounds: [
        { review: 3, round: 1, actor: reviewer, client: "agent", base_ref: "1111111", verdict: "changes_requested", overall_note: "The heads are compared after the round is written, so a stale verdict is stored.", submitted_at: ago(20), heads: [{ ...head(SERVER), head_sha: "1111111111111111111111111111111111111111" }] },
        { review: 3, round: 2, actor: reviewer, client: "agent", base_ref: SERVER.head_sha, verdict: "changes_requested", submitted_at: ago(2), needs_person: ["It adds a migration: deploy/base/migrations/0142_review-heads.up.sql", "It changes the gate itself: internal/review/gate.go"], heads: [head(SERVER), head(DESIGN)], overall_note: "The comparison now runs first, which settles my earlier request. Two problems are left: `ResolveThread` fails in silence, and two people who disagree get a random answer." },
      ],
      threads: [
        thread(31, "note", 2, { path: "deploy/base/migrations/0142_review-heads.down.sql", line: 1, anchor_text: "DROP TABLE review_round_heads;" }, [reviewer, "The file has no newline at its end. The other migrations have one."]),
        thread(32, "change_request", 2, { path: "internal/store/reviewrounds.go", line: 66, anchor_text: '\t\tResolveThread(tx, now, id, actorID, "resolved", eventID)' },
          [reviewer, "**The error from `ResolveThread` is dropped**\n\nA thread of another review, or one that is already settled, is skipped in silence, and the approval below then counts.\n\n```go\nif _, err := ResolveThread(tx, now, id, actorID, \"resolved\", eventID); err != nil {\n\treturn nil, err\n}\n```"],
          ["ada", "Right. I will also check that the thread belongs to this review."]),
        thread(33, "change_request", 2, { path: "internal/review/gate.go", line: 35, anchor_text: "\tfor actor, r := range counting {" }, [reviewer, "**Two people who disagree get a random answer**\n\nGo walks a map in random order. Look for a rejection first, then for an approval.\n\nWhat goes wrong: one person approves and another requests changes, and the gate answers `approved` or `rejected` by chance."]),
        thread(34, "question", 1, { path: "deploy/base/migrations/0142_review-heads.up.sql", line: 10, anchor_text: "    FOREIGN KEY (review_id, round) REFERENCES review_rounds (review_id, round) ON DELETE CASCADE" }, ["stig", "Do we ever delete a round? If not, is the cascade needed?"]),
        thread(35, "note", 2, { path: "internal/store/reviewrounds.go", line: 212, anchor_text: "func checkNotSelfApproval(tx *sql.Tx, taskID, actorID string) error {" }, [reviewer, "This check still runs before the heads are compared, so a lease holder learns nothing about a stale page. That is fine."]),
        { ...thread(36, "change_request", 20, { path: "internal/store/reviewrounds.go", line: 60, anchor_text: '\tif rev.Subject == "change" {' }, [reviewer, "Compare the heads before anything is written."]), status: "resolved", resolved_by: reviewer, resolved_at: ago(2) },
        { ...thread(37, "note", 20, { path: "internal/review/gate.go", line: 90, anchor_text: "func latest(rounds []model.ReviewRound) model.ReviewRound {" }, [reviewer, "`latest` has no caller."]), status: "obsolete" },
      ],
    },
    {
      id: 4, subject: "change", pr_repo: LONE.repo, pr_number: LONE.number, project: "p1", subject_ref: `${LONE.repo}#${LONE.number}`, subject_title: LONE.title, subject_url: LONE.url, state: "open", base_ref: LONE.head_sha, round: 1, opened_by: "worklode", opened_at: ago(5), reviewers: [reviewer],
      pulls: [LONE],
      gate: { mode: "advisory", state: "needs_person", summary: "Approved by worklode-reviewer. A person must approve too: It adds a migration: deploy/base/migrations/0142_review-heads.up.sql", needs_person: ["It adds a migration: deploy/base/migrations/0142_review-heads.up.sql"] },
      rounds: [{ review: 4, round: 1, actor: reviewer, client: "agent", base_ref: LONE.head_sha, verdict: "approved", overall_note: "The table is new and nothing reads it yet.", submitted_at: ago(4), heads: [head(LONE)], needs_person: ["It adds a migration: deploy/base/migrations/0142_review-heads.up.sql"] }],
      threads: [],
    },
  ]
}
