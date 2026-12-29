#!/usr/bin/env python3
"""Move an instance's needs rule edges to specDependsOn and drop its requires
document edges.

The one-off data migration of WL-REQ-1901 for rules and documents. It writes
through the API, so every change is an event, and it is a dry run unless given
--apply:

    LODE_SERVER=https://... LODE_TOKEN=wl_... scripts/migrate-rule-needs.py
    LODE_SERVER=https://... LODE_TOKEN=wl_... scripts/migrate-rule-needs.py --apply

LODE_SERVER and LODE_TOKEN are the variables the lode CLI reads. Both must be
set: the script never falls back to the CLI's config file or keychain.

The server must already run WL-1558. An older one refuses specDependsOn, and
every needs row is then reported as refused and kept.

Every needs row becomes a manual specDependsOn row, also one to a definition.
A requires row is deleted when a rule the first document arranges or covers has
a manual dependency edge to a rule the second one arranges.

It prints one line per action and a count per action. The requires rows it
cannot delete are listed and left:

    restate   no such rule edge exists yet, an architect writes one
    revise    a rule edge exists, but the document is an accepted spec, whose
              edges change only when a person accepts a revision of it
    stuck     the document is executed, superseded or withdrawn, and the
              server refuses to change its edges, or the row's target is a
              deleted document whose ref now names another one

A refused request is printed with the server's answer, the old row it was for
is kept, and the run goes on with the next item. The script exits 1 after a
refusal. When the server cannot be reached or answers something that is not
JSON, the run stops there, prints its counts and exits 1; a write it was
waiting for may have been stored. Running it again continues from what is
stored.
"""

import argparse
import collections
import contextlib
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request
from http.client import HTTPException

# Document statuses whose edges the server refuses to change.
SETTLED = ("executed", "superseded", "withdrawn")
# The rule edges a document dependency is derived from (WL-REQ-1901).
DEPENDENCIES = ("specDependsOn", "buildDependsOn", "deployDependsOn")


class Refused(Exception):
    """A request the server did not carry out."""


class Unreachable(Exception):
    """A request with no usable answer; the run cannot go on."""


def http(method, path, body=None):
    """Send one request and return (status, decoded body). Tests replace this."""
    req = urllib.request.Request(
        os.environ["LODE_SERVER"].rstrip("/") + path, method=method,
        data=None if body is None else json.dumps(body).encode(),
        headers={"Authorization": "Bearer " + os.environ["LODE_TOKEN"],
                 "Content-Type": "application/json"})
    try:
        try:
            with urllib.request.urlopen(req, timeout=120) as resp:
                raw = resp.read()
                return resp.status, json.loads(raw) if raw else None
        except urllib.error.HTTPError as e:
            return e.code, e.read().decode(errors="replace")
    except (OSError, HTTPException, ValueError) as e:  # URLError and timeouts are OSErrors
        raise Unreachable(f"{method} {path}: {e or type(e).__name__}") from e


def call(method, path, body=None):
    status, answer = http(method, path, body)
    exists = status == 409 and method == "POST"
    if not exists and not 200 <= status < 300:
        raise Refused(f"{method} {path}: {status} {answer}")
    return answer


def get(path, **query):
    query = {k: v for k, v in query.items() if v}
    return call("GET", path + ("?" + urllib.parse.urlencode(query) if query else ""))


def requires(edges):
    """The requires rows of an edge list, as {row key: target ref}."""
    out = {}
    for e in edges or []:
        if e["type"] != "requires":
            continue
        to = e["to_external"] or e["to_slug"]
        if e["to_doc"] and e["to_number"]:
            to = f"{e['to_key']}-{e['to_kind'].upper()}-{e['to_number']}"
        if e["to_doc"] and e["to_anchor"]:
            to += "#" + e["to_anchor"]
        out[(e["from_anchor"], e["to_doc"], to)] = to
    return out


