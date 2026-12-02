#!/usr/bin/env python3
"""Dedicated external workspace archive; Python standard library only.

Run with all workspace writers stopped. A final source verification catches
many changes during the scan but cannot make this an atomic snapshot. This is
neither application-consistent nor authenticated/encrypted. See compose-production.md.
"""

import argparse
import ctypes
import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import struct
import subprocess
import sys
import tempfile
import unicodedata
import zipfile


MANIFEST = "metadata/manifest.json"
PAYLOAD = "workspace/"
MAX_MANIFEST = 16 * 1024 * 1024
MAX_ENTRIES = 100_000
MAX_TOTAL_BYTES = 100 * 1024 * 1024 * 1024
MAX_CENTRAL_DIRECTORY = 32 * 1024 * 1024
CHUNK = 1024 * 1024
REPARSE_POINT = 0x400
PORTABLE_NAME = re.compile(r'[<>:"\\|?*\x00-\x1f\x7f]')
RESERVED_NAME = re.compile(r"^(CON|CONIN\$|CONOUT\$|PRN|AUX|NUL|COM[0-9¹²³]|LPT[0-9¹²³])(?:\.|$)", re.I)
SECURE_DIR_FD = (
    os.name == "posix"
    and hasattr(os, "O_NOFOLLOW")
    and hasattr(os, "O_DIRECTORY")
    and os.open in os.supports_dir_fd
    and os.stat in os.supports_dir_fd
    and os.scandir in os.supports_fd
)


class ArchiveError(ValueError):
    pass


def fail(message):
    raise ArchiveError(message)


def full_path(path):
    # abspath normalizes '.' and '..' without silently resolving links.
    return Path(os.path.abspath(os.fspath(path)))


def checked_path(path, directory=None):
    """Reject links/reparse points in every existing component, including root."""
    path = full_path(path)
    current = Path(path.anchor)
    info = current.lstat()
    if is_link(info):
        fail("Links/reparse points are not supported: " + str(current))
    for part in path.parts[1:]:
        current = current / part
        info = current.lstat()
        if is_link(info):
            fail("Links/reparse points are not supported: " + str(current))
        if current != path and not stat.S_ISDIR(info.st_mode):
            fail("Path parent is not a directory: " + str(current))
    if directory is True and not stat.S_ISDIR(info.st_mode):
        fail("Not a directory: " + str(path))
    if directory is False and not stat.S_ISREG(info.st_mode):
        fail("Not a regular file: " + str(path))
    return path


def is_link(info):
    return stat.S_ISLNK(info.st_mode) or bool(getattr(info, "st_file_attributes", 0) & REPARSE_POINT)


def make_directory(path):
    path = full_path(path)
    if not os.path.lexists(path):
        make_directory(path.parent)
        try:
            os.mkdir(path, 0o700)
        except FileExistsError:
            pass
    return checked_path(path, directory=True)


def path_key(path):
    return unicodedata.normalize("NFC", path).casefold()


def validate_relative(path):
    if not isinstance(path, str) or not path or path.startswith("/") or "\\" in path:
        fail("Unsafe workspace archive path: " + repr(path))
    for part in path.split("/"):
        if (part in ("", ".", "..") or part.endswith((".", " "))
                or PORTABLE_NAME.search(part) or RESERVED_NAME.match(part)):
            fail("Unsafe workspace archive path: " + repr(path))
        try:
            part.encode("utf-8", "strict")
        except UnicodeError:
            fail("Workspace paths must be valid UTF-8: " + repr(path))
    return path


def number(value, low, high, label):
    if type(value) is not int or not low <= value <= high:
        fail("Invalid workspace backup " + label)


def metadata(info):
    return {"mode": stat.S_IMODE(info.st_mode) & 0o777, "mtime_ns": info.st_mtime_ns}


def check_metadata(value):
    number(value.get("mode"), 0, 0o777, "mode")
    number(value.get("mtime_ns"), -(2 ** 63), 2 ** 63 - 1, "mtime")


