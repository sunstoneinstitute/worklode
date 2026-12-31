#!/usr/bin/env python3
"""Check the database backup manifests with backups off and on.

The overlays ship with their backup component commented out, so building them
as they are says nothing about the manifests that will run. This builds each
overlay a second time with the component on, in a copy, and checks what has to
hold for the backups and the restore check to be safe (docs/backups.md).

Needs `kustomize`. Stdlib only.
"""

import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
OVERLAYS = ("hzdev", "hzprod")
LIVE = "worklode-postgres"
COPY = LIVE + "-restore-check"
OFF = "# components:\n#   - ../../components/postgres-backup-{}\n"
ON = "components:\n  - ../../components/postgres-backup-{}\n"


RESTORE = "  - ../../components/postgres-restore\n"


def build(path):
    return subprocess.run(
        ["kustomize", "build", str(path)], check=True, stdout=subprocess.PIPE, text=True
    ).stdout


def documents(text):
    """Index kustomize's output, whose layout is fixed, by (kind, name)."""
    docs = {}
    for doc in re.split(r"^---\n", text, flags=re.M):
        kind = re.search(r"^kind: (\S+)", doc, re.M)
        name = re.search(r"^metadata:\n(?:  .*\n)*?  name: (\S+)", doc, re.M)
        if kind and name:
            docs[kind[1], name[1]] = doc
    return docs


def items(rule, key):
    """The entries of one list in a Role rule."""
    block = re.search(rf"^  {key}:\n((?:  - .*\n)+)", rule, re.M)
    return set(re.findall(r"- (\S+)", block[1])) if block else set()


def turned_on(kustomization, env):
    """The overlay with backups on, whichever way it is checked in."""
    if ON.format(env) in kustomization:
        return kustomization
    if OFF.format(env) not in kustomization:
        raise ValueError(f"{env}: the backup component is neither listed nor commented out")
    return kustomization.replace(OFF.format(env), ON.format(env))


def check_off(text):
    for needle in ("barman", "restore-check", "LODE_RESTORE_CHECK_DIR"):
        if needle in text:
            yield f"backups are off, but the build contains {needle!r}"


def check_on(text, enabled):
    docs = documents(text)

    def doc(kind, name):
        return docs.get((kind, name), "")

    def need(kind, name, *needles):
        body = doc(kind, name)
        if not body:
            yield f"no {kind} {name}"
        for n in needles if body else ():
            if n not in body:
                yield f"{kind} {name} lacks {n!r}"

    if enabled and "OWNER-CHOICE" in text:
        yield "backups are on while a value is still marked OWNER-CHOICE"
    if "barmanObjectStore" in text:
        yield "the in-tree barmanObjectStore field stops working in operator 1.32"
    yield from need(
        "Cluster", LIVE, f"barmanObjectName: {LIVE}\n", "isWALArchiver: true",
        "hostssl worklode worklode_restore_check all cert",
    )
    if "enableSuperuserAccess: true" in doc("Cluster", LIVE):
        yield "the live cluster gives out superuser access, which only the restored copy needs"
    yield from need("ObjectStore", LIVE, "retentionPolicy: ")
    yield from need("ScheduledBackup", LIVE + "-daily", "method: plugin", f"name: {LIVE}\n")
    yield from need("ConfigMap", "worklode-restore-check", "prune: disabled")
    if re.search(r"^data:", doc("ConfigMap", "worklode-restore-check"), re.M):
        yield "ConfigMap worklode-restore-check declares data, which the CronJob owns"
    yield from need("DatabaseRole", "worklode-restore-check", "- pg_read_all_data", "name: worklode_restore_check")
    yield from need("CronJob", "worklode-restore-check", "- --restore-check\n", "terminationGracePeriodSeconds: 300")
    if "ttlSecondsAfterFinished" in doc("CronJob", "worklode-restore-check"):
        yield "a failed restore check must stay visible: no ttlSecondsAfterFinished"
    yield from need("CronJob", "worklode-restore-check-cleanup", "- --restore-check-cleanup\n")
    yield from need("Deployment", "worklode", "name: LODE_RESTORE_CHECK_DIR", "name: worklode-restore-check")

    # The check's rights: nothing but `get` may name the live cluster.
    role = doc("Role", "worklode-restore-check")
    rules = re.split(r"^- apiGroups:\n", role.partition("\nrules:\n")[2], flags=re.M)[1:]
    if not rules:
        yield "no Role worklode-restore-check"
    for rule in rules:
        verbs, names = items(rule, "verbs"), items(rule, "resourceNames")
        if verbs & {"*", "update", "deletecollection", "watch"}:
            yield f"the restore check's Role grants {sorted(verbs)}"
        if LIVE in names and verbs != {"get"}:
            yield f"the restore check's Role grants {sorted(verbs)} on the live cluster"
        if "delete" in verbs and names != {COPY}:
            yield f"the restore check may delete {sorted(names) or 'anything'}, not only {COPY}"
        if "secrets" in items(rule, "resources") and names != {COPY + "-app", COPY + "-superuser"}:
            yield f"the restore check may read the Secrets {sorted(names) or 'of anything'}, not only the copy's own"
    yield from need(
        "ValidatingAdmissionPolicy", "worklode-restore-check",
        f"object.metadata.name == '{COPY}'", "!has(object.spec.plugins)", "failurePolicy: Fail",
    )
    yield from need("ValidatingAdmissionPolicyBinding", "worklode-restore-check", "- Deny")


def check_restore(cluster):
    if "initdb:" in cluster or "    recovery:\n" not in cluster:
        yield "the cluster is not bootstrapped by recovery"
    servers = re.findall(r"serverName: (\S+)", cluster)
    if len(servers) != 2 or servers[0] == servers[1]:
        yield f"the restored cluster must read one archive and write another, not {servers}"


def problems(root):
    for env in OVERLAYS:
        path = root / "deploy/overlays" / env / "kustomization.yaml"
        text = path.read_text()
        enabled = turned_on(text, env) == text
        if not enabled:
            for p in check_off(build(path.parent)):
                yield f"{env} (off): {p}"
        with tempfile.TemporaryDirectory() as tmp:
            shutil.copytree(root / "deploy", Path(tmp) / "deploy")
            copy = Path(tmp) / "deploy/overlays" / env
            (copy / "kustomization.yaml").write_text(turned_on(text, env))
            for p in check_on(build(copy), enabled):
                yield f"{env} (on): {p}"
            if RESTORE not in text:
                (copy / "kustomization.yaml").write_text(
                    turned_on(text, env).replace(ON.format(env), ON.format(env) + RESTORE)
                )
            for p in check_restore(documents(build(copy)).get(("Cluster", LIVE), "")):
                yield f"{env} (restored): {p}"


def main():
    found = list(problems(ROOT))
    for p in found:
        print(p, file=sys.stderr)
    if not found:
        print("backup manifests: ok, off and on")
    return 1 if found else 0


if __name__ == "__main__":
    sys.exit(main())
