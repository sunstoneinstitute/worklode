#!/usr/bin/env python3
"""Hermetic tests for scripts/migrate-dependency-kinds.py.

`http`, the one place the script talks to a server, is replaced by FakeServer,
which holds rows in the wire shapes of internal/model and follows the edge
handlers in internal/api: a second row of a kind is a 409, DELETE dependsOn
falls back to the buildDependsOn row, dropping an ordering works on a plan in
any state and moves no version, and an edit of a plan's body moves it.
"""

import contextlib
import importlib.util
import io
import os
import re
import sys
import unittest
from pathlib import Path
from unittest import mock
from urllib.parse import parse_qs, urlsplit

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location(
    "migrate_dependency_kinds", Path(__file__).resolve().parent / "migrate-dependency-kinds.py")
migrate = importlib.util.module_from_spec(spec)
spec.loader.exec_module(migrate)

BODY = """Prose naming blockedBy: [1].

## Goals

### Task 9 — Not a declaration

```yaml
blockedBy: [1]
```

## Tasks

### Task 1 — First

```yaml
kind: feature
```

Body says blockedBy: [2].

```yaml
blockedBy: [7]
```

### Task 2 — Second

~~~yaml
kind: feature
blockedBy: [1]  # after the first
~~~

### Task 3 — Third

```yaml
{kind: chore, blockedBy: [1, 2]}
```
"""
RENAMED = BODY.replace("blockedBy: [1]  #", "buildDependsOn: [1]  #").replace(
    "chore, blockedBy", "chore, buildDependsOn")


class FakeServer:
    def __init__(self):
        self.tasks, self.edges, self.docs, self.orders = {}, {}, {}, []
        self.writes = []
        self.on_put = None

    def task(self, tid, plan=0, closed=False, deleted=False):
        self.tasks[tid] = {"id": tid, "plan_doc": plan, "closed": closed, "deleted": deleted}

    def plan(self, doc_id, status, body="No tasks.\n", deleted=False):
        self.docs[doc_id] = {"id": doc_id, "number": doc_id, "ref": f"WL-PLAN-{doc_id}", "status": status,
                             "version": 1, "body": body, "deleted": deleted}

    def out(self, tid):
        # An empty Go slice arrives as null.
        return [{"to": to, "type": typ, "source": src}
                for (frm, to, typ), src in self.edges.items() if frm == tid] or None

    def doc(self, d):
        edges = [{"type": "blockedBy", "from_anchor": "", "to_doc": e, "to_anchor": "", "to_external": "",
                  "to_slug": "s", "to_kind": "plan", "to_number": self.docs[e]["number"], "to_key": "WL", "to_status": self.docs[e]["status"],
                  "to_deleted": self.docs[e]["deleted"]}
                 for later, e in self.orders if later == d["id"]]
        return {**d, "edges": edges or None}

    def __call__(self, method, path, body=None):
        url = urlsplit(path)
        q = {k: v[0] for k, v in parse_qs(url.query).items()}
        parts = url.path.removeprefix("/api/v1/").split("/")
        if method != "GET":
            self.writes.append((method, url.path, body))
        deleted = q.get("deleted") == "true"
        if parts == ["projects"]:
            return 200, {"projects": [{"id": "p"}]}
        if parts == ["tasks"]:
            return 200, {"tasks": [{**t, "edges": {"out": self.out(t["id"])}} for t in self.tasks.values()
                                   if t["deleted"] == deleted
                                   and t["plan_doc"] == int(q.get("plan_doc", t["plan_doc"]))]}
        if parts == ["docs"]:
            return 200, {"docs": [{**d, "body": ""} for d in self.docs.values() if d["deleted"] == deleted] or None}
        if parts[0] == "tasks" and method == "GET":
            return 200, {**self.tasks[parts[1]], "edges": {"out": self.out(parts[1])}}
        if parts[0] == "tasks":
            key = (parts[1], body["to"], body["type"])
            if method == "POST":
                if key in self.edges:
                    return 409, "exists"
                if (body["to"], parts[1], "buildDependsOn") in self.edges:
                    return 422, "cycle"
                self.edges[key] = "manual"
                return 201, {}
            for typ in [body["type"]] + ["buildDependsOn"] * (body["type"] == "dependsOn"):
                if self.edges.pop((parts[1], body["to"], typ), None):
                    return 204, None
            return 404, "not found"
        d = self.docs[int(parts[1])]
        if method == "GET":
            return 200, self.doc(d)
        if method == "PUT":
            if self.on_put:
                self.on_put(d)
            if body["if_version"] != d["version"]:
                return 409, "version moved"
            d["body"] = body["body"]
            d["version"] += 1
        else:
            number = int(re.fullmatch(r"WL-PLAN-(\d+)", body["to"]).group(1))
            # A live target before a deleted one.
            targets = sorted((self.docs[e]["deleted"], e) for later, e in self.orders
                             if later == d["id"] and self.docs[e]["number"] == number)
            if not targets:
                return 404, "not found"
            self.orders.remove((d["id"], targets[0][1]))
        return 200, {}