def same_file(before, after):
    return (before.st_dev, before.st_ino, before.st_size, before.st_mtime_ns, before.st_ctime_ns) == (
        after.st_dev, after.st_ino, after.st_size, after.st_mtime_ns, after.st_ctime_ns)


def open_checked(path, directory=False, dir_fd=None, expected=None):
    flags = os.O_RDONLY | getattr(os, "O_BINARY", 0) | getattr(os, "O_NOFOLLOW", 0)
    flags |= getattr(os, "O_DIRECTORY", 0) if directory else getattr(os, "O_NONBLOCK", 0)
    fd = os.open(path, flags, dir_fd=dir_fd) if dir_fd is not None else os.open(path, flags)
    info = os.fstat(fd)
    if is_link(info) or not (stat.S_ISDIR(info.st_mode) if directory else stat.S_ISREG(info.st_mode)):
        os.close(fd)
        fail("Unsupported workspace file type: " + str(path))
    if expected is not None and not same_file(expected, info):
        os.close(fd)
        fail("Workspace changed during backup: " + str(path))
    return fd, info


def open_root(path):
    if not SECURE_DIR_FD:
        checked_path(path, directory=True)
        return None, path.lstat()
    # Relative no-follow opens prevent replaced source parents redirecting reads.
    fd, info = open_checked(path.anchor, directory=True)
    try:
        for component in path.parts[1:]:
            next_fd, info = open_checked(component, directory=True, dir_fd=fd)
            os.close(fd)
            fd = next_fd
        return fd, info
    except BaseException:
        os.close(fd)
        raise


def zip_info(name, directory=False):
    result = zipfile.ZipInfo(name + ("/" if directory else ""), (1980, 1, 1, 0, 0, 0))
    result.create_system = 3
    result.external_attr = ((stat.S_IFDIR if directory else stat.S_IFREG) | 0o600) << 16
    if directory:
        result.external_attr |= 0x10
    result.compress_type = zipfile.ZIP_DEFLATED
    return result


def read_env_workspace(env_file):
    value = os.environ.get("WORKSPACE_DIRECTORY", "")
    if "WORKSPACE_DIRECTORY" in os.environ:
        if "$" in value:
            fail("Use --workspace-directory for interpolated Compose environment values")
        return value or "../workspaces"
    if not env_file.exists():
        fail("Environment file not found (or pass --workspace-directory): " + str(env_file))
    for line in env_file.read_text(encoding="utf-8-sig").splitlines():
        match = re.match(r"^\s*(?:export\s+)?WORKSPACE_DIRECTORY\s*=\s*(.*)$", line)
        if not match:
            continue
        raw = match.group(1).strip()
        if raw.startswith(("'", '"')):
            quoted = re.fullmatch(r"(['\"])(.*?)\1\s*(?:#.*)?", raw)
            if not quoted or "\\" in quoted.group(2) and raw.startswith('"'):
                fail("Use --workspace-directory for escaped/complex Compose environment values")
            value = quoted.group(2)
        else:
            value = re.split(r"\s+#", raw, maxsplit=1)[0].rstrip()
    if "$" in value:
        fail("Use --workspace-directory for interpolated Compose environment values")
    return value or "../workspaces"


def workspace_path(explicit, env_file, compose_file=None):
    if explicit:
        return checked_path(explicit, directory=True)
    path = Path(read_env_workspace(full_path(env_file)))
    # Compose paths use the compose-file directory, not the env-file directory.
    if not path.is_absolute():
        compose_dir = full_path(compose_file).parent if compose_file else Path(__file__).absolute().parent
        path = compose_dir / path
    return checked_path(path, directory=True)


