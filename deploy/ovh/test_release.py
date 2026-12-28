"""Fault injection for the OVH tools; never run Docker or change real releases."""

import json
import os
import time
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch

if sys.platform == "win32":
    sys.modules.setdefault("fcntl", Mock())

import publish as pub
import release as rel
import guard
import retention
import runtime
import ui

A = "764813cba"
B = "bbbbbbbbb"
C = "ccccccccc"
D = "ddddddddd"


class SafetyTests(unittest.TestCase):
    def test_exact_version(self):
        version = "Sub2API 0.2.32-gpt62 (commit: 764813cba-gpt62, built: 2026-12-26)"
        runtime.check_version(version, A)
        updated = version.replace("0.2.32", "0.2.33")
        runtime.check_version(updated, A)
        runtime.check_version(updated, A, runtime.BUILD_VERSION)
        with self.assertRaises(ValueError):
            runtime.check_version(version, A, runtime.BUILD_VERSION)
        with self.assertRaises(ValueError):
            runtime.check_version(version + updated, A)
        for wrong in [
            version.replace(A, A + "123"),
            version.replace("0.2.32", "0.2.31"),
            version.replace("-gpt62", ""),
        ]:
            with self.assertRaises(ValueError):
                runtime.check_version(wrong, A)

    def test_health_threshold(self):
        self.assertTrue(pub.probes_ok([True, False, False, True, False]))
        self.assertFalse(pub.probes_ok([True, False, False, False, True]))

    def test_operator_lock_uses_application_database(self):
        env = {"DATABASE_DBNAME": "sub2api_legacy"}
        services = {"sub2api": {"environment": env}}
        with patch.object(guard.sp, "check_output", side_effect=[json.dumps({"services": services}), "1"]) as command:
            self.assertEqual(guard.query("SELECT 1"), "1")
            self.assertEqual(command.call_args.args[0][-1], "sub2api_legacy")
        env["DATABASE_DBNAME"] = ""
        with patch.object(guard.sp, "check_output", return_value=json.dumps({"services": services})):
            with self.assertRaises(RuntimeError):
                guard.query("SELECT 1")

    def test_operator_lock(self):
        with patch.object(guard, "query", return_value=""):
            with self.assertRaises(RuntimeError):
                with guard.operation():
                    self.fail("Busy admin lock allowed")
        with (
            patch.object(guard, "query", side_effect=["17", ""]) as query,
            patch.object(
                guard, "ROOT", Path(self.enterContext(tempfile.TemporaryDirectory()))
            ),
        ):
            with guard.operation() as owner:
                self.assertTrue(owner.startswith("ovh-release-"))
            self.assertIn(owner, query.call_args.args[0])

    def test_test_file_open_check(self):
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        path = root / "binary.test"
        path.write_bytes(b"\x7fELF")
        result = Mock(stdout=str(os.getpid()), stderr=str(path) + ":", returncode=0)
        with patch.object(retention.sp, "run", return_value=result):
            self.assertTrue(retention.unused(path))
            result.returncode = 1
            self.assertFalse(retention.unused(path))
            result.returncode = 0
            result.stdout += " 200"
            self.assertFalse(retention.unused(path))
            result.stdout = str(os.getpid())
            result.stderr += "operation failed"
            self.assertFalse(retention.unused(path))

    def test_ui_commit_graph_and_digests(self):
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        (root / ".vite").mkdir()
        (root / "index.html").write_text('<script src="/entry.js"></script>')
        (root / "entry.js").write_text("entry")
        graph = {
            "index.html": {"file": "entry.js", "dynamicImports": ["page"]},
            "page": {"file": "part.js"},
        }
        (root / ".vite/manifest.json").write_text(json.dumps(graph))

        def record():
            (root / "ovh-ui.json").write_text(
                json.dumps(dict(commit="a" * 40, files=ui.inventory(root)))
            )

        record()
        with self.assertRaises(ValueError):
            ui.validate(root, "a" * 40)
        (root / "part.js").write_text("page")
        record()
        ui.validate(root, "a" * 40)
        with self.assertRaises(ValueError):
            ui.validate(root, "b" * 40)
        (root / "part.js").write_text("stale")
        with self.assertRaises(ValueError):
            ui.validate(root, "a" * 40)

    def test_resources_match_before_replacement(self):
        result = {name: "unexpected" for name in runtime.FILES}
        with (
            patch.object(runtime, "live_files", return_value=result),
            patch.object(runtime.sp, "check_output", return_value=b"wrong"),
            patch.object(runtime.sp, "run") as install,
        ):
            with self.assertRaises(RuntimeError):
                runtime.sync_resources(
                    {"resources": {n: "expected" for n in runtime.FILES}, "image": "id"}
                )
            install.assert_not_called()