class Migration:
    def __init__(self, apply, project):
        self.apply = apply
        self.project = project
        self.counts = collections.Counter()
        self.depends = collections.defaultdict(set)    # rule -> rules it has a manual dependency edge to
        self.arranged = collections.defaultdict(set)   # document id -> rules it arranges
        self.covered = collections.defaultdict(set)    # document id -> rules it covers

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
        return call(method, path, body) if self.apply else None

    def rules(self):
        """Convert the needs rows and collect what document dependencies derive
        from. Rules of every project are read, because documents arrange and
        cover rules across projects."""
        for row in get("/api/v1/rules", status="all"):
            with self.reporting():
                rule = get(f"/api/v1/rules/{row['ref']}")
                for a in rule["arranged_in"]:
                    self.arranged[a["doc"]].add(rule["ref"])
                for c in rule["covered_by"]:
                    self.covered[c["doc"]].add(rule["ref"])
                out = self.outgoing(rule)
                self.depends[rule["ref"]].update(
                    to for (to, typ), source in out.items() if typ in DEPENDENCIES and source == "manual")
                needs = [to for to, typ in out if typ == "needs"]
                if needs and self.project in ("", rule["project"]):
                    self.move_needs(rule["ref"], needs, out)

    @staticmethod
    def outgoing(rule):
        """The rule's outgoing edges as {(to, type): source}."""
        return {(e["to"], e["type"]): e["source"] for e in rule["edges"] if e["from"] == rule["ref"]}

    def move_needs(self, ref, needs, have):
        path = f"/api/v1/rules/{ref}/edges"
        held = []
        for to in needs:
            with self.reporting():
                if have.get((to, "specDependsOn")) == "manual":
                    self.say("skip (exists)", f"{ref} specDependsOn {to}")
                else:
                    # This also makes a derived row manual (WL-REQ-1640).
                    self.write("POST", path, {"to": to, "type": "specDependsOn"})
                    self.say("add", f"{ref} specDependsOn {to}")
                held.append(to)
        if self.apply:
            # A derived row goes away with the term mark it came from, so only
            # a manual one replaces the row a person wrote.
            have = self.outgoing(get(f"/api/v1/rules/{ref}"))
        for to in held:
            if self.apply and have.get((to, "specDependsOn")) != "manual":
                self.say("refused", f"{ref} has no stored manual specDependsOn edge to {to}; the old row is kept")
                continue
            self.depends[ref].add(to)
            with self.reporting():
                self.write("DELETE", path, {"to": to, "type": "needs"})
                self.say("delete", f"{ref} needs {to}")

    def depends_on(self, doc, target):
        """Whether the derived document dependency holds (WL-REQ-1901)."""
        return any(self.depends[rule] & self.arranged[target]
                   for rule in self.arranged[doc] | self.covered[doc])

    def docs(self):
        # Deleted documents too: their rows are stored, and the schema
        # migration refuses while any is left.
        for deleted in ("", "true"):
            for row in get("/api/v1/docs", project=self.project, deleted=deleted)["docs"] or []:
                with self.reporting():
                    self.doc(get(f"/api/v1/docs/{row['id']}"), ", document is deleted" if deleted else "")

    def doc(self, doc, note):
        live = requires(doc["edges"])
        candidate = requires((doc["revision"] or {}).get("edges"))
        for key, to in live.items():
            row = f"{doc['ref']} requires {to}"
            with self.reporting():
                if doc["status"] in SETTLED:
                    self.say("stuck", f"{row} ({doc['status']}{note}, its edges no longer change)")
                elif not self.depends_on(doc["id"], key[1]):
                    self.say("restate", f"{row} (no rule edge between their rules{note})")
                elif doc["kind"] != "plan" and doc["status"] == "accepted":
                    done = doc["revision"] and key not in candidate
                    self.say("revise", f"{row} (" + ("its open revision drops this, accept it)" if done
                                                     else "accepted spec, drop this in a revision and accept it)"))
                elif get("/api/v1/docs/resolve", ref=to.partition("#")[0])["id"] != key[1]:
                    # The DELETE names its target by ref, and a live document
                    # takes the ref before a deleted one.
                    self.say("stuck", f"{row} (row is to deleted document {key[1]}, the ref now names another one)")
                else:
                    after = self.write("DELETE", f"/api/v1/docs/{doc['id']}/edges",
                                       {"type": "requires", "from_anchor": key[0], "to": to})
                    if self.apply and key in requires(after["edges"]):
                        raise Refused(f"{row}: still stored after the server accepted its removal")
                    self.say("delete", row)
        for key in candidate.keys() - live.keys():
            self.say("revise", f"{doc['ref']} requires {candidate[key]} (stored in its open revision only)")

    def run(self):
        try:
            with self.reporting():
                if self.project and self.project not in [p["id"] for p in get("/api/v1/projects")["projects"] or []]:
                    raise Refused(f"no project {self.project!r} that this token sees")
                self.rules()
                self.docs()
        except Unreachable as e:
            self.say("stopped", e)
        total = ", ".join(f"{n} {action}" for action, n in sorted(self.counts.items()))
        print(("applied: " if self.apply else "dry run: ") + (total or "nothing to do"))
        return 1 if self.counts["refused"] or self.counts["stopped"] else 0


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