def backup(workspace, backup_directory, output="", verify_quiesced=None):
    workspace = checked_path(workspace, directory=True)
    backup_directory = full_path(backup_directory)
    try:
        inside = os.path.normcase(os.path.commonpath((str(workspace), str(backup_directory)))) == os.path.normcase(str(workspace))
    except ValueError:  # Different Windows drives.
        inside = False
    if inside:
        fail("Backup directory must not be inside the workspace directory")
    backup_directory = make_directory(backup_directory)
    backup_stat = backup_directory.stat()
    if not output:
        output = "aicouncil-workspace-" + datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%d-%H%M%S-%f") + ".zip"
    validate_relative(output)
    if "/" in output or not output.lower().endswith(".zip"):
        fail("Output must be a .zip file name within the backup directory")
    target = backup_directory / output
    if os.path.lexists(target):
        fail("Backup output already exists: " + str(target))
    if verify_quiesced is not None:
        verify_quiesced()
    root_fd, root_info = open_root(workspace)
    entries, seen, snapshots = [], set(), {"": (root_info, True)}
    total_entries, total_file_bytes = 0, 0
    temp = None
    try:
        fd, temp_name = tempfile.mkstemp(prefix=".workspace-backup-", suffix=".zip", dir=backup_directory)
        temp = Path(temp_name)
        with os.fdopen(fd, "w+b") as stream, zipfile.ZipFile(stream, "w", allowZip64=True) as archive:
            def visit(path, directory_fd, relative=""):
                nonlocal total_entries, total_file_bytes
                before = os.fstat(directory_fd) if SECURE_DIR_FD else checked_path(path, directory=True).lstat()
                if (before.st_dev, before.st_ino) == (backup_stat.st_dev, backup_stat.st_ino):
                    fail("Backup directory must not be inside the workspace directory")
                with os.scandir(directory_fd if SECURE_DIR_FD else path) as children:
                    names = sorted(child.name for child in children)
                for name in names:
                    item_path = path / name
                    child_relative = validate_relative(relative + name)
                    total_entries += 1
                    if total_entries > MAX_ENTRIES:
                        fail("Workspace backup exceeds the entry-count limit")
                    key = path_key(child_relative)
                    if key in seen:
                        fail("Duplicate/normalization-colliding workspace path: " + child_relative)
                    seen.add(key)
                    if SECURE_DIR_FD:
                        info = os.stat(name, dir_fd=directory_fd, follow_symlinks=False)
                    else:
                        checked_path(item_path)
                        info = item_path.lstat()
                    if is_link(info):
                        fail("Links/reparse points are not supported: " + str(item_path))
                    is_dir = stat.S_ISDIR(info.st_mode)
                    if not is_dir and not stat.S_ISREG(info.st_mode):
                        fail("Unsupported workspace file type: " + str(item_path))
                    item = {"path": child_relative, "type": "directory" if is_dir else "file", **metadata(info)}
                    check_metadata(item)
                    child_fd = None
                    snapshots[child_relative] = (info, is_dir)
                    if SECURE_DIR_FD or not is_dir:
                        child_fd, _ = open_checked(name if SECURE_DIR_FD else item_path, directory=is_dir,
                                                   dir_fd=directory_fd if SECURE_DIR_FD else None, expected=info)
                    try:
                        if is_dir:
                            archive.writestr(zip_info(PAYLOAD + child_relative, directory=True), b"")
                            entries.append(item)
                            visit(item_path, child_fd, child_relative + "/")
                        else:
                            if info.st_size > MAX_TOTAL_BYTES - total_file_bytes:
                                fail("Workspace backup exceeds the total uncompressed-size limit")
                            digest, size = hashlib.sha256(), 0
                            with archive.open(zip_info(PAYLOAD + child_relative), "w", force_zip64=True) as output_stream:
                                while True:
                                    block = os.read(child_fd, CHUNK)
                                    if not block:
                                        break
                                    if len(block) > MAX_TOTAL_BYTES - total_file_bytes:
                                        fail("Workspace backup exceeds the total uncompressed-size limit")
                                    output_stream.write(block)
                                    digest.update(block)
                                    size += len(block)
                                    total_file_bytes += len(block)
                            if not same_file(info, os.fstat(child_fd)) or size != info.st_size:
                                fail("Workspace changed during backup: " + str(item_path))
                            item.update(size=size, sha256=digest.hexdigest())
                            entries.append(item)
                    finally:
                        if child_fd is not None:
                            os.close(child_fd)
                after = os.fstat(directory_fd) if SECURE_DIR_FD else checked_path(path, directory=True).lstat()
                if not same_file(before, after):
                    fail("Workspace directory changed during backup: " + str(path))
            visit(workspace, root_fd)
            # A final pass catches edits to earlier files while later files were
            # being read. Writers must still be quiesced: no userspace scan can
            # make a mutable directory tree an atomic filesystem snapshot.
            verify_source_snapshot(workspace, entries, snapshots)
            manifest = {"version": 1, "kind": "external-workspace", "root": metadata(root_info), "entries": entries}
            check_metadata(manifest["root"])
            encoded = json.dumps(manifest, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
            if len(encoded) > MAX_MANIFEST:
                fail("Workspace backup manifest exceeds the 16 MiB limit")
            archive.writestr(zip_info(MANIFEST), encoded)
        # Same-directory hard-link publication never overwrites an existing path.
        # Fail closed if this filesystem does not support hard links.
        if verify_quiesced is not None:
            verify_quiesced()
        os.link(temp, target)
        return target
    finally:
        if root_fd is not None:
            os.close(root_fd)
        if temp is not None:
            temp.unlink(missing_ok=True)


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            fail("Duplicate JSON key in workspace backup manifest: " + key)
        result[key] = value
    return result


def quiesced_compose_backup(workspace, backup_directory, output, env_file, compose_file):
    """Stop known application writers, verify stopped state, restore prior state.

    Other host writers must be stopped by the operator. Compose lifecycle control
    must remain exclusive to this operation until the final verification.
    """
    command = ["docker", "compose", "--env-file", str(full_path(env_file)), "-f", str(full_path(compose_file))]
    def run(arguments):
        result = subprocess.run(command + arguments, capture_output=True, text=True, check=False)
        if result.returncode != 0:
            fail("Compose " + arguments[0] + " failed with exit code " + str(result.returncode))
        return result.stdout
    def running():
        return set(run(["ps", "--status", "running", "--services"]).split())
    def verify():
        if running().intersection({"council", "runner"}):
            fail("Council/Runner workspace writers are not stopped")
    restart = sorted(running().intersection({"council", "runner"}))
    primary_error = None
    try:
        if restart:
            run(["stop", *restart])
        return backup(workspace, backup_directory, output, verify_quiesced=verify)
    except BaseException as error:
        primary_error = error
        raise
    finally:
        if restart:
            try:
                run(["start", *restart])
                if not set(restart).issubset(running()):
                    fail("Compose did not restart every previously running writer")
            except BaseException as restart_error:
                if primary_error is not None:
                    raise ArchiveError(str(primary_error) + "; restoring writers also failed: " + str(restart_error)) from primary_error
                raise


def verify_source_snapshot(workspace, entries, snapshots):
    by_path = {item["path"]: item for item in entries}
    for relative, (expected, is_dir) in snapshots.items():
        path = workspace if not relative else workspace.joinpath(*relative.split("/"))
        checked_path(path, directory=is_dir)
        current = path.lstat()
        if not same_file(expected, current):
            fail("Workspace changed during backup: " + str(path))
        if not is_dir:
            item = by_path[relative]
            digest, size = hashlib.sha256(), 0
            fd, _ = open_checked(path, expected=expected)
            try:
                while True:
                    block = os.read(fd, CHUNK)
                    if not block:
                        break
                    digest.update(block)
                    size += len(block)
                after = os.fstat(fd)
            finally:
                os.close(fd)
            if not same_file(expected, after) or size != item["size"] or digest.hexdigest() != item["sha256"]:
                fail("Workspace changed during backup: " + str(path))
    root_expected, _ = snapshots[""]
    if not same_file(root_expected, workspace.lstat()):
        fail("Workspace directory changed during backup: " + str(workspace))


def read_manifest(archive):
    files, seen, manifest_info = {}, set(), None
    infos = archive.infolist()
    if len(infos) > MAX_ENTRIES + 1:
        fail("Workspace backup exceeds the entry-count limit")
    for info in infos:
        raw = info.filename
        is_dir = raw.endswith("/")
        name = raw[:-1] if is_dir else raw
        validate_relative(name)
        key = path_key(name)
        if key in seen:
            fail("Duplicate workspace archive path: " + raw)
        seen.add(key)
        # orig_filename retains NULs that ZipInfo.filename otherwise truncates.
        if info.orig_filename != raw or info.flag_bits & 1:
            fail("Unsafe/encrypted workspace archive entry: " + repr(raw))
        kind = stat.S_IFMT(info.external_attr >> 16)
        if kind not in (0, stat.S_IFDIR if is_dir else stat.S_IFREG) or info.external_attr & REPARSE_POINT:
            fail("Links/special files are not supported in workspace archives: " + raw)
        if info.compress_type not in (zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED):
            fail("Unsupported workspace archive compression: " + raw)
        if raw == MANIFEST:
            manifest_info = info
        elif raw.startswith(PAYLOAD):
            path = name[len(PAYLOAD):]
            validate_relative(path)
            files[path] = (info, is_dir)
        else:
            fail("Unexpected workspace archive entry: " + raw)
    if manifest_info is None or manifest_info.file_size > MAX_MANIFEST:
        fail("Workspace backup manifest missing or too large")
    with archive.open(manifest_info) as stream:
        encoded = stream.read(MAX_MANIFEST + 1)
    if len(encoded) > MAX_MANIFEST:
        fail("Workspace backup manifest too large")
    try:
        manifest = json.loads(encoded.decode("utf-8"), object_pairs_hook=unique_object)
    except (UnicodeError, json.JSONDecodeError) as error:
        raise ArchiveError("Invalid workspace backup manifest") from error
    if (not isinstance(manifest, dict) or set(manifest) != {"version", "kind", "root", "entries"}
            or type(manifest["version"]) is not int or manifest["version"] != 1
            or manifest["kind"] != "external-workspace" or not isinstance(manifest["root"], dict)
            or set(manifest["root"]) != {"mode", "mtime_ns"} or not isinstance(manifest["entries"], list)):
        fail("Invalid workspace backup manifest")
    check_metadata(manifest["root"])
    declared, keys = {}, set()
    total_bytes = 0
    if len(manifest["entries"]) > MAX_ENTRIES:
        fail("Workspace backup exceeds the entry-count limit")
    for item in manifest["entries"]:
        if not isinstance(item, dict):
            fail("Invalid workspace backup manifest entry")
        path = validate_relative(item.get("path"))
        key = path_key(path)
        if key in keys:
            fail("Duplicate/normalization-colliding workspace manifest path: " + path)
        keys.add(key)
        is_dir = item.get("type") == "directory"
        required = {"path", "type", "mode", "mtime_ns"} | (set() if is_dir else {"size", "sha256"})
        if item.get("type") not in ("file", "directory") or set(item) != required:
            fail("Invalid workspace backup manifest entry: " + path)
        check_metadata(item)
        if not is_dir:
            number(item["size"], 0, 2 ** 63 - 1, "file size")
            if item["size"] > MAX_TOTAL_BYTES - total_bytes:
                fail("Workspace backup exceeds the total uncompressed-size limit")
            total_bytes += item["size"]
            if not isinstance(item["sha256"], str) or not re.fullmatch(r"[0-9a-f]{64}", item["sha256"]):
                fail("Invalid workspace backup SHA-256: " + path)
        if path not in files or files[path][1] != is_dir:
            fail("Workspace backup entry missing/type mismatch: " + path)
        info = files[path][0]
        if info.file_size != (0 if is_dir else item["size"]):
            fail("Workspace backup size mismatch: " + path)
        if is_dir:
            # Check the local header and CRC even for an empty directory entry.
            with archive.open(info) as stream:
                if stream.read(1):
                    fail("Workspace backup directory contains data: " + path)
        declared[path] = item
    if set(declared) != set(files):
        fail("Workspace backup manifest entry count mismatch")
    for path in declared:
        parts = path.split("/")
        for index in range(1, len(parts)):
            parent = "/".join(parts[:index])
            if parent not in declared or declared[parent]["type"] != "directory":
                fail("Workspace backup parent directory missing/type mismatch: " + path)
    return manifest, files


def open_zip_checked(stream):
    # ZipFile eagerly allocates every central-directory entry. Check the EOCD
    # counts and size first, so an excessive directory is rejected before that
    # allocation, including ZIP64 archives and entry-count lies.
    stream.seek(0, os.SEEK_END)
    length = stream.tell()
    stream.seek(max(0, length - (65535 + 22)))
    tail = stream.read(65535 + 22)
    marker = tail.rfind(b"PK\x05\x06")
    if marker < 0 or len(tail) - marker < 22:
        fail("Workspace backup has no valid ZIP end record")
    end = struct.unpack_from("<4s4H2IH", tail, marker)
    if marker + 22 + end[7] != len(tail) or end[1] != 0 or end[2] != 0:
        fail("Unsupported ZIP end record or multi-disk archive")
    count, directory_size = end[4], end[5]
    if end[3] != count:
        fail("Multi-disk workspace archives are unsupported")
    end_offset = length - len(tail) + marker
    if end_offset >= 20:
        stream.seek(end_offset - 20)
        locator = stream.read(20)
    else:
        locator = b""
    if locator.startswith(b"PK\x06\x07"):
        _, disk, offset, disks = struct.unpack("<4sIQI", locator)
        if disk != 0 or disks != 1 or offset > end_offset - 76:
            fail("Unsupported ZIP64 archive locator")
        stream.seek(offset)
        record = stream.read(56)
        if len(record) != 56:
            fail("Truncated ZIP64 archive")
        values = struct.unpack("<4sQ2H2I4Q", record)
        if (values[0] != b"PK\x06\x06" or values[1] < 44 or values[4] != 0 or values[5] != 0
                or values[6] != values[7] or offset + 12 + values[1] != end_offset - 20):
            fail("Unsupported ZIP64 archive end record")
        count, directory_size = values[7], values[8]
    elif count == 0xffff or directory_size == 0xffffffff or end[6] == 0xffffffff:
        fail("Workspace backup ZIP64 locator is missing")
    if count > MAX_ENTRIES + 1:
        fail("Workspace backup exceeds the entry-count limit")
    if directory_size > MAX_CENTRAL_DIRECTORY:
        fail("Workspace backup central directory exceeds the 32 MiB limit")
    stream.seek(0)
    return zipfile.ZipFile(stream, "r")


def apply_metadata(path, item):
    # Never restore owners, ACLs, xattrs, Windows attributes or special mode bits.
    os.utime(path, ns=(item["mtime_ns"], item["mtime_ns"]), follow_symlinks=False)
    if os.name == "posix":
        os.chmod(path, item["mode"], follow_symlinks=False)


def cleanup_staging(staging):
    if staging is None or not staging.exists():
        return
    # Archived directory permissions can be 000; make our private tree removable.
    os.chmod(staging, 0o700)
    for directory, dirs, _ in os.walk(staging):
        for child in dirs:
            os.chmod(Path(directory) / child, 0o700)
    shutil.rmtree(staging)


def publish_directory(staging, destination):
    if os.name == "nt":
        os.rename(staging, destination)  # Windows rejects any existing destination.
    elif sys.platform.startswith("linux"):
        # POSIX rename alone can replace an existing empty destination directory.
        libc = ctypes.CDLL(None, use_errno=True)
        rename = getattr(libc, "renameat2", None)
        if rename is None:
            fail("Atomic no-replace restore requires Linux renameat2 support")
        rename.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint]
        rename.restype = ctypes.c_int
        if rename(-100, os.fsencode(staging), -100, os.fsencode(destination), 1) != 0:
            code = ctypes.get_errno()
            raise OSError(code, os.strerror(code), str(destination))
    else:
        fail("Atomic no-replace workspace restore is supported on Linux and Windows only")


