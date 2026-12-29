#!/usr/bin/env python3
"""Hermetic tests for scripts/migrate-rule-needs.py.

`http`, the one place the script talks to a server, is replaced by FakeServer,
which holds rows in the wire shapes of internal/model and follows the edge
handlers in internal/api: a rule lists edges in both directions, a second
manual row is a 409, POST makes a derived row manual, and dropping a requires
row works on a document in any state, in the live set and an open revision.
"""

import contextlib
import http.client
import importlib.util
import io
import os
import sys
import tempfile
import unittest
import urllib.error
from pathlib import Path
from unittest import mock
from urllib.parse import parse_qs, urlsplit

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location(
    "migrate_rule_needs", Path(__file__).resolve().parent / "migrate-rule-needs.py")
migrate = importlib.util.module_from_spec(spec)
spec.loader.exec_module(migrate)

A, B, TERM = "WL-REQ-1", "WL-REQ-2", "WL-RULE-3"


class FakeServer:
    def __init__(self):
        self.rules, self.edges, self.docs = {}, {}, {}
        self.writes = []
        self.refuse = set()   # (method, from, to) answered with a 422
        self.stay_derived = False
        self.keep_requires = False
        for ref in (A, B, TERM):
            self.rule(ref)

    def rule(self, ref, project="p"):
        self.rules[ref] = {"ref": ref, "project": project, "arranged_in": [], "covered_by": []}

    def doc(self, doc_id, kind, status="draft", rules=(), requires=(), deleted=False):
        self.docs[doc_id] = {"id": doc_id, "ref": f"WL-{kind.upper()}-{doc_id}", "kind": kind, "status": status,
                             "deleted": deleted, "requires": set(requires), "candidate": None}
        for ref in rules:
            self.rules[ref]["covered_by" if kind == "plan" else "arranged_in"].append({"doc": doc_id})

    def doc_edges(self, targets):
        # An empty Go slice arrives as null.
        return [{"type": "requires", "from_anchor": "", "to_doc": to, "to_anchor": "", "to_external": "",
                 "to_deleted": self.docs[to]["deleted"], "to_slug": "s", "to_kind": self.docs[to]["kind"], "to_number": int(self.docs[to]["ref"].split("-")[2]), "to_key": "WL"}
                for to in sorted(targets)] or None

    def detail(self, d):
        return {**d, "edges": self.doc_edges(d["requires"]),
                "revision": None if d["candidate"] is None else {"edges": self.doc_edges(d["candidate"])}}

    def __call__(self, method, path, body=None):
        url = urlsplit(path)
        q = {k: v[0] for k, v in parse_qs(url.query).items()}
        parts = url.path.removeprefix("/api/v1/").split("/")
        if method != "GET":
            self.writes.append((method, url.path, body))
        if parts == ["projects"]:
            return 200, {"projects": [{"id": "p"}, {"id": "other"}]}
        if parts == ["rules"]:
            return 200, [{**r, "edges": []} for r in self.rules.values()]
        if parts == ["docs"]:
            deleted = q.get("deleted") == "true"
            return 200, {"docs": [d for d in self.docs.values() if d["deleted"] == deleted] or None}
        if method == "GET" and parts[0] == "rules":
            return 200, {**self.rules[parts[1]], "edges": [
                {"from": frm, "to": to, "type": typ, "source": src}
                for (frm, to, typ), src in self.edges.items() if parts[1] in (frm, to)]}
        if method == "GET":
            return 200, self.detail(self.docs[int(parts[1])])
        if parts[0] == "rules":
            key = (parts[1], body["to"], body["type"])
            if (method, parts[1], body["to"]) in self.refuse:
                return 422, "refused"
            if method == "POST":
                if body["type"] == "needs":
                    return 422, "needs is no longer written"
                if self.edges.get(key) == "manual":
                    return 409, "exists"
                self.edges[key] = "derived" if self.stay_derived else "manual"
                return 201, body
            return (204, None) if self.edges.pop(key, None) else (404, "not found")
        d = self.docs[int(parts[1])]
        sets = [d["requires"], d["candidate"] or set()]
        targets = [to for to in set.union(*sets) if self.docs[to]["ref"] == body["to"]]
        if not targets:
            return 404, "not found"
        if not self.keep_requires:
            for rows in sets:
                # A live target before a deleted one.
                rows.discard(min(targets, key=lambda to: (self.docs[to]["deleted"], to)))
        return 200, self.detail(d)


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

    def corpus(self, status="draft", kind="spec", **kw):
        """Document 10 requires 11, which a needs row covers, and 12, which none does."""
        s = self.srv
        s.edges = {(A, B, "needs"): "manual", (A, TERM, "needs"): "manual", (A, B, "refines"): "manual"}
        s.doc(11, "spec", "accepted", [B])
        s.doc(12, "spec", "accepted")
        s.doc(10, kind, status, [A], [11, 12], **kw)

    def test_dry_run_writes_nothing(self):
        self.corpus()
        out = self.run_script()
        self.assertEqual((self.srv.writes, self.code), ([], 1))
        self.assertEqual(out, [
            f"add: {A} specDependsOn {B}", f"add: {A} specDependsOn {TERM}",
            f"delete: {A} needs {B}", f"delete: {A} needs {TERM}",
            "delete: WL-SPEC-10 requires WL-SPEC-11",
            "restate: WL-SPEC-10 requires WL-SPEC-12 (no rule edge between their rules)",
            "dry run: 2 add, 3 delete, 1 restate"])

    def test_apply(self):
        self.corpus()
        out = self.run_script("--apply")
        self.assertEqual(self.srv.edges, {
            (A, B, "specDependsOn"): "manual", (A, TERM, "specDependsOn"): "manual", (A, B, "refines"): "manual"})
        self.assertEqual(self.srv.docs[10]["requires"], {12})
        self.assertEqual((out[-1], self.code), ("applied: 2 add, 3 delete, 1 restate", 1))

    def test_plan_depends_through_the_rules_it_covers(self):
        self.corpus("accepted", "plan")
        self.run_script("--apply")
        self.assertEqual(self.srv.docs[10]["requires"], {12})

    def drop(self, text, *args):
        with tempfile.NamedTemporaryFile("w", suffix=".txt") as f:
            f.write(text)
            f.flush()
            return self.run_script("--drop", f.name, *args)

    def test_drop_file(self):
        self.corpus()
        self.srv.doc(13, "spec", requires=[12])
        line = next(l for l in self.run_script() if l.startswith("restate: WL-SPEC-10 "))
        text = f"# decided\n\n{line}\nWL-SPEC-10 requires WL-SPEC-99\n"
        out = self.drop(text)
        self.assertEqual(self.srv.writes, [])
        self.assertIn("delete: WL-SPEC-10 requires WL-SPEC-12", out)
        out = self.drop(text, "--apply")
        self.assertIn("unknown: WL-SPEC-10 requires WL-SPEC-99 (--drop names it, no such row is stored)", out)
        # Only the named row goes. The same target required by 13 stays.
        self.assertEqual((self.srv.docs[10]["requires"], self.srv.docs[13]["requires"]), (set(), {12}))
        self.assertEqual((out[-1], self.code), ("applied: 2 add, 4 delete, 1 restate, 1 unknown", 1))
        self.assertEqual(self.drop("WL-SPEC-13 requires WL-SPEC-12", "--apply")[-1], "applied: 1 delete")
        self.assertEqual(self.code, 0)
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            self.drop("WL-SPEC-10 WL-SPEC-12")

    def test_drop_line_without_the_id_of_a_deleted_document(self):
        s = self.srv
        s.doc(12, "plan", "executed", deleted=True)
        s.doc(10, "plan", "executed", requires=[12])
        self.assertEqual(self.drop("WL-PLAN-10 requires WL-PLAN-12", "--apply"), [
            "delete: WL-PLAN-10 requires WL-PLAN-12[deleted 12]", "applied: 1 delete"])
        # Two deleted documents with one ref: the line has to say which.
        s.doc(13, "plan", deleted=True)
        s.docs[13]["ref"] = "WL-PLAN-12"
        s.docs[10]["requires"] = {12}
        s.doc(14, "plan", requires=[13], deleted=True)
        s.docs[14]["ref"] = "WL-PLAN-10"
        s.doc(15, "plan", requires=[12], deleted=True)
        s.docs[15]["ref"] = "WL-PLAN-10"
        out = self.drop("WL-PLAN-10 requires WL-PLAN-12", "--apply")
        self.assertEqual((out[-1], self.code), ("applied: 1 ambiguous, 3 restate", 1))
        self.drop("WL-PLAN-10[deleted 14] requires WL-PLAN-12[deleted 13]", "--apply")
        self.assertEqual([s.docs[i]["requires"] for i in (10, 14, 15)], [{12}, set(), {12}])

    def test_second_run_writes_nothing(self):
        self.corpus()
        self.run_script("--apply")
        self.srv.writes.clear()
        out = self.run_script("--apply")
        self.assertEqual((self.srv.writes, out[-1]), ([], "applied: 1 restate"))

    def test_existing_edges(self):
        # One row an earlier run left halfway, one beside a derived term edge.
        self.srv.edges = {(A, B, "needs"): "manual", (A, B, "specDependsOn"): "manual",
                          (A, TERM, "needs"): "manual", (A, TERM, "specDependsOn"): "derived"}
        out = self.run_script("--apply")
        self.assertEqual(self.srv.edges, {(A, B, "specDependsOn"): "manual", (A, TERM, "specDependsOn"): "manual"})
        self.assertEqual(out[-1], "applied: 1 add, 2 delete, 1 skip (exists)")

    def test_old_row_kept_without_a_manual_replacement(self):
        self.corpus()
        self.srv.stay_derived = True
        out = self.run_script("--apply")
        self.assertIn((A, B, "needs"), self.srv.edges)
        self.assertEqual(self.srv.docs[10]["requires"], {11, 12})
        self.assertEqual((out[-1], self.code), ("applied: 2 add, 2 refused, 2 restate", 1))

    def test_refusal_keeps_the_row_and_goes_on(self):
        self.corpus()
        self.srv.refuse = {("POST", A, B)}
        out = self.run_script("--apply")
        self.assertEqual(self.srv.edges, {
            (A, B, "needs"): "manual", (A, TERM, "specDependsOn"): "manual", (A, B, "refines"): "manual"})
        self.assertTrue(any("422 refused" in line for line in out), out)
        self.assertEqual((out[-1], self.code), ("applied: 1 add, 1 delete, 1 refused, 2 restate", 1))

    def test_refused_delete_is_not_counted(self):
        self.corpus()
        self.srv.refuse = {("DELETE", A, B)}
        out = self.run_script("--apply")
        self.assertNotIn(f"delete: {A} needs {B}", out)
        self.assertEqual((out[-1], self.code), ("applied: 2 add, 2 delete, 1 refused, 1 restate", 1))

    def test_only_manual_dependency_edges_cover_a_requires_row(self):
        self.srv.doc(11, "spec", rules=[B])
        self.srv.doc(10, "spec", rules=[A], requires=[11])
        for typ, source, action in (("specDependsOn", "derived", "restate"), ("refines", "manual", "restate"),
                                    ("buildDependsOn", "manual", "delete"), ("deployDependsOn", "manual", "delete")):
            self.srv.edges = {(A, B, typ): source}
            self.assertEqual(self.run_script()[-1], f"dry run: 1 {action}", typ)
        self.srv.edges = {(B, A, "specDependsOn"): "manual"}
        self.assertEqual(self.run_script()[-1], "dry run: 1 restate")

    def test_document_in_any_state(self):
        for status in ("accepted", "executed", "superseded", "withdrawn"):
            for deleted in (False, True):
                self.srv = FakeServer()
                self.corpus(status, deleted=deleted)
                out = self.run_script("--apply")
                self.assertEqual(self.srv.docs[10]["requires"], {12})
                name = "WL-SPEC-10[deleted 10]" if deleted else "WL-SPEC-10"
                self.assertIn(f"restate: {name} requires WL-SPEC-12 (no rule edge between their rules)", out)
                self.drop(f"{name} requires WL-SPEC-12", "--apply")
                self.assertEqual((self.srv.docs[10]["requires"], self.code), (set(), 0))

    def test_open_revision(self):
        self.corpus("accepted")
        self.srv.docs[10].update(requires={11}, candidate={11, 12})
        out = self.run_script("--apply")
        self.assertEqual((self.srv.docs[10]["requires"], self.srv.docs[10]["candidate"]), (set(), {12}))
        self.assertEqual((out[-1], self.code), ("applied: 2 add, 3 delete, 1 restate", 1))

    def test_row_still_stored_after_its_removal(self):
        self.corpus()
        self.srv.keep_requires = True
        out = self.run_script("--apply")
        self.assertEqual((out[-1], self.code), ("applied: 2 add, 2 delete, 1 refused, 1 restate", 1))

    def test_deleted_target_whose_ref_was_reused(self):
        # The covered row is to deleted 11. Its ref now names live 12, to
        # which the document has an uncovered row of its own.
        self.corpus()
        self.srv.docs[11].update(deleted=True, ref="WL-SPEC-12")
        out = self.run_script("--apply")
        self.assertEqual(self.srv.docs[10]["requires"], {11, 12})
        self.assertIn("restate: WL-SPEC-10 requires WL-SPEC-12[deleted 11]"
                      " (another row that stays names the same ref)", out)
        self.assertEqual((out[-1], self.code), ("applied: 2 add, 2 delete, 2 restate", 1))
        self.drop("WL-SPEC-10 requires WL-SPEC-12", "--apply")
        self.assertEqual((self.srv.docs[10]["requires"], self.code), (set(), 0))

    def test_no_usable_answer_stops_the_run(self):
        self.corpus()
        real, fake = migrate.http, self.srv
        page = mock.MagicMock(status=200)
        page.__enter__.return_value.read.return_value = b"<html>"
        for failure in (urllib.error.URLError("refused"), TimeoutError("timed out"),
                        http.client.RemoteDisconnected("closed"), [page]):
            def server(method, path, body=None):
                return (real if path.startswith("/api/v1/docs") else fake)(method, path, body)
            with mock.patch("urllib.request.urlopen", side_effect=failure):
                self.srv = server
                out = self.run_script()
            self.assertTrue(out[-2].startswith("stopped: GET /api/v1/docs"), out)
            self.assertEqual((out[-1], self.code), ("dry run: 2 add, 2 delete, 1 stopped", 1))

    def test_project(self):
        self.assertIn("refused: no project 'nope' that this token sees", self.run_script("--project", "nope"))
        self.assertEqual(self.code, 1)
        self.corpus()
        self.srv.rules[A]["project"] = "other"
        self.run_script("--apply", "--project", "p")
        self.assertIn((A, B, "needs"), self.srv.edges)
        self.assertEqual(self.srv.docs[10]["requires"], {11, 12})


if __name__ == "__main__":
    unittest.main()
