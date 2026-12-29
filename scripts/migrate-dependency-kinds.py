#!/usr/bin/env python3
"""Move an instance's dependsOn and blockedBy rows to the dependency kinds.

The one-off data migration of WL-REQ-1907. It writes through the API, so every
change is an event, and it is a dry run unless given --apply:

    LODE_SERVER=https://... LODE_TOKEN=wl_... scripts/migrate-dependency-kinds.py
    LODE_SERVER=https://... LODE_TOKEN=wl_... scripts/migrate-dependency-kinds.py --apply

LODE_SERVER and LODE_TOKEN are the variables the lode CLI reads. Both must be
set: the script never falls back to the CLI's config file or keychain.

The server must already run WL-1551. An older one does not know the
buildDependsOn key of a plan's task declarations: it refuses the rename on a
plan that has minted tasks, and stores it unread on one that has not.

It prints one line per action and a count per action. Rows it cannot move are
listed and left:

    restate   the plan ordering has no tasks to carry it yet (a draft plan)
    stuck     the later plan is executed, superseded or withdrawn, and the
              server refuses to change its edges
    conflict  the plan was edited while the script ran, or a declaration
              already has buildDependsOn beside blockedBy
    old key   an accepted plan, which keeps blockedBy until its next edit

A refused request is printed with the server's answer, the old row it was for
is kept, and the run goes on with the next item. The script exits 1 after a
refusal or a conflict. Running it again continues from what is stored.
"""

import argparse
import collections
import contextlib
import json
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request

# Plan statuses whose edges the server refuses to change.
SETTLED = ("executed", "superseded", "withdrawn")

NUMBER = r"(?:\d+(?:\.\d+)*[a-z]?\.?[ \t]+)?"
TASKS_HEADING = re.compile(r"##[ \t]+" + NUMBER + r"Tasks[ \t]*(?:\{#[^}]*\})?[ \t]*$")
TASK_HEADING = re.compile(r"###[ \t]+" + NUMBER + r"Task[ \t]+\d+\b")
FENCE = re.compile(r"[ \t]*(`{3,}(?=[^`]*$)|~{3,})(.*)$")
# A key at the start of a line, or inside a flow mapping.
OLD_KEY = re.compile(r"""(^[ \t]*|[{,][ \t]*)(["']?)blockedBy(?=\2[ \t]*:)""")
NEW_KEY = re.compile(r"""(?:^[ \t]*|[{,][ \t]*)["']?buildDependsOn["']?[ \t]*:""")


class Refused(Exception):
    """A request the server did not carry out."""