def restore(archive_path, destination):
    archive_path = checked_path(archive_path, directory=False)
    destination = full_path(destination)
    if os.path.lexists(destination):
        fail("Restore destination must not exist")
    parent = checked_path(destination.parent, directory=True)
    staging = None
    fd, _ = open_checked(archive_path)
    try:
        with os.fdopen(fd, "rb") as stream, open_zip_checked(stream) as archive:
            manifest, files = read_manifest(archive)
            staging = Path(tempfile.mkdtemp(prefix=".workspace-restore-", dir=parent))
            total_written = 0
            for item in sorted(manifest["entries"], key=lambda entry: (entry["path"].count("/"), entry["path"])):
                target = staging.joinpath(*item["path"].split("/"))
                if item["type"] == "directory":
                    os.mkdir(target, 0o700)
                    continue
                digest, size = hashlib.sha256(), 0
                with archive.open(files[item["path"]][0]) as source, open(target, "xb") as output:
                    os.chmod(target, 0o600)
                    while True:
                        block = source.read(CHUNK)
                        if not block:
                            break
                        size += len(block)
                        total_written += len(block)
                        if size > item["size"] or total_written > MAX_TOTAL_BYTES:
                            fail("Workspace backup size mismatch: " + item["path"])
                        output.write(block)
                        digest.update(block)
                if size != item["size"] or digest.hexdigest() != item["sha256"]:
                    fail("Workspace backup checksum mismatch: " + item["path"])
                apply_metadata(target, item)
            for item in sorted((entry for entry in manifest["entries"] if entry["type"] == "directory"),
                               key=lambda entry: entry["path"].count("/"), reverse=True):
                apply_metadata(staging.joinpath(*item["path"].split("/")), item)
            apply_metadata(staging, manifest["root"])
        publish_directory(staging, destination)
        staging = None
        return destination
    finally:
        cleanup_staging(staging)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    create = commands.add_parser("backup")
    create.add_argument("--env-file", default=str(Path(__file__).absolute().parent / ".env"))
    create.add_argument("--workspace-directory")
    create.add_argument("--backup-directory", default=str(Path(__file__).absolute().parent.parent / ".data/backups"))
    create.add_argument("--output", default="", help=".zip file name within --backup-directory")
    create.add_argument("--quiesce-compose", action="store_true", help="stop and verify Council/Runner, then restore their prior running state")
    create.add_argument("--compose-file", default=str(Path(__file__).absolute().parent / "docker-compose.yml"))
    extract = commands.add_parser("restore")
    extract.add_argument("--archive", required=True)
    extract.add_argument("--destination", required=True)
    args = parser.parse_args(argv)
    try:
        if args.command == "backup":
            source = workspace_path(args.workspace_directory, args.env_file, args.compose_file)
            if args.quiesce_compose:
                result = quiesced_compose_backup(source, args.backup_directory, args.output, args.env_file, args.compose_file)
            else:
                result = backup(source, args.backup_directory, args.output)
            print("Workspace backup created after source revalidation; writers must remain quiesced: " + str(result))
        else:
            result = restore(args.archive, args.destination)
            print("Workspace backup restored after manifest, size and SHA-256 verification: " + str(result))
    except (ArchiveError, OSError, ValueError, RuntimeError, zipfile.BadZipFile) as error:
        print("Workspace " + args.command + " failed: " + str(error), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
