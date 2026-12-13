"""Unit tests for docker-resources.py. No host calls: sudo is faked, paths are temporary."""
import importlib.util
import os
import tempfile
import unittest
from unittest import mock

_spec = importlib.util.spec_from_file_location(
    "docker_resources", os.path.join(os.path.dirname(__file__), "docker-resources.py"))
dr = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(dr)


class Merge(unittest.TestCase):
    def test_adds_key_and_keeps_others(self):
        new, changed = dr.merge({"log-driver": "journald", "registry-mirrors": ["x"]})
        self.assertTrue(changed)
        self.assertEqual(new, {"log-driver": "journald", "registry-mirrors": ["x"],
                               "cgroup-parent": "rddwork.slice"})

    def test_idempotent(self):
        new, changed = dr.merge({"cgroup-parent": "rddwork.slice"})
        self.assertFalse(changed)
        self.assertEqual(new, {"cgroup-parent": "rddwork.slice"})

    def test_conflict_refused(self):
        with self.assertRaises(dr.Refused):
            dr.merge({"cgroup-parent": "other.slice"})


class Unmerge(unittest.TestCase):
    def test_removes_only_matching_key(self):
        new, changed = dr.unmerge({"a": 1, "cgroup-parent": "rddwork.slice"})
        self.assertTrue(changed)
        self.assertEqual(new, {"a": 1})

    def test_absent_is_noop(self):
        self.assertEqual(dr.unmerge({"a": 1}), ({"a": 1}, False))

    def test_other_value_refused(self):
        with self.assertRaises(dr.Refused):
            dr.unmerge({"cgroup-parent": "other.slice"})


class Parse(unittest.TestCase):
    def assertRefusedQuietly(self, raw):
        with self.assertRaises(dr.Refused) as cm:
            dr.parse(raw)
        self.assertNotIn("s3cret", str(cm.exception))

    def test_valid(self):
        self.assertEqual(dr.parse(b'{"a": 1}'), {"a": 1})

    def test_empty_refused(self):
        self.assertRefusedQuietly(b"")
        self.assertRefusedQuietly(b" \n\t")

    def test_invalid_utf8_refused(self):
        self.assertRefusedQuietly(b'{"token": "s3cret\xff"}')

    def test_invalid_json_refused_without_echo(self):
        self.assertRefusedQuietly(b'{"token": "s3cret",')

    def test_duplicate_keys_refused(self):
        self.assertRefusedQuietly(b'{"cgroup-parent": "a", "cgroup-parent": "s3cret"}')
        self.assertRefusedQuietly(b'{"x": {"t": 1, "t": "s3cret"}}')

    def test_non_object_refused(self):
        self.assertRefusedQuietly(b"[1]")


