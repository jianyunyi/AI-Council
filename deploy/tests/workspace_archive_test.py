#!/usr/bin/env python3
"""Offline behavioral tests; no Docker, PowerShell, network or pip required."""

import copy
import importlib.util
import json
import os
from pathlib import Path
import stat
import struct
import subprocess
import sys
import tempfile
import unittest
from unittest import mock
import warnings
import zipfile

sys.dont_write_bytecode = True
SCRIPT = Path(__file__).absolute().parents[1] / "workspace_archive.py"
spec = importlib.util.spec_from_file_location("workspace_archive", SCRIPT)
wa = importlib.util.module_from_spec(spec)
spec.loader.exec_module(wa)


class WorkspaceArchiveTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix=".workspace-archive-test-", dir=SCRIPT.parent.parent)
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.source = self.root / "source"
        self.source.mkdir()
        self.backups = self.root / "backups"
        self.destination = self.root / "restored"
        self.data = b"hello\x00binary\xff\r\n"
        (self.source / "file.bin").write_bytes(self.data)

    def archive(self):
        return wa.backup(self.source, self.backups, "workspace.zip")

    def contents(self, archive):
        with zipfile.ZipFile(archive) as source:
            return [(info, source.read(info)) for info in source.infolist()]

    def rewrite(self, source, change):
        entries = self.contents(source)
        entries = change(entries)
        target = self.root / "changed.zip"
        with warnings.catch_warnings():
            warnings.simplefilter("ignore", UserWarning)
            with zipfile.ZipFile(target, "w") as output:
                for info, data in entries:
                    output.writestr(info, data)
        return target

    def edit_manifest(self, archive, edit):
        def change(entries):
            for index, (info, data) in enumerate(entries):
                if info.filename == wa.MANIFEST:
                    manifest = json.loads(data)
                    edit(manifest)
                    entries[index] = (info, json.dumps(manifest).encode())
            return entries
        return self.rewrite(archive, change)

    def assert_clean(self):
        self.assertFalse(os.path.lexists(self.destination))
        self.assertEqual(list(self.root.glob(".workspace-restore-*")), [])
        if self.backups.exists():
            self.assertEqual(list(self.backups.glob(".workspace-backup-*")), [])

    def assert_rejected(self, archive):
        with self.assertRaises((wa.ArchiveError, OSError, zipfile.BadZipFile, RuntimeError)):
            wa.restore(archive, self.destination)
        self.assert_clean()

    def test_cli_round_trip_binary_hidden_manifest_and_empty_directories(self):
        (self.source / "empty" / "nested").mkdir(parents=True)
        (self.source / ".hidden").write_text("secret", encoding="utf-8")
        (self.source / "manifest.json").write_text("user manifest", encoding="utf-8")
        (self.source / "metadata").mkdir()
        (self.source / "metadata" / "manifest.json").write_text("also user data", encoding="utf-8")
        binary = bytes(range(256)) * 8193
        (self.source / "large.bin").write_bytes(binary)
        for arguments in (
            ["backup", "--workspace-directory", str(self.source), "--backup-directory", str(self.backups), "--output", "cli.zip"],
            ["restore", "--archive", str(self.backups / "cli.zip"), "--destination", str(self.destination)],
        ):
            result = subprocess.run([sys.executable, "-B", str(SCRIPT), *arguments], capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.destination / "file.bin").read_bytes(), self.data)
        self.assertEqual((self.destination / "large.bin").read_bytes(), binary)
        self.assertTrue((self.destination / "empty" / "nested").is_dir())
        self.assertEqual((self.destination / "manifest.json").read_text(), "user manifest")
        self.assertEqual((self.destination / "metadata" / "manifest.json").read_text(), "also user data")
        self.assertEqual((self.destination / ".hidden").read_text(), "secret")

    def test_empty_workspace(self):
        (self.source / "file.bin").unlink()
        wa.restore(self.archive(), self.destination)
        self.assertEqual(list(self.destination.iterdir()), [])

    def compose_mock(self, initial, fail_stage=""):
        state = set(initial)
        calls = []
        def run(command, **kwargs):
            arguments = command[6:]
            stage = arguments[0]
            calls.append(arguments)
            if stage == fail_stage:
                return subprocess.CompletedProcess(command, 7, "", "failure")
            if stage == "ps":
                return subprocess.CompletedProcess(command, 0, "\n".join(sorted(state)), "")
            if stage == "stop":
                state.difference_update(arguments[1:])
            elif stage == "start":
                state.update(arguments[1:])
            else:
                self.fail("Unexpected Compose command: " + repr(arguments))
            return subprocess.CompletedProcess(command, 0, "", "")
        return state, calls, run

    def test_compose_quiescence_is_verified_and_prior_running_services_are_restored(self):
        state, calls, run = self.compose_mock({"runner", "web"})
        with mock.patch.object(wa.subprocess, "run", side_effect=run):
            archive = wa.quiesced_compose_backup(self.source, self.backups, "workspace.zip", "test.env", "compose.yml")
        self.assertTrue(archive.is_file())
        self.assertEqual(state, {"runner", "web"})
        self.assertIn(["stop", "runner"], calls)
        self.assertIn(["start", "runner"], calls)
        self.assertGreaterEqual(sum(call[0] == "ps" for call in calls), 4)

    def test_compose_restart_during_scan_rejects_publication_and_restores_services(self):
        state, calls, run = self.compose_mock({"runner", "council"})
        original = wa.verify_source_snapshot
        def restart(*arguments):
            original(*arguments)
            state.add("runner")
        with mock.patch.object(wa.subprocess, "run", side_effect=run), mock.patch.object(wa, "verify_source_snapshot", side_effect=restart):
            with self.assertRaisesRegex(wa.ArchiveError, "not stopped"):
                wa.quiesced_compose_backup(self.source, self.backups, "workspace.zip", "test.env", "compose.yml")
        self.assertEqual(state, {"runner", "council"})
        self.assertFalse((self.backups / "workspace.zip").exists())
        self.assert_clean()

    def test_compose_primary_failure_still_restarts_and_restart_failure_is_reported(self):
        state, calls, run = self.compose_mock({"runner"})
        with mock.patch.object(wa.subprocess, "run", side_effect=run), mock.patch.object(wa, "backup", side_effect=wa.ArchiveError("snapshot failed")):
            with self.assertRaisesRegex(wa.ArchiveError, "snapshot failed"):
                wa.quiesced_compose_backup(self.source, self.backups, "workspace.zip", "test.env", "compose.yml")
        self.assertEqual(state, {"runner"})
        self.assertIn(["start", "runner"], calls)
        state, calls, run = self.compose_mock({"runner"}, fail_stage="start")
        with mock.patch.object(wa.subprocess, "run", side_effect=run), mock.patch.object(wa, "backup", side_effect=wa.ArchiveError("snapshot failed")):
            with self.assertRaisesRegex(wa.ArchiveError, "snapshot failed; restoring writers also failed"):
                wa.quiesced_compose_backup(self.source, self.backups, "workspace.zip", "test.env", "compose.yml")
        self.assertIn(["start", "runner"], calls)

    def test_portable_traversal_fallback_round_trip(self):
        (self.source / "empty").mkdir()
        with mock.patch.object(wa, "SECURE_DIR_FD", False):
            wa.restore(self.archive(), self.destination)
        self.assertEqual((self.destination / "file.bin").read_bytes(), self.data)
        self.assertTrue((self.destination / "empty").is_dir())

    @unittest.skipUnless(os.name == "posix", "POSIX metadata")
    def test_permissions_mtime_and_special_mode_bits_are_bounded(self):
        child = self.source / "empty"
        child.mkdir()
        os.chmod(child, 0o1770)
        os.chmod(self.source / "file.bin", 0o6751)
        os.chmod(self.source, 0o2750)
        timestamp = 1712345678123456789
        for path in (child, self.source / "file.bin", self.source):
            os.utime(path, ns=(timestamp, timestamp))
        wa.restore(self.archive(), self.destination)
        for path, mode in ((self.destination, 0o750), (self.destination / "empty", 0o770), (self.destination / "file.bin", 0o751)):
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), mode)
            self.assertEqual(path.stat().st_mtime_ns, timestamp)

    def test_output_cannot_escape_backup_directory(self):
        for name in ("../escape.zip", str(self.root / "escape.zip"), "sub/file.zip", "sub\\file.zip", "a.zip/", "bad:stream.zip"):
            with self.subTest(name=name), self.assertRaises(wa.ArchiveError):
                wa.backup(self.source, self.backups, name)
            self.assertFalse((self.root / "escape.zip").exists())
        self.assertEqual(list(self.backups.iterdir()), [])

    def test_backup_directory_cannot_be_source_or_normalized_descendant(self):
        for path in (self.source, self.source / "child", self.source / "unused" / ".." / "child"):
            with self.subTest(path=path), self.assertRaises(wa.ArchiveError):
                wa.backup(self.source, path)
        self.assertFalse((self.source / "child").exists())

    def test_existing_backup_is_not_overwritten(self):
        archive = self.archive()
        before = archive.read_bytes()
        with self.assertRaises(wa.ArchiveError):
            self.archive()
        self.assertEqual(archive.read_bytes(), before)
        self.assert_clean()

    def test_backup_entry_count_and_size_limits_rejected_before_publication(self):
        with mock.patch.object(wa, "MAX_ENTRIES", 0):
            with self.assertRaisesRegex(wa.ArchiveError, "entry-count limit"):
                self.archive()
        with mock.patch.object(wa, "MAX_TOTAL_BYTES", len(self.data) - 1):
            with self.assertRaisesRegex(wa.ArchiveError, "total uncompressed-size limit"):
                self.archive()
        self.assertEqual(list(self.backups.iterdir()), [])
        self.assert_clean()

    def test_backup_total_size_limit_is_enforced_while_streaming(self):
        original = wa.os.read
        changed = False

        def grow_during_scan(fd, size):
            nonlocal changed
            block = original(fd, size)
            if block and not changed:
                changed = True
                with open(self.source / "file.bin", "ab") as writer:
                    writer.write(b"extra")
            return block

        with mock.patch.object(wa.os, "read", side_effect=grow_during_scan), mock.patch.object(wa, "MAX_TOTAL_BYTES", len(self.data)):
            with self.assertRaisesRegex(wa.ArchiveError, "total uncompressed-size limit"):
                self.archive()
        self.assertEqual(list(self.backups.iterdir()), [])
        self.assert_clean()

    def test_racing_backup_publication_does_not_overwrite(self):
        link = os.link
        def race(source, target):
            Path(target).write_bytes(b"keep")
            return link(source, target)
        with mock.patch.object(wa.os, "link", side_effect=race), self.assertRaises(FileExistsError):
            self.archive()
        self.assertEqual((self.backups / "workspace.zip").read_bytes(), b"keep")
        self.assert_clean()

    @unittest.skipUnless(hasattr(os, "symlink"), "symlinks unavailable")
    def test_source_file_directory_root_parent_and_dangling_symlinks_are_rejected(self):
        outside = self.root / "outside"
        outside.mkdir()
        (outside / "secret").write_text("outside")
        for target in (outside / "secret", outside, self.root / "missing"):
            link = self.source / "link"
            link.symlink_to(target, target_is_directory=target.is_dir())
            with self.subTest(target=target), self.assertRaises((wa.ArchiveError, OSError)):
                self.archive()
            link.unlink()
            self.assert_clean()
        root_link = self.root / "root-link"
        root_link.symlink_to(self.source, target_is_directory=True)
        for path in (root_link, root_link / "child" / ".."):
            with self.subTest(path=path), self.assertRaises((wa.ArchiveError, OSError)):
                wa.backup(path, self.backups)
        parent_link = self.root / "parent-link"
        parent_link.symlink_to(self.root, target_is_directory=True)
        with self.assertRaises(wa.ArchiveError):
            wa.backup(parent_link / "source", self.backups)

    @unittest.skipUnless(hasattr(os, "symlink"), "symlinks unavailable")
    def test_backup_and_restore_linked_parents_are_rejected(self):
        link = self.root / "link"
        link.symlink_to(self.source, target_is_directory=True)
        with self.assertRaises(wa.ArchiveError):
            wa.backup(self.source, link / "backup")
        archive = self.archive()
        with self.assertRaises(wa.ArchiveError):
            wa.restore(archive, link / "restored")
        archive_link = self.root / "archive-link"
        archive_link.symlink_to(archive)
        self.assert_rejected(archive_link)

    @unittest.skipUnless(hasattr(os, "mkfifo"), "FIFO unavailable")
    def test_special_source_file_rejected_and_temp_removed(self):
        os.mkfifo(self.source / "pipe")
        with self.assertRaises(wa.ArchiveError):
            self.archive()
        self.assertEqual(list(self.backups.iterdir()), [])

    @unittest.skipUnless(wa.SECURE_DIR_FD, "relative no-follow directory opens unavailable")
    def test_source_directory_replaced_with_symlink_cannot_redirect_backup(self):
        child = self.source / "child"
        child.mkdir()
        outside = self.root / "outside"
        outside.mkdir()
        (outside / "secret").write_bytes(b"must not read")
        original = wa.open_checked
        def replace(path, directory=False, dir_fd=None, expected=None):
            if path == "child" and directory:
                child.rename(self.source / "old-child")
                child.symlink_to(outside, target_is_directory=True)
            return original(path, directory, dir_fd, expected)
        with mock.patch.object(wa, "open_checked", side_effect=replace), self.assertRaises(OSError):
            self.archive()
        self.assertEqual(list(self.backups.iterdir()), [])

    def test_changed_file_is_rejected_and_temp_removed(self):
        original = os.read
        changed = False
        def mutate(fd, size):
            nonlocal changed
            block = original(fd, size)
            if block and not changed:
                changed = True
                with open(self.source / "file.bin", "ab") as writer:
                    writer.write(b"concurrent change")
            return block
        with mock.patch.object(wa.os, "read", side_effect=mutate), self.assertRaises(wa.ArchiveError):
            self.archive()
        self.assertEqual(list(self.backups.iterdir()), [])

    def test_change_to_earlier_file_while_scanning_later_file_is_rejected(self):
        (self.source / "z-later.bin").write_bytes(b"later")
        original = os.read
        changed = False
        def mutate(fd, size):
            nonlocal changed
            block = original(fd, size)
            if block == b"later" and not changed:
                changed = True
                with open(self.source / "file.bin", "ab") as writer:
                    writer.write(b"changed after its first read")
            return block
        with mock.patch.object(wa.os, "read", side_effect=mutate), self.assertRaises(wa.ArchiveError):
            self.archive()
        self.assertEqual(list(self.backups.iterdir()), [])

    def test_source_case_or_unicode_normalization_collisions_rejected(self):
        for first, second in (("A", "a"), ("é", "e\u0301")):
            a, b = self.source / first, self.source / second
            a.write_bytes(b"1")
            b.write_bytes(b"2")
            if len(list(self.source.iterdir())) < 3:
                self.skipTest("Filesystem normalizes these names")
            with self.subTest(names=(first, second)), self.assertRaises(wa.ArchiveError):
                self.archive()
            a.unlink()
            b.unlink()
            self.assert_clean()

    def test_restore_rejects_traversal_absolute_windows_and_noncanonical_names(self):
        archive = self.archive()
        names = ("../escape", "/escape", "workspace/../escape", "workspace/a/../../escape", "workspace/./file",
                 "workspace//file", "workspace/C:/file", "workspace/\\server\\file", "workspace/trailing. ",
                 "workspace/CON", "workspace/CONIN$", "workspace/COM¹", "workspace/file:stream", "workspace/../empty/")
        for name in names:
            with self.subTest(name=name):
                changed = self.rewrite(archive, lambda entries: entries + [(wa.zip_info(name), b"x")])
                self.assert_rejected(changed)
                self.assertFalse((self.root / "escape").exists())

    def test_duplicate_manifest_zip_members_and_manifest_paths_rejected(self):
        archive = self.archive()
        for name in (wa.MANIFEST, "workspace/file.bin", "METADATA/manifest.json", "workspace/FILE.bin"):
            with self.subTest(name=name):
                changed = self.rewrite(archive, lambda entries: entries + [(wa.zip_info(name), b"{}")])
                self.assert_rejected(changed)
        changed = self.edit_manifest(archive, lambda value: value["entries"].append(copy.deepcopy(value["entries"][0])))
        self.assert_rejected(changed)

    def test_entry_count_limit_is_checked_before_staging(self):
        archive = self.archive()
        with mock.patch.object(wa, "MAX_ENTRIES", 0):
            self.assert_rejected(archive)
        self.assertEqual(list(self.root.glob(".workspace-restore-*")), [])

    def test_central_directory_limits_are_checked_before_zipfile_allocation(self):
        archive = self.archive()
        data = bytearray(archive.read_bytes())
        offset = data.rfind(b"PK\x05\x06")
        for field_offset, value, format in ((8, 1001, "<H"), (12, wa.MAX_CENTRAL_DIRECTORY + 1, "<I")):
            changed = bytearray(data)
            if field_offset == 8:
                struct.pack_into(format, changed, offset + 8, value)
                struct.pack_into(format, changed, offset + 10, value)
            else:
                struct.pack_into(format, changed, offset + field_offset, value)
            invalid = self.root / "too-many.zip"
            invalid.write_bytes(changed)
            with mock.patch.object(wa, "MAX_ENTRIES", 100), mock.patch.object(wa.zipfile, "ZipFile", side_effect=AssertionError("allocated ZIP entries too soon")):
                with self.assertRaises(wa.ArchiveError):
                    wa.restore(invalid, self.destination)
            self.assert_clean()

    def test_total_uncompressed_size_limit_is_checked_before_staging(self):
        archive = self.archive()
        with mock.patch.object(wa, "MAX_TOTAL_BYTES", len(self.data) - 1):
            self.assert_rejected(archive)
        self.assertEqual(list(self.root.glob(".workspace-restore-*")), [])

    def test_total_uncompressed_size_is_enforced_while_streaming(self):
        archive = self.archive()
        # Add a second declared file and ZIP member with actual data.
        def add_second(manifest):
            item = copy.deepcopy(manifest["entries"][0])
            item["path"] = "second.bin"
            item["size"] = len(self.data)
            item["sha256"] = __import__("hashlib").sha256(self.data).hexdigest()
            manifest["entries"].append(item)
        changed = self.edit_manifest(archive, add_second)
        changed = self.rewrite(changed, lambda entries: entries + [(wa.zip_info("workspace/second.bin"), self.data)])
        original = wa.read_manifest
        def relaxed_preflight(zip_archive):
            with mock.patch.object(wa, "MAX_TOTAL_BYTES", 10**9):
                return original(zip_archive)
        with mock.patch.object(wa, "MAX_TOTAL_BYTES", len(self.data) + 1), mock.patch.object(wa, "read_manifest", side_effect=relaxed_preflight):
            self.assert_rejected(changed)

    def test_duplicate_json_keys_and_manifest_type_or_mode_errors_rejected(self):
        archive = self.archive()
        def duplicate(entries):
            return [(info, data.replace(b'"version":1', b'"version":1,"version":1')) if info.filename == wa.MANIFEST else (info, data)
                    for info, data in entries]
        self.assert_rejected(self.rewrite(archive, duplicate))
        for field, value in (("mode", 0o4755), ("mode", True), ("mtime_ns", "bad"), ("size", -1), ("sha256", "oops")):
            with self.subTest(field=field):
                self.assert_rejected(self.edit_manifest(archive, lambda manifest: manifest["entries"][0].update({field: value})))

    def test_unicode_archive_collision_and_file_directory_conflict_rejected(self):
        archive = self.archive()
        changed = self.rewrite(archive, lambda entries: entries + [(wa.zip_info("workspace/é"), b""), (wa.zip_info("workspace/e\u0301"), b"")])
        self.assert_rejected(changed)
        changed = self.rewrite(archive, lambda entries: entries + [(wa.zip_info("workspace/file.bin", directory=True), b"")])
        self.assert_rejected(changed)

    def test_zip_symlink_and_special_file_rejected(self):
        archive = self.archive()
        for kind in (stat.S_IFLNK, stat.S_IFIFO):
            entry = wa.zip_info("workspace/link")
            entry.external_attr = (kind | 0o777) << 16
            with self.subTest(kind=kind):
                self.assert_rejected(self.rewrite(archive, lambda entries: entries + [(entry, b"outside")]))

    def test_manifest_missing_extra_payload_missing_parent_and_size_mismatch_rejected(self):
        archive = self.archive()
        self.assert_rejected(self.rewrite(archive, lambda entries: [(info, data) for info, data in entries if info.filename != wa.MANIFEST]))
        self.assert_rejected(self.rewrite(archive, lambda entries: entries + [(wa.zip_info("workspace/extra"), b"extra")]))
        self.assert_rejected(self.edit_manifest(archive, lambda manifest: manifest["entries"][0].update(size=999)))
        def nested(entries):
            changed = []
            for info, data in entries:
                if info.filename == "workspace/file.bin":
                    info = wa.zip_info("workspace/missing/file.bin")
                if info.filename == wa.MANIFEST:
                    manifest = json.loads(data)
                    manifest["entries"][0]["path"] = "missing/file.bin"
                    data = json.dumps(manifest).encode()
                changed.append((info, data))
            return changed
        self.assert_rejected(self.rewrite(archive, nested))

    def test_checksum_tamper_rejected_after_extraction_and_staging_cleaned(self):
        archive = self.archive()
        changed = self.rewrite(archive, lambda entries: [(info, b"x" * len(data)) if info.filename == "workspace/file.bin" else (info, data)
                                                        for info, data in entries])
        self.assert_rejected(changed)

    def test_directory_zip_crc_tamper_rejected(self):
        (self.source / "empty").mkdir()
        archive = self.archive()
        data = bytearray(archive.read_bytes())
        offset = 0
        while True:
            offset = data.find(b"PK\x01\x02", offset)
            self.assertGreaterEqual(offset, 0, "directory central header not found")
            name_length, extra_length, comment_length = struct.unpack_from("<HHH", data, offset + 28)
            name = data[offset + 46:offset + 46 + name_length]
            if name == b"workspace/empty/":
                struct.pack_into("<I", data, offset + 16, 1)  # Wrong CRC for an empty entry.
                break
            offset += 46 + name_length + extra_length + comment_length
        changed = self.root / "bad-directory-crc.zip"
        changed.write_bytes(data)
        self.assert_rejected(changed)

    def test_existing_restore_destination_is_never_modified(self):
        archive = self.archive()
        self.destination.mkdir()
        (self.destination / "keep").write_bytes(b"keep")
        with self.assertRaises(wa.ArchiveError):
            wa.restore(archive, self.destination)
        self.assertEqual((self.destination / "keep").read_bytes(), b"keep")
        (self.destination / "keep").unlink()
        self.destination.rmdir()
        self.destination.write_bytes(b"keep-file")
        with self.assertRaises(wa.ArchiveError):
            wa.restore(archive, self.destination)
        self.assertEqual(self.destination.read_bytes(), b"keep-file")

    @unittest.skipUnless(hasattr(os, "symlink"), "symlinks unavailable")
    def test_dangling_restore_destination_rejected(self):
        archive = self.archive()
        self.destination.symlink_to(self.root / "not-there")
        with self.assertRaises(wa.ArchiveError):
            wa.restore(archive, self.destination)
        self.assertTrue(self.destination.is_symlink())

    def test_restore_publication_race_preserves_existing_destination_and_cleans_restricted_staging(self):
        (self.source / "restricted").mkdir()
        archive = self.archive()
        archive = self.edit_manifest(archive, lambda manifest: [item.update(mode=0) for item in manifest["entries"] if item["type"] == "directory"])
        publish = wa.publish_directory
        def race(staging, destination):
            destination.mkdir()
            return publish(staging, destination)
        with mock.patch.object(wa, "publish_directory", side_effect=race), self.assertRaises(FileExistsError):
            wa.restore(archive, self.destination)
        self.assertEqual(list(self.destination.iterdir()), [])
        self.assertEqual(list(self.root.glob(".workspace-restore-*")), [])

    def test_environment_quotes_comments_precedence_and_complex_values(self):
        env = self.root / "deploy.env"
        env.write_text("WORKSPACE_DIRECTORY='../from env' # comment\n", encoding="utf-8")
        with mock.patch.dict(os.environ, {}, clear=True):
            self.assertEqual(wa.read_env_workspace(env), "../from env")
            env.write_text("WORKSPACE_DIRECTORY=../plain # comment\n", encoding="utf-8")
            self.assertEqual(wa.read_env_workspace(env), "../plain")
            env.write_text("WORKSPACE_DIRECTORY=${HOME}/workspaces\n", encoding="utf-8")
            with self.assertRaises(wa.ArchiveError):
                wa.read_env_workspace(env)
        with mock.patch.dict(os.environ, {"WORKSPACE_DIRECTORY": str(self.source)}):
            self.assertEqual(wa.workspace_path(None, env), self.source)
            self.assertEqual(wa.workspace_path(str(self.source), env), self.source)
        with mock.patch.dict(os.environ, {"WORKSPACE_DIRECTORY": ""}):
            self.assertEqual(wa.read_env_workspace(env), "../workspaces")

    def test_relative_workspace_directory_resolves_from_selected_compose_file(self):
        compose_dir = self.root / "custom-compose"
        workspace = compose_dir / "relative-workspace"
        compose_dir.mkdir()
        workspace.mkdir()
        compose = compose_dir / "compose.yml"
        compose.write_text("services: {}\n", encoding="utf-8")
        env = compose_dir / ".env"
        env.write_text("WORKSPACE_DIRECTORY=./relative-workspace\n", encoding="utf-8")
        with mock.patch.dict(os.environ, {}, clear=True):
            self.assertEqual(wa.workspace_path(None, env, compose), workspace)


if __name__ == "__main__":
    unittest.main(verbosity=2)