class WorkerTests(unittest.TestCase):
    def test_ambiguous_workers_and_replaced_boot(self):
        with patch.object(rel, "worker_pids", return_value=["42", "57"]):
            self.assertIsNone(rel.serving("old"))
        with (
            patch.object(rel, "worker_pids", return_value=["42"]),
            patch.object(rel, "digest", return_value="old"),
            patch.object(rel, "boot_id", side_effect=["a", "b", "b", "b"]),
        ):
            self.assertIsNone(rel.serving("old"))
            self.assertEqual(rel.serving("old"), "b")


class ReleaseTests(unittest.TestCase):
    def setUp(self):
        tmp = self.enterContext(tempfile.TemporaryDirectory())
        root = Path(tmp).resolve()
        self.compose = root / "compose"
        self.managed = root / "managed"
        self.managed.mkdir()
        self.journal = root / "transaction"
        self.tags = {}
        self.hashes = {}
        self.removed = []
        self.enterContext(patch.object(pub.runtime, "sync_resources"))
        self.enterContext(patch.object(runtime, "live_files", return_value={}))
        self.enterContext(patch.object(runtime, "image_files", return_value=("", {})))
        self.swap = Mock(side_effect=self.switch)
        for module in (rel, pub):
            for key, value in dict(
                COMPOSE=self.compose,
                MANAGED=self.managed,
                TRANSACTION=self.journal,
                run=self.run_command,
                boot_id=lambda: "stable",
                installed=lambda: self.disk,
                serving=lambda checksum: self.workers == [checksum],
            ).items():
                self.enterContext(patch.object(module, key, value))
        self.enterContext(patch.object(pub, "swap", self.swap))
        if sys.platform == "win32":
            for module in (pub, rel):
                self.enterContext(patch.object(module, "sync_dir"))
        self.make(A, A, 1)
        self.make(B, A)
        self.activate(A)

    def run_command(self, *args):
        if args[:2] == ("docker", "compose"):
            return json.dumps(
                {
                    "services": {
                        "sub2api": {
                            "image": Path(args[args.index("-f") + 1])
                            .read_text()
                            .splitlines()[0]
                        }
                    }
                }
            )
        if args[:2] == ("docker", "cp"):
            Path(args[-1]).write_bytes(
                (self.managed / rel.current() / "sub2api").read_bytes()
            )
            return ""
        if args[:2] == ("docker", "run"):
            return self.hashes[args[-2]]
        if args[:2] == ("docker", "tag"):
            self.tags[args[-1]] = args[-2]
            return ""
        if args[:3] == ("docker", "image", "inspect"):
            return json.dumps([{"Id": self.tags[args[-1]]}])
        if args[:3] == ("docker", "image", "ls"):
            return self.tags.get(args[-1], "")
        if args[:3] == ("docker", "image", "rm"):
            self.removed.append(self.tags.pop(args[-1]))
            return ""
        if args[:2] == ("docker", "ps"):
            return ""
        raise AssertionError(args)

    def make(self, sha, previous, when=None):
        folder = self.managed / sha
        folder.mkdir()
        binary = folder / "sub2api"
        binary.write_bytes(sha.encode())
        image = "sha256:" + rel.digest(binary)
        self.tags[rel.TAG + sha] = image
        self.hashes[image] = rel.digest(binary)
        data = dict(sha=sha, previous=previous, image=image, binary=rel.digest(binary))
        (folder / "manifest.json").write_text(json.dumps(data))
        (folder / "qa.log").write_text(
            "RELOAD AND RETENTION PASSED\nQA PASSED\nisolated resources removed\n"
        )
        if when:
            (folder / "live").write_text(str(when))
            if sha != previous:
                backup = folder / "rollback"
                backup.mkdir()
                (backup / "sub2api").write_bytes(previous.encode())
                (backup / "docker-compose.yml").write_text(rel.TAG + previous)

    def switch(self, binary, sha, lock, abort=None):
        self.disk = rel.digest(binary)
        self.workers = [self.disk]

    def activate(self, sha):
        self.compose.write_text(rel.TAG + sha)
        self.switch(self.managed / sha / "sub2api", sha, None)

    def test_cross_version_publish_rollback(self):
        data = dict(rel.manifest(B), version="0.2.33")
        (self.managed / B / "manifest.json").write_text(json.dumps(data))
        self.tags[rel.image_tag(data)] = self.tags.pop(rel.TAG + B)
        pub.promote(B, False, None)
        self.assertEqual(self.compose.read_text(), "sub2api:v0.2.33-gpt62-" + B)
        rel.cleanup(dry_run=True)
        pub.promote(B, True, None)
        self.assertEqual(self.compose.read_text(), rel.TAG + A)

    def test_qa_evidence(self):
        folder = self.managed / B
        data = rel.manifest(B)
        log = folder / "qa.log"
        data["qa"] = rel.qa_record(log, data)
        rel.check_qa(folder, data)
        with self.assertRaises(RuntimeError):
            rel.check_qa(folder, dict(data, image="other"))
        log.write_text("different run\n" + log.read_text())
        with self.assertRaises(RuntimeError):
            rel.check_qa(folder, data)
        log.write_text("QA PASSED\nQA FAILED: phase two\n")
        with self.assertRaises(RuntimeError):
            pub.promote(B, False, None)

    def test_failed_candidate_retention(self):
        self.swap.side_effect = OSError
        with self.assertRaises(OSError):
            pub.promote(B, False, None)
        self.assertTrue((self.managed / B / "rolled-back").is_file())
        self.assertFalse((self.managed / B / "live").exists())
        self.expire_old_candidate()
        self.assertFalse((self.managed / B / "rollback/sub2api").exists())

    def test_candidate_retention(self):
        self.expire_old_candidate()

    def expire_old_candidate(self):
        self.make(C, A)
        self.make(D, A)
        for i, sha in enumerate([B, C, D]):
            old = time.time() - 4 * 86400 + i
            os.utime(self.managed / sha, (old, old))
        rel.cleanup(True)
        self.assertFalse(self.removed)
        rel.cleanup()
        self.assertEqual(self.removed, [rel.manifest(B)["image"]])
        self.assertTrue((self.managed / B / "expired-candidate").exists())
        rel.cleanup()
        self.assertEqual(len(self.removed), 1)

    def test_publish_and_rollback(self):
        pub.promote(B, False, None)
        self.assertEqual(rel.current(), B)
        pub.promote(B, True, None)
        self.assertEqual(rel.current(), A)
        self.assertFalse(self.journal.exists())
        pub.promote(B, False, None)

    def test_late_ready_or_draining_cannot_certify_rollback(self):
        pub.promote(B, False, None)
        self.disk = rel.manifest(A)["binary"]
        self.workers.append(self.disk)
        self.swap.side_effect = None
        with self.assertRaises(RuntimeError):
            pub.promote(B, True, None)
        self.assertFalse((self.managed / B / "rolled-back").exists())
        self.assertTrue(self.journal.exists())
        self.workers = [rel.manifest(B)["binary"]]
        self.swap.side_effect = self.switch
        pub.recover(None)
        self.assertEqual(self.workers, [self.disk])
        self.assertFalse(self.journal.exists())

    def test_interrupted_after_swap(self):
        with patch.object(pub, "finish", side_effect=OSError):
            with self.assertRaises(OSError):
                pub.promote(B, False, None)
        self.assertEqual(rel.current(), B)
        with self.assertRaises(RuntimeError):
            rel.cleanup()
        pub.recover(None)
        pub.recover(None)
        self.assertEqual(rel.current(), A)
        self.assertFalse(self.journal.exists())

    def test_failure_during_swap_and_restore(self):
        def fail(binary, sha, lock, abort=None):
            if sha == B:
                self.switch(binary, sha, lock)
            raise OSError

        self.swap.side_effect = fail
        with self.assertRaises(OSError):
            pub.promote(B, False, None)
        self.assertTrue(self.journal.is_file())
        self.swap.side_effect = self.switch
        pub.recover(None)
        self.assertEqual(self.disk, rel.manifest(A)["binary"])

    def test_external_compose_edit(self):
        def race(binary, sha, lock, abort=None):
            self.switch(binary, sha, lock)
            self.compose.write_text(rel.TAG + C)

        self.swap.side_effect = race
        with self.assertRaises(RuntimeError):
            pub.promote(B, False, None)
        self.assertEqual(rel.current(), C)
        self.assertTrue(self.journal.exists())
        self.assertFalse((self.managed / B / "live").exists())

    def test_changed_rollback_tag(self):
        pub.promote(B, False, None)
        self.tags[rel.TAG + A] = "sha256:" + "0" * 64
        with self.assertRaises(RuntimeError):
            pub.promote(B, True, None)
        self.assertEqual(rel.current(), B)

    def test_other_service_tag(self):
        services = {"sub2api": {"image": "other"}, "sidecar": {"image": rel.TAG + A}}
        with patch.object(rel, "run", return_value=json.dumps({"services": services})):
            with self.assertRaises(RuntimeError):
                rel.current()

    def test_resume_tag_failure(self):
        pending = self.managed / (".staged-" + B)
        (self.managed / B).rename(pending)
        del self.tags[rel.TAG + B]

        def fail_tag(*args):
            if args[:2] == ("docker", "tag"):
                raise OSError
            return self.run_command(*args)

        with patch.object(rel, "run", side_effect=fail_tag):
            with self.assertRaises(OSError):
                rel.stage(B, self.managed, False)
        self.assertTrue(pending.is_dir())
        rel.stage(B, self.managed, False)
        rel.stage(B, self.managed, False)
        self.assertEqual(self.tags[rel.TAG + B], rel.manifest(B)["image"])

    def history(self, previous=C):
        pub.promote(B, False, None)
        (self.managed / B / "live").write_text("2")
        self.make(C, B, 3)
        self.make(D, previous, 4)
        self.activate(D)

    def test_missing_manifest_blocks_all_gc(self):
        self.history(A)
        (self.managed / D / "manifest.json").unlink()
        with self.assertRaises(FileNotFoundError):
            rel.cleanup()
        self.assertFalse(self.removed)

    def test_commented_backup_tag_is_not_a_rollback(self):
        self.history()
        config = self.managed / D / "rollback/docker-compose.yml"
        config.write_text(rel.TAG + A + "\n# " + rel.TAG + C)
        with self.assertRaises(RuntimeError):
            rel.cleanup()
        self.assertFalse(self.removed)
        with self.assertRaises(RuntimeError):
            pub.promote(D, True, None)
        self.assertFalse(self.journal.exists())

    def test_repeated_adoption_checks_live_state(self):
        rel.stage(A, self.managed, True)
        with patch.object(runtime, "live_files", return_value={"drift": "yes"}):
            with self.assertRaisesRegex(RuntimeError, "Adoption baseline changed"):
                rel.stage(A, self.managed, True)
        self.workers.clear()
        with self.assertRaisesRegex(RuntimeError, "Adoption baseline changed"):
            rel.stage(A, self.managed, True)

    def test_retry_legacy_adoption(self):
        source = self.managed / "original"
        source.write_bytes(A.encode())
        legacy = "sha256:" + "4" * 64
        self.tags[rel.TAG + A] = legacy
        self.tags["sub2api:legacy-" + A] = legacy
        self.hashes[legacy] = self.disk
        data = rel.manifest(A)
        # Stop at the fresh-build preflight, before invoking any Docker command.
        with patch.object(rel, "image", wraps=rel.image) as inspect:
            with self.assertRaises(KeyError):
                rel.stage(A, source, True)
            inspect.assert_called_with(rel.BASE)
        pending = self.managed / (".staged-" + A)
        (self.managed / (".untagged-" + A)).rename(pending)
        data["original"] = legacy
        (pending / "manifest.json").write_text(json.dumps(data))
        with patch.object(runtime, "live_files", return_value={"drift": "yes"}):
            with self.assertRaises(RuntimeError):
                rel.stage(A, source, True)
        rel.stage(A, source, True)
        self.assertEqual(self.tags[rel.TAG + A], data["image"])
        self.assertEqual(self.tags["sub2api:legacy-" + A], legacy)

    def test_missing_second_rollback_image(self):
        self.history()
        self.tags[rel.TAG + B] = "changed"
        with self.assertRaises(RuntimeError):
            rel.cleanup()
        self.assertFalse(self.removed)

    def test_gc_after_two_rollbacks_and_new_branch(self):
        self.history()
        rel.cleanup()
        pub.promote(D, True, None)
        rel.cleanup()
        pub.promote(C, True, None)
        rel.cleanup()
        self.make("eeeeeeeee", B)
        pub.promote("eeeeeeeee", False, None)
        rel.cleanup()
        self.assertTrue((self.managed / B / "sub2api").exists())
        (self.managed / A / "retired").unlink()
        with self.assertRaisesRegex(RuntimeError, "Broken rollback chain"):
            rel.cleanup()

    def test_requalify_unpublished_after_baseline_change(self):
        self.make(C, A)
        folder = self.managed / C
        stale = rel.manifest(C)
        pub.prepare_backup(folder, rel.manifest(A), (rel.TAG + A).encode())
        (folder / "rolled-back").touch()
        pub.promote(B, False, None)

        def git(*args):
            if args[0] != "git":
                return self.run_command(*args)
            if "rev-parse" in args:
                return C + "0" * 31
            self.assertEqual(args[-2], B)
            return ""

        report = self.managed / (C + ".qa.log")
        with (
            patch.object(rel, "run", side_effect=git),
            patch.object(rel, "run_qa", return_value=report),
        ):
            report.write_text("QA FAILED")
            with self.assertRaises(RuntimeError):
                rel.stage(C, self.managed, False)
            self.assertEqual(rel.manifest(C), stale)
            rel.check_qa(folder, stale)
            report.write_text((folder / "qa.log").read_text())
            rel.stage(C, self.managed, False)
            self.assertEqual(rel.manifest(C)["previous"], B)
            self.assertFalse((folder / "rollback").exists())
            pub.promote(C, False, None)
            pub.promote(C, True, None)
            self.assertEqual(rel.current(), B)
            with self.assertRaises(RuntimeError):
                rel.requalify(folder, rel.manifest(C), A, ())

    def test_divergent_candidate_refused_before_qa(self):
        self.make(C, A)
        pub.promote(B, False, None)

        def git(*args):
            if "merge-base" in args:
                raise pub.sp.CalledProcessError(1, "git")
            if "rev-parse" in args:
                return C + "0" * 31
            return self.run_command(*args)

        with (
            patch.object(rel, "run", side_effect=git),
            patch.object(rel, "run_qa") as qa,
        ):
            with self.assertRaises(pub.sp.CalledProcessError):
                rel.stage(C, self.managed, False)
            qa.assert_not_called()
        self.assertEqual(rel.manifest(C)["previous"], A)

    def test_stopped_container_recovers_after_failed_recreation(self):
        pub.promote(B, False, None)

        def docker(*args):
            if args[:2] == ("docker", "ps"):
                return "id"
            if args[:2] == ("docker", "inspect"):
                return "restarting"
            return self.run_command(*args)

        def offline(*args):
            raise pub.sp.CalledProcessError(1, "docker exec")

        def rebuild(old, before, lock):
            self.assertEqual(rel.current(), A)
            self.activate(A)

        with (
            patch.object(pub, "run", side_effect=docker),
            patch.object(pub, "installed", side_effect=offline),
        ):
            with patch.object(pub, "recreate", side_effect=OSError):
                with self.assertRaises(OSError):
                    pub.promote(B, True, None)
            self.assertTrue(self.journal.exists())
            self.assertEqual(rel.current(), A)
            with patch.object(pub, "recreate", side_effect=rebuild):
                pub.recover(None)
        self.assertFalse(self.journal.exists())
        self.assertEqual(rel.current(), A)

    def test_probe_failure_stops_swap_before_recovery(self):
        def blocked(binary, sha, lock, abort=None):
            if sha == A:
                return self.switch(binary, sha, lock)
            self.switch(binary, sha, lock)
            end = time.monotonic() + 3
            while not abort.exists() and time.monotonic() < end:
                time.sleep(0.02)
            self.assertTrue(abort.exists())
            raise pub.sp.CalledProcessError(1, "swap")

        self.swap.side_effect = blocked
        with patch.object(
            pub, "boot_id", side_effect=[None, None, None, "healthy", "healthy"]
        ):
            with self.assertRaises(pub.HealthFailure):
                pub.promote(B, False, None)
        self.assertEqual(rel.current(), A)
        self.assertFalse(self.journal.exists())

    def test_restart_between_exec_and_inspect(self):
        old = rel.manifest(A)
        staged = rel.manifest(B)
        with (
            patch.object(
                pub,
                "installed",
                side_effect=[pub.sp.CalledProcessError(1, "docker"), old["binary"]],
            ),
            patch.object(pub, "run", side_effect=["id", "running"]),
        ):
            self.assertEqual(pub.rollback_binary(old, staged), old["binary"])

    def test_restart_after_resource_sync(self):
        pub.promote(B, False, None)
        candidate = self.disk
        with (
            patch.object(
                pub,
                "installed",
                side_effect=[
                    candidate,
                    candidate,
                    pub.sp.CalledProcessError(1, "docker exec"),
                    candidate,
                ],
            ),
            patch.object(pub, "run", side_effect=["id", "running"]),
            patch.object(pub, "recreate") as cold,
        ):
            pub.promote(B, True, None)
            cold.assert_not_called()
        self.assertEqual(rel.current(), A)
        self.assertFalse(self.journal.exists())

    def test_restart_during_resource_sync(self):
        pub.promote(B, False, None)
        runtime.sync_resources.side_effect = [
            pub.sp.CalledProcessError(1, "docker exec"),
            None,
        ]
        pub.promote(B, True, None)
        self.assertFalse(self.journal.exists())
        self.assertEqual(rel.current(), A)

    def test_recovery_swap_interrupted_by_health_failure(self):
        pub.promote(B, False, None)

        def blocked(binary, sha, lock, abort):
            end = time.monotonic() + 3
            while not abort.exists() and time.monotonic() < end:
                time.sleep(0.02)
            self.assertTrue(abort.exists())
            raise pub.sp.CalledProcessError(1, "swap")

        self.swap.side_effect = blocked
        with (
            patch.object(pub, "boot_id", side_effect=["healthy", None, None, None]),
            patch.object(
                pub, "recreate", side_effect=lambda *_: self.activate(A)
            ) as cold,
        ):
            pub.promote(B, True, None)
            cold.assert_called_once()
        self.assertFalse(self.journal.exists())
        self.assertEqual(rel.current(), A)

    def test_gc_with_unexpected_workers(self):
        self.history()
        self.workers.append(rel.manifest(A)["binary"])
        with self.assertRaises(RuntimeError):
            rel.cleanup()
        self.assertFalse(self.removed)

    def test_gc_branch_preserves_direct_dependency(self):
        self.history(A)
        rel.cleanup()
        self.assertFalse(self.removed)

    def test_gc_dry_run_then_repeat(self):
        self.history()
        rel.cleanup(dry_run=True)
        self.assertFalse(self.removed)
        rel.cleanup()
        rel.cleanup()
        self.assertEqual(self.removed, [rel.manifest(A)["image"]])


if __name__ == "__main__":
    unittest.main()