class FsCase(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = os.path.join(self.tmp.name, "docker")
        self.cfg = os.path.join(self.dir, "daemon.json")
        p = mock.patch.object(dr, "CONFIG", self.cfg)
        p.start()
        self.addCleanup(p.stop)
        self.addCleanup(self.tmp.cleanup)


class Load(FsCase):
    def test_absent_dir_and_file(self):
        self.assertEqual(dr.load(), ({}, None))
        os.mkdir(self.dir)
        self.assertEqual(dr.load(), ({}, None))

    def test_reads_regular_file(self):
        os.mkdir(self.dir)
        with open(self.cfg, "w") as f:
            f.write('{"a": 1}')
        cfg, st = dr.load()
        self.assertEqual(cfg, {"a": 1})
        self.assertIsNotNone(st)

    def test_empty_file_is_not_absent(self):
        os.mkdir(self.dir)
        open(self.cfg, "w").close()
        with self.assertRaises(dr.Refused):
            dr.load()

    def test_symlink_refused(self):
        os.mkdir(self.dir)
        target = os.path.join(self.tmp.name, "t.json")
        with open(target, "w") as f:
            f.write("{}")
        os.symlink(target, self.cfg)
        with self.assertRaises(dr.Refused):
            dr.load()

    def test_dangling_symlink_is_not_absent(self):
        os.mkdir(self.dir)
        os.symlink(os.path.join(self.tmp.name, "nowhere"), self.cfg)
        with self.assertRaises(dr.Refused):
            dr.load()

    def test_symlinked_dir_refused(self):
        real = os.path.join(self.tmp.name, "real")
        os.mkdir(real)
        os.symlink(real, self.dir)
        with self.assertRaises(dr.Refused):
            dr.load()

    def test_fifo_and_directory_refused(self):
        os.mkdir(self.dir)
        os.mkfifo(self.cfg)
        with self.assertRaises(dr.Refused):
            dr.load()
        os.unlink(self.cfg)
        os.mkdir(self.cfg)
        with self.assertRaises(dr.Refused):
            dr.load()

    def test_uninspectable_is_not_absent(self):
        with mock.patch.object(dr.os, "lstat", side_effect=PermissionError):
            with self.assertRaises(dr.Refused):
                dr.load()

    def test_unreadable_file_read_with_sudo(self):
        os.mkdir(self.dir)
        with open(self.cfg, "w") as f:
            f.write("{}")
        with mock.patch.object(dr.os, "open", side_effect=PermissionError), \
                mock.patch.object(dr, "sudo", return_value=b'{"a": 1}') as s:
            self.assertEqual(dr.load()[0], {"a": 1})
        self.assertEqual(s.call_args.args, ("cat", "--", self.cfg))

    def test_failed_sudo_read_is_not_absent(self):
        os.mkdir(self.dir)
        with open(self.cfg, "w") as f:
            f.write("{}")
        with mock.patch.object(dr.os, "open", side_effect=PermissionError), \
                mock.patch.object(dr, "sudo", side_effect=dr.Refused("x")):
            with self.assertRaises(dr.Refused):
                dr.load()


class Write(FsCase):
    def fake_sudo(self, *args, data=None):
        self.calls.append(args)
        return f"{self.dir}/.daemon.json.X\n".encode() if args[0] == "mktemp" else b""

    def run_write(self, st, cfg=None):
        self.calls = []
        with mock.patch.object(dr, "sudo", side_effect=self.fake_sudo), \
                mock.patch.object(dr.subprocess, "run"):
            dr.write(cfg or {"cgroup-parent": "rddwork.slice"}, st)
        return [c[0] for c in self.calls]

    def test_existing_dir_not_touched(self):
        os.mkdir(self.dir)
        cmds = self.run_write(None)
        self.assertNotIn("mkdir", cmds)
        self.assertNotIn("install", cmds)
        self.assertNotIn("mv", cmds)
        self.assertIn("ln", cmds)

    def test_missing_dir_created(self):
        self.assertEqual(self.run_write(None)[0], "mkdir")

    def test_validates_the_written_file_not_stdin(self):
        os.mkdir(self.dir)
        self.run_write(None)
        validate = [c for c in self.calls if c[0] == "dockerd"][0]
        self.assertEqual(validate, ("dockerd", "--validate",
                                    f"--config-file={self.dir}/.daemon.json.X"))
        order = [c[0] for c in self.calls]
        self.assertLess(order.index("tee"), order.index("dockerd"))
        self.assertLess(order.index("dockerd"), order.index("ln"))

    def test_replaces_unchanged_file(self):
        os.mkdir(self.dir)
        with open(self.cfg, "w") as f:
            f.write("{}")
        self.assertIn("mv", self.run_write(os.lstat(self.cfg)))

    def test_changed_file_not_overwritten(self):
        os.mkdir(self.dir)
        with open(self.cfg, "w") as f:
            f.write("{}")
        st = os.lstat(self.cfg)
        with open(self.cfg, "w") as f:
            f.write('{"other": true}')
        with self.assertRaises(dr.Refused):
            self.run_write(st)
        self.assertNotIn("mv", [c[0] for c in self.calls])

    def test_vanished_file_not_recreated(self):
        os.mkdir(self.dir)
        with open(self.cfg, "w") as f:
            f.write("{}")
        st = os.lstat(self.cfg)
        os.unlink(self.cfg)
        with self.assertRaises(dr.Refused):
            self.run_write(st)


if __name__ == "__main__":
    unittest.main()
