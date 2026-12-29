#!/usr/bin/env python3
r"""Move an instance's needs rule edges to specDependsOn and drop its requires
document edges.

The one-off data migration of WL-REQ-1901 for rules and documents. It writes
through the API, so every change is an event, and it is a dry run unless given
--apply:

    LODE_SERVER=https://... LODE_TOKEN=wl_... scripts/migrate-rule-needs.py
    LODE_SERVER=https://... LODE_TOKEN=wl_... scripts/migrate-rule-needs.py --apply

LODE_SERVER and LODE_TOKEN are the variables the lode CLI reads. Both must be
set: the script never falls back to the CLI's config file or keychain.

    LODE_SERVER=https://... LODE_TOKEN=wl_... scripts/migrate-rule-needs.py --drop rows.txt --apply

The server must already run WL-1558 and WL-1787. One without WL-1558 refuses
specDependsOn, and every needs row is then reported as refused and kept. One
without WL-1787 refuses to change the edges of a settled document, and opens a
revision of an accepted spec instead of dropping its row.

Every needs row becomes a manual specDependsOn row, also one to a definition.
A requires row is deleted when a rule the first document arranges or covers has
a manual dependency edge to a rule the second one arranges, or when --drop names
it. A row in an open revision is deleted with the live one.

--drop takes a file of requires rows that a person decided to drop, one per
line: "<ref> requires <ref>", or a restate line as the script prints it. The
target may be any document, also a plan, which no rule edge can stand for. Blank
lines and lines that start with # are skipped. A JSON list of decisions with the
fields from, to and decision converts with

    jq -r '.[] | select(.decision == "drop") | "\(.from) requires \(.to)"'

The file is instance data, so it stays out of the repo. A deleted document is
printed with its id, "<ref>[deleted <id>]", because a live one may have the same
ref. A line may leave the id out when only one stored row fits it.

It prints one line per action and a count per action. The requires rows it
cannot delete are listed and left:

    restate   no such rule edge exists yet. An architect writes one, or a
              person decides to drop the row
    ambiguous a --drop line that fits several stored rows, none of which it
              names exactly. Add the ids the restate lines print
    unknown   a --drop line that names no stored row, for example because an
              earlier run deleted it

A refused request is printed with the server's answer, the old row it was for
is kept, and the run goes on with the next item. The script exits 1 after a
refusal and while any row is left, so also after a dry run that found work.
When the server cannot be reached or answers something that is not JSON, the
run stops there, prints its counts and exits 1. A write it was waiting for may
have been stored. Running it again continues from what is stored.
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
from http.client import HTTPException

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
    """The requires rows of an edge list, as {row key: printed target}. A key is
    (from anchor, target document id, target ref as the server reads it)."""
    out = {}
    for e in edges or []:
        if e["type"] != "requires":
            continue
        to = e["to_external"] or e["to_slug"]
        if e["to_doc"] and e["to_number"]:
            to = f"{e['to_key']}-{e['to_kind'].upper()}-{e['to_number']}"
        shown = to + (f"[deleted {e['to_doc']}]" if e.get("to_deleted") else "")
        anchor = "#" + e["to_anchor"] if e["to_doc"] and e["to_anchor"] else ""
        out[(e["from_anchor"], e["to_doc"], to + anchor)] = shown + anchor
    return out


def drop_rows(text):
    """The rows a --drop file names."""
    rows = set()
    for line in text.splitlines():
        line = line.strip().removeprefix("restate: ")
        if not line or line.startswith("#"):
            continue
        row = re.sub(r" \(.*\)$", "", line)  # the reason a restate line ends with
        if not re.fullmatch(r"\S+(\[deleted \d+\])?(#\S+)? requires \S.*", row):
            raise ValueError(f"not a requires row: {line!r}")
        rows.add(row)
    return rows


class Migration:
    def __init__(self, apply, project, drop=()):
        self.apply = apply
        self.project = project
        self.drop = set(drop)   # requires rows a person decided to drop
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
        docs = []
        for deleted in ("", "true"):
            for row in get("/api/v1/docs", project=self.project, deleted=deleted)["docs"] or []:
                with self.reporting():
                    doc = get(f"/api/v1/docs/{row['id']}")
                    docs.append((doc, self.rows(doc, deleted)))
        self.drop = self.stored_drops([row for _, groups in docs for rows in groups.values() for row in rows.values()])
        for doc, groups in docs:
            self.doc(doc, groups)

    def stored_drops(self, stored):
        """The stored rows the --drop lines name."""
        plain = collections.defaultdict(list)  # row without the ids of deleted documents -> rows
        for row in stored:
            plain[re.sub(r"\[deleted \d+\]", "", row)].append(row)
        found = set()
        for line in sorted(self.drop):
            fits = [line] if line in stored else plain[line]
            if len(fits) == 1:
                found.add(fits[0])
            elif fits:
                self.say("ambiguous", f"{line} (--drop names it, it fits {', '.join(fits)})")
            else:
                self.say("unknown", f"{line} (--drop names it, no such row is stored)")
        return found

    @staticmethod
    def rows(doc, deleted):
        """The document's requires rows, live and in an open revision, grouped
        by what one DELETE can name: {(from anchor, ref): {row key: row}}."""
        source = doc["ref"] + (f"[deleted {doc['id']}]" if deleted else "")
        groups = collections.defaultdict(dict)
        for edges in (doc["edges"], (doc["revision"] or {}).get("edges")):
            for key, to in requires(edges).items():
                anchor = "#" + key[0] if key[0] else ""
                groups[key[0], key[2]][key] = f"{source}{anchor} requires {to}"
        return groups

    def doc(self, doc, groups):
        for (anchor, to), rows in groups.items():
            keep = [k for k, row in rows.items() if row not in self.drop and not self.depends_on(doc["id"], k[1])]
            if keep:
                for key, row in rows.items():
                    self.say("restate", f"{row} (" + ("no rule edge between their rules)" if key in keep
                                                      else "another row that stays names the same ref)"))
                continue
            with self.reporting():
                # One DELETE per row: the ref of a deleted document may name a
                # live one now, and the server then takes the live row first.
                for _ in rows:
                    after = self.write("DELETE", f"/api/v1/docs/{doc['id']}/edges",
                                       {"type": "requires", "from_anchor": anchor, "to": to})
                if self.apply and rows.keys() & (requires(after["edges"]).keys()
                                                 | requires((after["revision"] or {}).get("edges")).keys()):
                    raise Refused(f"{', '.join(rows.values())}: still stored after the server accepted the removal")
                for row in rows.values():
                    self.say("delete", row)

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
        left = ["refused", "stopped", "restate", "ambiguous"] + ([] if self.apply else ["delete"])
        return 1 if any(self.counts[action] for action in left) else 0


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--apply", action="store_true", help="write the changes (default: dry run)")
    parser.add_argument("--project", default="", help="only this project id (default: every project the token sees)")
    parser.add_argument("--drop", metavar="FILE", help="file of requires rows a person decided to drop")
    args = parser.parse_args(argv)
    try:
        drop = ()
        if args.drop:
            with open(args.drop, encoding="utf-8") as f:
                drop = drop_rows(f.read())
    except (OSError, ValueError) as e:
        parser.error(f"--drop: {e}")
    for name in ("LODE_SERVER", "LODE_TOKEN"):
        if not os.environ.get(name):
            parser.error(f"{name} is not set")
    return Migration(args.apply, args.project, drop).run()


if __name__ == "__main__":
    sys.exit(main())
