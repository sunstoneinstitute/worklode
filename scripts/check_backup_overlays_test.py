#!/usr/bin/env python3
"""Tests for check-backup-overlays.py. Skips where kustomize is missing."""

import importlib.util
import shutil
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("cbo", HERE / "check-backup-overlays.py")
cbo = importlib.util.module_from_spec(spec)
spec.loader.exec_module(cbo)

C = "deploy/components/"
RBAC = C + "postgres-backup/restore-check-rbac.yaml"


@unittest.skipUnless(shutil.which("kustomize"), "kustomize is not installed")
class CheckTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        shutil.copytree(HERE.parent / "deploy", self.root / "deploy")

    def edit(self, path, old, new):
        p = self.root / path
        text = p.read_text()
        self.assertIn(old, text)
        p.write_text(text.replace(old, new, 1))

    def assertFinds(self, want):
        self.assertIn(want, "\n".join(cbo.problems(self.root)))

    def test_checked_in_manifests_pass(self):
        self.assertEqual(list(cbo.problems(self.root)), [])

    def test_delete_on_the_live_cluster_is_refused(self):
        self.edit(RBAC, 'resourceNames: ["worklode-postgres-restore-check"]',
                  'resourceNames: ["worklode-postgres", "worklode-postgres-restore-check"]')
        self.assertFinds("may delete ['worklode-postgres', 'worklode-postgres-restore-check']")

    def test_unnamed_delete_is_refused(self):
        self.edit(RBAC, 'verbs: ["create"]', 'verbs: ["create", "delete"]')
        self.assertFinds("may delete anything")

    def test_only_the_copys_secrets_may_be_read(self):
        self.edit(RBAC, "- worklode-postgres-restore-check-superuser", "- worklode-postgres-superuser")
        self.assertFinds("may read the Secrets ['worklode-postgres-restore-check-app', 'worklode-postgres-superuser']")

    def test_the_live_cluster_gives_out_no_superuser_access(self):
        self.edit(C + "postgres-backup/cluster-patch.yaml", "spec:\n", "spec:\n  enableSuperuserAccess: true\n")
        self.assertFinds("the live cluster gives out superuser access")

    def test_owner_choices_must_be_made_before_hzprod_is_on(self):
        self.edit("deploy/overlays/hzprod/kustomization.yaml", cbo.OFF.format("hzprod"), cbo.ON.format("hzprod"))
        self.assertFinds("hzprod (on): backups are on while a value is still marked OWNER-CHOICE")

    def test_in_tree_store_is_refused(self):
        self.edit(C + "postgres-backup/cluster-patch.yaml", "spec:\n",
                  "spec:\n  backup:\n    barmanObjectStore:\n      destinationPath: s3://x\n")
        self.assertFinds("in-tree barmanObjectStore")

    def test_a_restored_cluster_writes_a_new_archive(self):
        self.edit(C + "postgres-restore/cluster-patch.yaml", "serverName: worklode-postgres-r1", "serverName: worklode-postgres")
        self.assertFinds("must read one archive and write another")

    def test_backup_parts_leaking_into_an_off_overlay_are_found(self):
        overlay = self.root / "deploy/overlays/hzdev"
        shutil.copy(self.root / C / "postgres-backup-hzdev/objectstore.yaml", overlay)
        self.edit("deploy/overlays/hzdev/kustomization.yaml", "resources:\n", "resources:\n  - objectstore.yaml\n")
        self.assertIn("hzdev (off): backups are off", next(cbo.problems(self.root)))


if __name__ == "__main__":
    unittest.main()