class MigrateTest(unittest.TestCase):
    def setUp(self):
        self.srv = FakeServer()

    def run_script(self, *args):
        out = io.StringIO()
        env = {"LODE_SERVER": "http://unused.invalid", "LODE_TOKEN": "wl_x"}
        with mock.patch.object(migrate, "http", self.srv), mock.patch.dict(os.environ, env), \
                contextlib.redirect_stdout(out):
            self.code = migrate.main(list(args))
        return out.getvalue().splitlines()

    def ordered_plans(self, earlier="accepted", later="accepted"):
        s = self.srv
        s.plan(1, earlier)
        s.plan(2, later)
        s.orders.append((2, 1))
        s.task("WL-1", plan=1)
        s.task("WL-2", plan=1)
        s.task("WL-3", plan=1, closed=True)
        s.task("WL-4", plan=2)

    def test_dry_run_writes_nothing(self):
        self.ordered_plans()
        self.srv.edges[("WL-1", "WL-3", "dependsOn")] = "manual"
        self.srv.plan(3, "draft", BODY)
        out = self.run_script()
        self.assertEqual(self.srv.writes, [])
        self.assertIn("add: WL-1 buildDependsOn WL-3", out)
        self.assertIn("rename: WL-PLAN-3 blockedBy -> buildDependsOn", out)
        self.assertEqual(out[-1], "dry run: 3 add, 2 delete, 1 rename")
        self.assertEqual(self.code, 1)  # the old rows are still there

    def test_dependson_edges(self):
        s = self.srv
        for t in ("WL-1", "WL-2", "WL-3", "WL-4"):
            s.task(t)
        s.task("WL-5", deleted=True)
        s.edges = {("WL-1", "WL-2", "dependsOn"): "manual",
                   # Both rows: an earlier run stopped halfway.
                   ("WL-1", "WL-3", "dependsOn"): "manual", ("WL-1", "WL-3", "buildDependsOn"): "manual",
                   # A derived row does not stand in for the manual one.
                   ("WL-1", "WL-4", "dependsOn"): "manual", ("WL-1", "WL-4", "buildDependsOn"): "derived",
                   ("WL-5", "WL-1", "dependsOn"): "manual",
                   ("WL-2", "WL-3", "childOf"): "manual"}
        out = self.run_script("--apply")
        self.assertEqual(s.edges, {
            ("WL-1", "WL-2", "buildDependsOn"): "manual", ("WL-1", "WL-3", "buildDependsOn"): "manual",
            ("WL-1", "WL-4", "buildDependsOn"): "manual", ("WL-5", "WL-1", "buildDependsOn"): "manual",
            ("WL-2", "WL-3", "childOf"): "manual"})
        self.assertIn("skip (exists): WL-1 buildDependsOn WL-3", out)

    def test_refused_edge_keeps_the_old_row(self):
        s = self.srv
        s.task("WL-1")
        s.task("WL-2")
        s.task("WL-3")
        s.edges = {("WL-1", "WL-2", "dependsOn"): "manual", ("WL-2", "WL-1", "buildDependsOn"): "manual",
                   ("WL-1", "WL-3", "dependsOn"): "manual", ("WL-3", "WL-2", "dependsOn"): "manual"}
        s.plan(1, "draft", BODY)
        out = self.run_script("--apply")
        self.assertEqual(self.code, 1)
        # Only the refused pair keeps its old row; everything after it moves.
        self.assertEqual(sorted(s.edges), [
            ("WL-1", "WL-2", "dependsOn"), ("WL-1", "WL-3", "buildDependsOn"),
            ("WL-2", "WL-1", "buildDependsOn"), ("WL-3", "WL-2", "buildDependsOn")])
        self.assertTrue(any("422 cycle" in line for line in out), out)
        self.assertNotIn("add: WL-1 buildDependsOn WL-2", out)
        self.assertEqual(out[-1], "applied: 2 add, 2 delete, 1 refused, 1 rename")

    def test_refused_plan_edge_keeps_the_ordering(self):
        self.ordered_plans()
        self.srv.edges[("WL-1", "WL-4", "buildDependsOn")] = "manual"
        self.srv.plan(3, "draft", BODY)
        out = self.run_script("--apply")
        self.assertEqual(self.srv.orders, [(2, 1)])
        self.assertIn(("WL-4", "WL-2", "buildDependsOn"), self.srv.edges)
        self.assertEqual(out[-1], "applied: 1 add, 1 refused, 1 rename")
        self.assertEqual(self.code, 1)

    def test_unknown_project_is_an_error(self):
        self.assertIn("refused: no project 'nope' that this token sees", self.run_script("--project", "nope"))
        self.assertEqual(self.code, 1)
        self.run_script("--project", "p")
        self.assertEqual(self.code, 0)

    def test_plan_ordering_becomes_task_edges(self):
        self.ordered_plans()
        self.run_script("--apply")
        self.assertEqual(self.code, 0)
        self.assertEqual(self.srv.edges, {("WL-4", "WL-1", "buildDependsOn"): "manual",
                                          ("WL-4", "WL-2", "buildDependsOn"): "manual"})
        self.assertEqual(self.srv.orders, [])

    def test_draft_plan_ordering_is_left(self):
        self.ordered_plans(earlier="draft")
        out = self.run_script("--apply")
        self.assertEqual((self.srv.writes, self.code), ([], 1))
        self.assertIn("restate: WL-PLAN-2 blockedBy WL-PLAN-1 (earlier plan is a draft and has no tasks)", out)

    def test_later_plan_without_tasks_is_left(self):
        self.ordered_plans(later="draft")
        self.srv.tasks.pop("WL-4")
        out = self.run_script("--apply")
        self.assertEqual(self.srv.writes, [])
        self.assertEqual(out[-1], "applied: 1 restate")

    def test_deleted_earlier_plan_holds_nothing(self):
        self.ordered_plans(earlier="draft")
        self.srv.docs[1]["deleted"] = True
        self.run_script("--apply")
        self.assertEqual((self.srv.edges, self.srv.orders), ({}, []))

    def test_settled_later_plan_loses_its_ordering(self):
        for status in ("executed", "superseded", "withdrawn"):
            for earlier in ("accepted", "draft"):
                self.srv = FakeServer()
                self.ordered_plans(earlier, status)
                self.srv.tasks["WL-4"]["closed"] = True
                out = self.run_script("--apply")
                self.assertEqual((self.srv.edges, self.srv.orders), ({}, []))
                self.assertEqual((out[-1], self.code), ("applied: 1 delete", 0))

    def test_open_tasks_of_a_settled_plan_keep_waiting(self):
        self.ordered_plans(later="superseded")
        self.srv.task("WL-5", plan=2, closed=True)
        self.run_script("--apply")
        self.assertEqual(sorted(self.srv.edges), [("WL-4", "WL-1", "buildDependsOn"), ("WL-4", "WL-2", "buildDependsOn")])
        self.assertEqual((self.srv.orders, self.code), ([], 0))
        self.srv = FakeServer()
        self.ordered_plans("draft", "superseded")
        self.assertEqual((self.run_script("--apply")[-1], self.code), ("applied: 1 restate", 1))

    def test_deleted_earlier_plan_whose_ref_was_reused(self):
        # Deleted 1 and live 3 are both WL-PLAN-1, and plan 2 waits for both.
        for status, orders in (("draft", [(2, 1), (2, 3)]), ("accepted", [])):
            self.srv = FakeServer()
            self.ordered_plans()
            self.srv.docs[1]["deleted"] = True
            self.srv.plan(3, status)
            self.srv.docs[3]["number"] = 1
            self.srv.orders.append((2, 3))
            self.run_script("--apply")
            self.assertEqual((self.srv.orders, self.code), (orders, 1 if orders else 0))

    def test_unresolved_row_with_the_ref_of_a_live_plan(self):
        # Plan 2 also has an unresolved row spelled WL-PLAN-1.
        self.ordered_plans()
        doc = self.srv.doc
        def with_unresolved(d):
            out = doc(d)
            if d["id"] == 2:
                live = out["edges"][0]
                out["edges"].insert(0, {**live, "to_doc": 0, "to_number": 0, "to_status": "", "to_external": "WL-PLAN-1"})
            return out
        self.srv.doc = with_unresolved
        out = self.run_script("--apply")
        self.assertEqual((self.srv.writes, self.code), ([], 1))
        self.assertEqual(out[:2], [
            "restate: WL-PLAN-2 blockedBy WL-PLAN-1 (names no plan on this instance)",
            "restate: WL-PLAN-2 blockedBy WL-PLAN-1 (another row that stays names the same ref)"])

    def test_key_rename(self):
        for i, status in enumerate(("draft", "stale", "accepted", "executed"), 1):
            self.srv.plan(i, status, BODY)
        out = self.run_script("--apply")
        self.assertEqual([d["body"] for d in self.srv.docs.values()], [RENAMED, RENAMED, BODY, BODY])
        self.assertIn("old key: WL-PLAN-3", out)
        self.assertEqual(out[-1], "applied: 1 old key, 2 rename")

    def test_rename_keeps_crlf(self):
        self.assertEqual(migrate.rename_key(BODY.replace("\n", "\r\n")), (RENAMED.replace("\n", "\r\n"), False))

    def test_plan_edited_meanwhile(self):
        self.srv.plan(1, "draft", BODY)
        self.srv.on_put = lambda d: d.update(version=2)
        out = self.run_script("--apply")
        self.assertEqual(self.srv.docs[1]["body"], BODY)
        self.assertIn("conflict: WL-PLAN-1 (edited while this ran, run again)", out)
        self.assertEqual(self.code, 1)

    def test_declaration_with_both_keys(self):
        self.srv.plan(1, "draft", BODY.replace("blockedBy: [1]  #", "buildDependsOn: [1]\nblockedBy: [1]  #"))
        self.run_script("--apply")
        self.assertEqual((self.srv.writes, self.code), ([], 1))

    def test_second_run_writes_nothing(self):
        self.ordered_plans(later="stale")
        self.srv.docs[2]["body"] = BODY
        self.srv.edges[("WL-1", "WL-3", "dependsOn")] = "manual"
        self.srv.plan(3, "draft")
        self.srv.orders.append((2, 3))
        self.run_script("--apply")
        self.assertEqual((self.srv.docs[2]["body"], self.code), (RENAMED, 1))
        self.srv.writes.clear()
        out = self.run_script("--apply")
        self.assertEqual(self.srv.writes, [])
        self.assertEqual(out[-1], "applied: 1 restate")


if __name__ == "__main__":
    unittest.main()