def http(method, path, body=None):
    """Send one request and return (status, decoded body). Tests replace this."""
    req = urllib.request.Request(
        os.environ["LODE_SERVER"].rstrip("/") + path, method=method,
        data=None if body is None else json.dumps(body).encode(),
        headers={"Authorization": "Bearer " + os.environ["LODE_TOKEN"],
                 "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            raw = resp.read()
            return resp.status, json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode(errors="replace")


def call(method, path, body=None):
    status, answer = http(method, path, body)
    exists = status == 409 and method in ("POST", "PUT")
    if not exists and not 200 <= status < 300:
        raise Refused(f"{method} {path}: {status} {answer}")
    return status, answer


def get(path, **query):
    query = {k: v for k, v in query.items() if v}
    return call("GET", path + ("?" + urllib.parse.urlencode(query) if query else ""))[1]


def rename_key(body):
    """Rename blockedBy to buildDependsOn in the yaml fence each task
    declaration opens with (WL-REQ-173), and nowhere else. Returns the new body
    and whether a declaration already has both keys."""
    lines = body.split("\n")
    marker = None      # the open fence's marker
    declaration = False  # this fence is a task declaration's
    in_tasks = False
    opening = False    # only blank lines since a task heading
    first = 0
    both = False
    for i, raw in enumerate(lines):
        line = raw.rstrip("\r")
        if marker:
            rest = line.strip()
            if len(rest) >= len(marker) and not rest.strip(marker[0]):
                if declaration:
                    fence = lines[first:i]
                    new = [OLD_KEY.sub(r"\1\2buildDependsOn", s) for s in fence]
                    if new != fence:
                        both = both or any(NEW_KEY.search(s) for s in fence)
                        lines[first:i] = new
                marker = None
            continue
        m = FENCE.match(line)
        if m:
            marker = m.group(1)
            declaration = opening and m.group(2).strip() == "yaml"
            first = i + 1
            opening = False
        elif re.match(r"##[ \t]", line):
            in_tasks = bool(TASKS_HEADING.match(line))
            opening = False
        elif in_tasks and TASK_HEADING.match(line):
            opening = True
        elif line.strip():
            opening = False
    return "\n".join(lines), both


class Migration:
    def __init__(self, apply, project):
        self.apply = apply
        self.project = project
        self.counts = collections.Counter()

    def say(self, action, what):
        self.counts[action] += 1
        print(f"{action}: {what}", flush=True)

    @contextlib.contextmanager
    def reporting(self):
        """Report a refusal inside the block and go on after it."""
        try:
            yield
        except Refused as e:
            self.say("refused", e)

    def write(self, method, path, body):
        if self.apply:
            return call(method, path, body)[0]
        return None

    def rows(self, path, key, **query):
        """Rows of a list, live then deleted: a deleted task's or plan's rows
        are stored too, and the schema migration refuses while any is left."""
        for deleted in ("", "true"):
            yield from get(path, project=self.project, deleted=deleted, **query)[key] or []

    def dependencies(self, task):
        """The task's outgoing edges as {(to, type): source}."""
        out = get(f"/api/v1/tasks/{task}")["edges"]["out"] or []
        return {(e["to"], e["type"]): e["source"] for e in out}

    def build_edges(self, task, targets):
        """Make task buildDependsOn every target with an edge that no
        recompute removes. Returns the targets it holds such an edge to and
        the task's edges as they then stand; a refused target is reported."""
        path = f"/api/v1/tasks/{task}/edges"
        have = self.dependencies(task)
        held = set()
        for to in targets:
            source = have.get((to, "buildDependsOn"))
            if source and source != "derived":
                self.say("skip (exists)", f"{task} buildDependsOn {to}")
                held.add(to)
                continue
            edge = {"to": to, "type": "buildDependsOn"}
            with self.reporting():
                if source:
                    # A derived row goes away with the rule edge it came from,
                    # so it cannot stand in for the row a person wrote.
                    self.write("DELETE", path, edge)
                self.write("POST", path, edge)
                self.say("add", f"{task} buildDependsOn {to}")
                held.add(to)
        if self.apply:
            have = self.dependencies(task)
            for to in sorted(held):
                if have.get((to, "buildDependsOn"), "derived") == "derived":
                    held.remove(to)
                    self.say("refused", f"{task} has no stored buildDependsOn edge to {to}; the old row is kept")
        return held, have

    def task_edges(self):
        for task in list(self.rows("/api/v1/tasks", "tasks", detail="true")):
            targets = [e["to"] for e in task["edges"]["out"] or [] if e["type"] == "dependsOn"]
            if targets:
                with self.reporting():
                    self.move_task(task["id"], targets)

    def move_task(self, task, targets):
        held, have = self.build_edges(task, targets)
        for to in targets:
            # DELETE dependsOn falls back to the new row when the old one is
            # gone, so it is sent only for an old row just seen.
            if to in held and (to, "dependsOn") in have:
                with self.reporting():
                    self.write("DELETE", f"/api/v1/tasks/{task}/edges", {"to": to, "type": "dependsOn"})
                    self.say("delete", f"{task} dependsOn {to}")

    def plan_tasks(self, plan_id):
        return get("/api/v1/tasks", plan_doc=plan_id)["tasks"] or []

    def plan_edge(self, plan, edge):
        to = str(edge["to_doc"] or edge["to_external"])
        if edge["to_doc"] and edge["to_number"]:
            to = f"{edge['to_key']}-{edge['to_kind'].upper()}-{edge['to_number']}"
        row = f"{plan['ref']} blockedBy {to}"
        if plan["status"] in SETTLED:
            self.say("stuck", f"{row} (later plan is {plan['status']}, its edges no longer change)")
            return
        if not edge["to_doc"]:
            self.say("restate", f"{row} (names no plan on this instance)")
            return
        # A deleted plan holds nothing, whatever its tasks say (WL-REQ-117).
        blockers = []
        if not edge.get("to_deleted"):
            if edge["to_status"] == "draft":
                self.say("restate", f"{row} (earlier plan is a draft and has no tasks)")
                return
            blockers = [t["id"] for t in self.plan_tasks(edge["to_doc"]) if not t["closed"]]
        if blockers:
            waiting = self.plan_tasks(plan["id"])
            if not waiting:
                self.say("restate", f"{row} (later plan has no tasks, earlier plan has open ones)")
                return
            held = [self.build_edges(task["id"], blockers)[0] for task in waiting]
            if any(h != set(blockers) for h in held):
                return  # reported above; the ordering row still holds the plan
        self.write("DELETE", f"/api/v1/docs/{plan['id']}/edges", {
            "type": "blockedBy", "from_anchor": edge["from_anchor"],
            "to": to + ("#" + edge["to_anchor"] if edge["to_anchor"] else "")})
        self.say("delete", row)

    def plan_key(self, plan):
        body, both = rename_key(plan["body"])
        if body == plan["body"]:
            return
        if plan["status"] == "accepted":
            self.say("old key", plan["ref"])
        elif both:
            self.say("conflict", f"{plan['ref']} (a task declaration has both blockedBy and buildDependsOn)")
        elif self.write("PUT", f"/api/v1/docs/{plan['id']}/body",
                        {"body": body, "if_version": plan["version"]}) == 409:
            self.say("conflict", f"{plan['ref']} (edited while this ran, run again)")
        else:
            self.say("rename", f"{plan['ref']} blockedBy -> buildDependsOn")

    def plans(self):
        plans = list(self.rows("/api/v1/docs", "docs", kind="plan"))
        for row in plans:
            with self.reporting():
                self.move_plan(row["id"])

    def move_plan(self, plan_id):
        plan = get(f"/api/v1/docs/{plan_id}")
        ordering = [e for e in plan["edges"] or [] if e["type"] == "blockedBy"]
        for edge in ordering:
            with self.reporting():
                self.plan_edge(plan, edge)
        if plan["status"] not in ("draft", "stale", "accepted"):
            return
        if ordering and self.apply:
            # Dropping an edge moves the plan to its next version.
            plan = get(f"/api/v1/docs/{plan_id}")
        self.plan_key(plan)

    def run(self):
        with self.reporting():
            if self.project and self.project not in [p["id"] for p in get("/api/v1/projects")["projects"] or []]:
                raise Refused(f"no project {self.project!r} that this token sees")
            self.task_edges()
            self.plans()
        total = ", ".join(f"{n} {action}" for action, n in sorted(self.counts.items()))
        print(("applied: " if self.apply else "dry run: ") + (total or "nothing to do"))
        return 1 if self.counts["refused"] or self.counts["conflict"] else 0


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--apply", action="store_true", help="write the changes (default: dry run)")
    parser.add_argument("--project", default="", help="only this project id (default: every project the token sees)")
    args = parser.parse_args(argv)
    for name in ("LODE_SERVER", "LODE_TOKEN"):
        if not os.environ.get(name):
            parser.error(f"{name} is not set")
    return Migration(args.apply, args.project).run()


if __name__ == "__main__":
    sys.exit(main())
