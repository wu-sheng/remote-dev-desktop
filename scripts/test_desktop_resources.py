"""Tests for scripts/desktop-resources. They run unprivileged on temporary trees: the system and
user unit directories, /sys/fs/cgroup and /proc are fakes, and commands are recorded, never run.

    python3 -m unittest discover -s scripts -p 'test_*.py'
"""

import contextlib
import importlib.machinery
import importlib.util
import io
import os
from pathlib import Path
import shutil
import tempfile
import unittest

_loader = importlib.machinery.SourceFileLoader(
    "desktop_resources", str(Path(__file__).with_name("desktop-resources")))
_spec = importlib.util.spec_from_loader(_loader.name, _loader)
dr = importlib.util.module_from_spec(_spec)
_loader.exec_module(dr)

UNIT = {"M": 1 << 20, "G": 1 << 30}
SIBLINGS = "sys/devices/system/cpu/cpu{}/topology/thread_siblings_list"
MOUNTINFO = ("22 1 0:21 / /sys rw,nosuid shared:7 - sysfs sysfs rw\n"
             "35 22 0:30 / /sys/fs/cgroup rw,nosuid,nodev shared:9 - cgroup2 cgroup2 {opts}\n"
             "40 1 0:40 / /tmp rw,nosuid,nodev shared:20 - tmpfs tmpfs rw,size={tmp},inode64\n")


class FakeQuery:
    """Answers the read-only systemctl queries as a host with systemd-oomd and the plan loaded
    would; tests change answers to model drift."""

    def __init__(self, items):
        self.calls = []
        self.oomd = "active"
        self.oom = {i.unit: i.settings["ManagedOOMMemoryPressure"] for i in items
                    if "ManagedOOMMemoryPressure" in i.settings}

    def __call__(self, argv):
        self.calls.append(list(argv))
        if argv[:2] == ["systemctl", "is-active"]:
            return self.oomd
        assert "ManagedOOMMemoryPressure" in argv, argv
        return self.oom.get(argv[-1], "auto")


class FakeRun:
    """Records commands and plays the privileged file operations on the temporary tree."""

    def __init__(self):
        self.calls = []
        self.modes = {}  # path -> the -m mode install was asked for
        self.fail_choom = False

    def __call__(self, argv):
        self.calls.append(list(argv))
        cmd = argv[2:] if argv[:2] == ["sudo", "-n"] else argv
        if cmd[0] == "choom":
            if self.fail_choom:
                raise dr.subprocess.CalledProcessError(1, argv)
            return
        if cmd[0] == "install":
            # Like install(1), apply the requested mode explicitly: tests run with umask 077,
            # which mkdir and copyfile alone would honor.
            mode = cmd[cmd.index("-m") + 1]
            self.modes[cmd[-1]] = mode
            # The script creates missing parents with install -d first; the fake insists on it.
            assert Path(cmd[-1]).parent.is_dir(), argv
            if cmd[1] == "-d":
                assert mode == "0755", argv
                Path(cmd[-1]).mkdir()
            else:
                assert mode == "0644", argv
                shutil.copyfile(cmd[-2], cmd[-1])
            os.chmod(cmd[-1], int(mode, 8))
        elif cmd[0] == "rm":
            Path(cmd[-1]).unlink(missing_ok=True)
        elif cmd[0] == "rmdir":
            with contextlib.suppress(OSError):
                Path(cmd[-1]).rmdir()
        else:
            assert cmd[0] in ("true", "systemctl"), argv


class Case(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp)
        self.run_ = FakeRun()
        self.query_ = FakeQuery(dr.items(os.getuid()))
        self.host = dr.Host(uid=os.getuid(), system_dir=self.tmp / "etc", user_dir=self.tmp / "user",
                            cgroup=self.tmp / "cg", proc=self.tmp / "proc", run=self.run_,
                            sys=self.tmp / "sys", query=self.query_)
        self.put("proc/meminfo", "MemTotal:       132000000 kB\n")
        self.put("proc/pressure/memory", "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
        self.put(SIBLINGS.format(31), "15,31\n")
        self.put(SIBLINGS.format(15), "15,31\n")
        self.mounts()
        self.healthy()

    def mounts(self, opts="rw,nsdelegate,memory_recursiveprot", tmp="8388608k"):
        self.put("proc/self/mountinfo", MOUNTINFO.format(opts=opts, tmp=tmp))

    def proc(self, rel, pids_scores):
        """Processes in a cgroup (below cg/), each with its oom_score_adj."""
        self.cg(rel, "cgroup.procs", "\n".join(str(p) for p in pids_scores))
        for pid, score in pids_scores.items():
            self.put(f"proc/{pid}/oom_score_adj", f"{score}\n")

    def put(self, rel, text):
        path = self.tmp / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        if isinstance(text, bytes):
            path.write_bytes(text)
        else:
            path.write_text(text)
        return path

    def cg(self, rel, name, text):
        return self.put(f"cg/{rel}/{name}", text)

    def kernel(self, item):
        """The cgroup files systemd writes for an item's settings."""
        s = item.settings
        for key, name in dr.KERNEL:
            if key in s:
                self.cg(item.cgroup, name, str(int(s[key][:-1]) * UNIT[s[key][-1]]))
        if "CPUWeight" in s:
            self.cg(item.cgroup, "cpu.weight", str(s["CPUWeight"]))
            self.cg(item.cgroup, "io.weight", f"default {s['IOWeight']}\n8:0 100")
        if "AllowedCPUs" in s:
            self.cg(item.cgroup, "cpuset.cpus.effective", "0-14,16-30")
            self.cg(item.cgroup, "memory.current", str(1 << 30))

    def healthy(self):
        """A kernel tree as the settings make it, with rddwork.slice and rddtests.slice idle."""
        self.put("cg/cgroup.controllers", "cpuset cpu io memory hugetlb pids rdma misc")
        self.put("cg/cpuset.cpus.effective", "0-31")
        for item in self.host.items:
            if item.cgroup and item.unit not in ("rddwork.slice", "rddtests.slice"):
                self.kernel(item)
        self.cg(self.host.mgr, "cgroup.controllers", "cpuset cpu io memory pids")
        for name in ("aoe-dashboard", "desktop-server"):
            (self.tmp / "cg" / self.host.mgr / "rddfront.slice" / f"{name}.service").mkdir()

    def main(self, *argv):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            code = dr.main(list(argv), self.host)
        return code, out.getvalue()

    def scope(self, rel):
        (self.tmp / "cg" / self.host.mgr / rel).mkdir(parents=True)

    def work(self, high, top):
        """rddwork.slice's cgroup, at the given memory settings."""
        item = next(i for i in self.host.items if i.unit == "rddwork.slice")
        item = dr.dataclasses.replace(item, settings={**item.settings, "MemoryHigh": high,
                                                      "MemoryMax": top})
        self.kernel(item)

    def legacy(self, name, high="1536M", top="2G"):
        """A container scope in system.slice, held as the migration holds it."""
        work = next(i for i in self.host.items if i.unit == "rddwork.slice")
        self.kernel(dr.Item("system", f"{name}.scope",
                            {**work.settings, "MemoryHigh": high, "MemoryMax": top},
                            f"system.slice/{name}.scope"))

    def commands(self):
        return [" ".join(c) for c in self.run_.calls]


class PlanTest(Case):
    def test_settings(self):
        by = {i.unit: i for i in self.host.items}
        uid = os.getuid()
        # The ceilings overlap: together they exceed the memory the workloads share.
        self.assertEqual(sum(dr.size(i.settings["MemoryMax"]) for i in by.values() if i.limited),
                         190 << 30)
        self.assertEqual(by[f"user@{uid}.service"].settings["Delegate"], "cpu cpuset io memory pids")
        self.assertEqual(by[f"user@{uid}.service"].settings["ManagedOOMMemoryPressure"], "auto")
        self.assertEqual(by["haproxy.service"].settings,
                         {"MemoryMin": "1G", "CPUWeight": 1000, "IOWeight": 1000,
                          "OOMScoreAdjust": -900})
        self.assertEqual(by["rddfront.slice"].settings["MemoryMin"], "5G")
        self.assertEqual(by["user.slice"].settings["MemoryMin"], "5G")
        self.assertEqual(by["system.slice"].settings["MemoryMin"], "3G")
        self.assertEqual(by["ssh.service"].settings["MemoryMin"], "256M")
        for unit in ("rddwork.slice", "background.slice", "rddtests.slice"):
            self.assertEqual(by[unit].settings["ManagedOOMMemoryPressure"], "kill", unit)
        self.assertNotIn("ManagedOOMMemoryPressure", by["app.slice"].settings)
        for unit, high, top in (("rddwork.slice", "84G", "90G"), ("background.slice", "64G", "72G"),
                                ("app.slice", "12G", "16G"), ("rddtests.slice", "10G", "12G")):
            self.assertEqual((by[unit].settings["MemoryHigh"], by[unit].settings["MemoryMax"]),
                             (high, top), unit)
        self.assertEqual(self.host.path(by["app.slice"]), self.tmp / "user/app.slice.d" / dr.DROPIN)
        self.assertEqual(self.host.path(by["rddwork.slice"]), self.tmp / "etc/rddwork.slice")
        self.assertEqual(self.host.path(by["tmp.mount"]), self.tmp / "etc/tmp.mount.d" / dr.DROPIN)
        text = dr.render(by["background.slice"])
        self.assertTrue(text.startswith(dr.MARK + "\n[Slice]\n"))
        self.assertIn("MemoryHigh=64G\nMemoryMax=72G\nAllowedCPUs=0-14,16-30\n", text)
        self.assertIn("[Service]\nSlice=rddfront.slice\nOOMScoreAdjust=100\n",
                      dr.render(by["file-gateway.service"]))
        self.assertEqual(dr.render(by["tmp.mount"]),
                         dr.MARK + "\n[Mount]\nOptions=mode=1777,strictatime,nosuid,nodev,"
                                   "size=8G,nr_inodes=1m,x-systemd.graceful-option=usrquota\n")

    def test_plan_changes_nothing(self):
        code, out = self.main("plan")
        self.assertEqual(code, 0, out)
        self.assertIn("MemoryHigh=84G MemoryMax=90G", out)
        self.assertIn("memory 125.9 GiB, needs 98.0 GiB (the largest workload maximum plus "
                      "top-level protection); the workloads share 117.9 GiB, their maximums "
                      "total 190.0 GiB", out)
        self.assertEqual(self.run_.calls, [])
        self.assertFalse((self.tmp / "etc").exists() or (self.tmp / "user").exists())

    def test_cpulist(self):
        self.assertEqual(dr.cpulist(dr.CPUS), set(range(32)) - {15, 31})
        self.assertEqual(dr.cpulist("3"), {3})

    def test_default_sys_is_cgroup_grandparent(self):
        self.assertEqual(dr.Host(uid=1, cgroup="/sys/fs/cgroup", run=self.run_).sys, Path("/sys"))
        self.assertEqual(self.host.sys, self.tmp / "sys")

    def test_plan_shows_reexec_then_reload_like_install(self):
        code, out = self.main("plan")
        self.assertIn("systemctl --user daemon-reexec", out)
        self.assertEqual(self.main("install")[0], 0)
        self.run_.calls.clear()
        code, out = self.main("plan")
        self.assertEqual(code, 0, out)
        self.assertIn("systemctl --user daemon-reload", out)
        self.assertNotIn("daemon-reexec", out)
        self.main("install")
        self.assertIn("systemctl --user daemon-reload", self.commands())
        self.assertNotIn("systemctl --user daemon-reexec", self.commands())

    def test_plan_reexecs_when_not_delegated(self):
        self.assertEqual(self.main("install")[0], 0)
        self.cg(self.host.mgr, "cgroup.controllers", "cpu memory pids")
        code, out = self.main("plan")
        self.assertIn("systemctl --user daemon-reexec", out)
        self.run_.calls.clear()
        self.main("install")
        self.assertIn("systemctl --user daemon-reexec", self.commands())


class HostChecksTest(Case):
    def failed(self, *argv):
        code, out = self.main(*argv)
        self.assertEqual(code, 1, out)
        return out

    def test_healthy_host_passes(self):
        results = dr.host_checks(self.host)
        self.assertTrue(all(ok for ok, _ in results), results)

    def test_siblings_missing_or_wrong(self):
        for text in (None, "15\n", "14-15\n", "7,15\n", "garbage\n"):
            with self.subTest(text=text):
                path = self.tmp / SIBLINGS.format(15)
                if text is None:
                    path.unlink(missing_ok=True)
                else:
                    self.put(SIBLINGS.format(15), text)
                for cmd in ("plan", "install", "check"):
                    self.run_.calls.clear()
                    out = self.failed(cmd)
                    self.assertIn("FAIL  cpu15 thread siblings", out)
                    if cmd == "install":
                        self.assertEqual(self.run_.calls, [])
                        self.assertIn("Nothing changed.", out)

    def test_both_threads_must_report_same_pair(self):
        self.put(SIBLINGS.format(31), "13,31\n")
        self.assertIn("FAIL  cpu31 thread siblings", self.failed("install"))
        self.assertEqual(self.run_.calls, [])

    def test_siblings_reversed_order_passes(self):
        self.put(SIBLINGS.format(15), "31,15\n")
        results = dr.host_checks(self.host)
        self.assertTrue(all(ok for ok, _ in results), results)

    def test_oomd_not_active(self):
        for state in ("inactive", "", None):
            with self.subTest(state=state):
                self.query_.oomd = state
                for cmd in ("plan", "install", "check"):
                    self.run_.calls.clear()
                    out = self.failed(cmd)
                    self.assertIn(f"FAIL  systemd-oomd.service: {state or 'unknown'}; the "
                                  "workload ceilings overlap only with it: sudo apt install "
                                  "systemd-oomd", out)
                    if cmd == "install":
                        self.assertEqual(self.run_.calls, [])

    def test_memory_pressure_missing(self):
        (self.tmp / "proc/pressure/memory").unlink()
        out = self.failed("plan")
        self.assertIn("FAIL  memory pressure information /proc/pressure/memory (systemd-oomd needs "
                      "it): missing", out)

    def test_budget_is_the_largest_ceiling_plus_protection(self):
        # 90G (rddwork.slice) plus 8G protected: 98 GiB.
        for kib, ok in ((102_760_448, True), (102_760_447, False)):
            with self.subTest(kib=kib):
                self.put("proc/meminfo", f"MemTotal:       {kib} kB\n")
                ok_, message = next(r for r in dr.host_checks(self.host) if "needs" in r[1])
                self.assertEqual(ok_, ok, message)

    def test_recursiveprot_missing_or_mount_absent(self):
        cases = {"option": MOUNTINFO.format(opts="rw,nsdelegate", tmp="8388608k"),
                 "mount": "22 1 0:21 / /sys rw - sysfs sysfs rw\n",
                 "v1": "35 22 0:30 / /sys/fs/cgroup rw - tmpfs tmpfs rw,memory_recursiveprot\n",
                 "file": None}
        for name, text in cases.items():
            with self.subTest(name):
                path = self.tmp / "proc/self/mountinfo"
                if text is None:
                    path.unlink(missing_ok=True)
                else:
                    self.put("proc/self/mountinfo", text)
                for cmd in ("plan", "install", "check"):
                    self.run_.calls.clear()
                    out = self.failed(cmd)
                    self.assertIn("FAIL  /sys/fs/cgroup mount option memory_recursiveprot", out)
                    if cmd == "install":
                        self.assertEqual(self.run_.calls, [])


class InstallTest(Case):
    def test_install_is_idempotent_and_restarts_nothing(self):
        code, out = self.main("install")
        self.assertEqual(code, 0, out)
        user_file = self.tmp / "user/desktop-server.service.d" / dr.DROPIN
        self.assertEqual(user_file.stat().st_uid, os.getuid())
        self.assertEqual(user_file.stat().st_mode & 0o777, 0o644)
        self.assertTrue((self.tmp / "etc/rddwork.slice").read_text().startswith(dr.MARK))
        cmds = self.commands()
        for want in ("sudo -n systemctl daemon-reload", "systemctl --user daemon-reexec",
                     "sudo -n systemctl start rddwork.slice",
                     f"sudo -n install -d -m 0755 -o root -g root {self.tmp / 'etc'}",
                     f"sudo -n install -d -m 0755 -o root -g root {self.tmp / 'etc/user.slice.d'}"):
            self.assertIn(want, cmds)
        self.assertNotIn("systemctl --user daemon-reload", cmds)
        self.assertEqual(self.run_.modes[str(self.tmp / "etc/user.slice.d")], "0755")
        self.assertEqual(self.run_.modes[str(self.tmp / "etc/rddwork.slice")], "0644")
        self.assertEqual((self.tmp / "etc/user.slice.d").stat().st_mode & 0o777, 0o755)
        self.assertEqual((self.tmp / "etc/rddwork.slice").stat().st_mode & 0o777, 0o644)
        self.run_.calls.clear()
        code, out = self.main("install")
        self.assertEqual(code, 0, out)
        self.assertFalse(any(" install " in c for c in self.commands()), self.commands())
        self.assertNotIn("wrote", out)
        self.assertFalse(any("restart" in c or "reexec" in c for c in self.commands()))
        for want in ("sudo -n systemctl daemon-reload", "systemctl --user daemon-reload",
                     "sudo -n systemctl start rddwork.slice"):
            self.assertIn(want, self.commands())

    def test_refuses_foreign_file(self):
        self.put(f"etc/user.slice.d/{dr.DROPIN}", "[Slice]\nMemoryMin=1G\n")
        code, out = self.main("install")
        self.assertEqual(code, 1)
        self.assertIn("not managed here", out)
        self.assertEqual(self.run_.calls, [])
        self.assertFalse((self.tmp / "user").exists())

    def test_refuses_when_memory_current_is_high(self):
        self.cg(f"{self.host.mgr}/app.slice", "memory.current", str(13 << 30))  # 13G
        code, out = self.main("install")
        self.assertEqual(code, 1)
        self.assertIn("FAIL  app.slice memory.current 13.0 GiB", out)
        self.assertEqual(self.run_.calls, [])

    def test_refuses_small_machine(self):
        self.put("proc/meminfo", "MemTotal:       32000000 kB\n")
        self.assertEqual(self.main("install")[0], 1)

    def test_refuses_without_all_cpus_online(self):
        self.put("cg/cpuset.cpus.effective", "0-14")
        code, out = self.main("install")
        self.assertEqual(code, 1)
        self.assertIn("FAIL  CPUs online", out)
        self.assertEqual(self.run_.calls, [])

    def test_preflight_wrong_cpus(self):
        for cpus in ("0-15", "0-30", "0-63", "1-32"):
            with self.subTest(cpus):
                self.put("cg/cpuset.cpus.effective", cpus)
                code, out = self.main("plan")
                self.assertEqual(code, 1, out)
                self.assertIn("FAIL  CPUs online", out)
                self.assertIn("(want exactly 0-31)", out)
        self.assertEqual(self.run_.calls, [])

    def test_names_services_to_move(self):
        mgr = self.tmp / "cg" / self.host.mgr
        (mgr / "rddfront.slice/desktop-server.service").rename(mgr / "app.slice/desktop-server.service")
        code, out = self.main("install")
        self.assertEqual(code, 0, out)
        self.assertIn("systemctl --user restart desktop-server.service", out)

    def test_sets_running_oom_scores(self):
        self.proc("system.slice/haproxy.service", {101: 0, 102: -900})
        self.proc(f"{self.host.mgr}/rddfront.slice/aoe-dashboard.service", {201: 200, 202: 200})
        self.proc(f"{self.host.mgr}/rddfront.slice/desktop-server.service", {301: 100})
        code, out = self.main("install")
        self.assertEqual(code, 0, out)
        cmds = self.commands()
        self.assertIn("sudo -n choom -p 101 -n -900", cmds)
        self.assertIn("choom -p 201 -n 100", cmds)
        self.assertIn("choom -p 202 -n 100", cmds)
        self.assertFalse(any("-p 102 " in c or "-p 301 " in c for c in cmds), cmds)
        self.assertLess(cmds.index("sudo -n systemctl daemon-reload"),
                        cmds.index("sudo -n choom -p 101 -n -900"))

    def test_failed_choom_does_not_fail_install(self):
        self.proc("system.slice/haproxy.service", {101: 0})
        self.run_.fail_choom = True
        code, out = self.main("install")
        self.assertEqual(code, 0, out)
        self.assertIn("could not set haproxy.service pid 101 to -900; it applies at the next "
                      "restart", out)


class RemoveTest(Case):
    def test_removes_only_managed_files(self):
        self.main("install")
        other = self.put("user/background.slice.d/override.conf", "[Slice]\nMemoryLow=1G\n")
        foreign = self.put(f"etc/ssh.service.d/{dr.DROPIN}", "[Service]\nCPUWeight=10\n")
        self.run_.calls.clear()
        code, out = self.main("remove")
        self.assertEqual(code, 0, out)
        self.assertTrue(other.exists() and foreign.exists())
        self.assertFalse((self.tmp / "user/background.slice.d" / dr.DROPIN).exists())
        self.assertFalse((self.tmp / "user/app.slice.d").exists())
        self.assertFalse((self.tmp / "etc/rddwork.slice").exists())
        self.assertFalse((self.tmp / "etc/user.slice.d").exists())
        self.assertFalse((self.tmp / "etc/tmp.mount.d").exists())
        self.assertIn("sudo -n systemctl daemon-reload", self.commands())
        self.assertIn("systemctl --user daemon-reexec", self.commands())

    def test_refuses_while_rddwork_is_populated(self):
        self.main("install")
        self.cg("rddwork.slice", "cgroup.events", "populated 1\nfrozen 0")
        self.assertEqual(self.main("remove")[0], 1)
        self.assertTrue((self.tmp / "etc/rddwork.slice").exists())


class CheckTest(Case):
    def setUp(self):
        super().setUp()
        self.main("install")

    def test_healthy_with_idle_slices_and_no_gateways(self):
        code, out = self.main("check")
        self.assertEqual(code, 0, out)
        self.assertIn("rddtests.slice: not active, idle", out)
        self.assertIn("demo-gateway.service: not running (optional)", out)

    def test_file_drift(self):
        self.put(f"user/app.slice.d/{dr.DROPIN}", dr.MARK + "\n[Slice]\nMemoryMax=8G\n")
        code, out = self.main("check")
        self.assertEqual(code, 1)
        self.assertIn("changed", out)

    def test_kernel_drift(self):
        self.cg(f"{self.host.mgr}/app.slice", "memory.max", "max")
        self.cg(f"{self.host.mgr}/background.slice", "cpuset.cpus.effective", "0-31")
        code, out = self.main("check")
        self.assertEqual(code, 1)
        self.assertIn("app.slice: memory.max is max", out)
        self.assertIn("background.slice: cpuset.cpus.effective is 0-31", out)

    def test_ancestor_memory_min(self):
        self.cg(f"user.slice/user-{os.getuid()}.slice", "memory.min", "0")
        code, out = self.main("check")
        self.assertEqual(code, 1)
        self.assertIn(f"rddfront.slice: ancestor user.slice/user-{os.getuid()}.slice memory.min 0", out)

    def test_missing_delegation(self):
        self.cg(self.host.mgr, "cgroup.controllers", "cpu memory pids")
        code, out = self.main("check")
        self.assertEqual(code, 1)
        self.assertIn("controllers not delegated: cpuset io", out)

    def test_front_service_placement(self):
        mgr = self.tmp / "cg" / self.host.mgr
        (mgr / "rddfront.slice/aoe-dashboard.service").rename(mgr / "app.slice/aoe-dashboard.service")
        code, out = self.main("check")
        self.assertEqual(code, 1)
        self.assertIn("systemctl --user restart aoe-dashboard.service", out)
        (mgr / "app.slice/aoe-dashboard.service").rmdir()
        self.assertIn("aoe-dashboard.service: not running", self.main("check")[1])

    def test_required_unit_not_active(self):
        shutil.rmtree(self.tmp / "cg/system.slice/haproxy.service")
        code, out = self.main("check")
        self.assertEqual(code, 1)
        self.assertIn("haproxy.service: not active", out)

    def test_file_gateway_cap(self):
        where = f"{self.host.mgr}/rddfront.slice/file-gateway.service"
        self.cg(where, "memory.max", str(512 << 20))
        code, out = self.main("check")
        self.assertEqual(code, 0, out)
        self.assertIn("ok    file-gateway.service: in rddfront.slice", out)
        for drift in ("max", str(1 << 30)):
            with self.subTest(drift):
                self.cg(where, "memory.max", drift)
                code, out = self.main("check")
                self.assertEqual(code, 1, out)
                self.assertIn(f"FAIL  file-gateway.service: memory.max is {drift}, "
                              f"want {512 << 20}", out)

    def test_ancestor_memory_max_limits_front(self):
        user = f"user.slice/user-{os.getuid()}.slice"
        self.cg(user, "memory.max", str(4 << 30))
        code, out = self.main("check")
        self.assertEqual(code, 1, out)
        self.assertIn(f"FAIL  rddfront.slice: ancestor {user} memory.max is {4 << 30}, want max",
                      out)
        self.cg(user, "memory.max", "max")
        self.cg("user.slice", "cpuset.cpus.effective", "0-14,16-30")
        code, out = self.main("check")
        self.assertEqual(code, 1, out)
        self.assertIn("FAIL  rddfront.slice: ancestor user.slice cpuset.cpus.effective is "
                      "0-14,16-30, want all online CPUs 0-31", out)

    def test_aoe_session_scopes(self):
        # A scope under rddtests.slice makes the slice active, so its cgroup must match too.
        self.kernel(next(i for i in self.host.items if i.unit == "rddtests.slice"))
        self.scope("background.slice/aoe-session-abc.scope")
        self.scope("rddtests.slice/run-1.scope/aoe-session-def.scope")
        self.scope("app.slice/other.service")
        code, out = self.main("check")
        self.assertEqual(code, 0, out)
        self.assertIn("ok    2 of 2 session scopes verified in background.slice or "
                      "rddtests.slice", out)
        self.scope("rddfront.slice/aoe-dashboard.service/aoe-session-ghi.scope")
        code, out = self.main("check")
        self.assertEqual(code, 1, out)
        self.assertIn("ok    2 of 3 session scopes verified", out)
        self.assertIn("FAIL  1 session scope in rddfront.slice/aoe-dashboard.service "
                      "(want background.slice)", out)
        self.scope("background.slice/aoe-session-jkl.scope")
        code, out = self.main("check", "--session-slice", "rddfront.slice")
        self.assertEqual(code, 1, out)
        self.assertIn("ok    2 of 4 session scopes verified in rddfront.slice", out)
        self.assertIn("FAIL  2 session scopes in background.slice (want rddfront.slice)", out)
        # Only the section's own lines: the temporary tree's random paths appear in Files.
        sessions = out.split("AoE sessions:\n", 1)[1].split("Docker:\n", 1)[0]
        for private in ("abc", "def", "ghi", "jkl", "aoe-session-", "run-1"):
            self.assertNotIn(private, sessions)

    def test_docker_scopes(self):
        self.work("84G", "90G")
        self.cg("rddwork.slice/docker-aaa.scope", "cgroup.procs", "1")
        self.assertEqual(self.main("check")[0], 0)
        self.cg("system.slice/docker-bbb.scope", "cgroup.procs", "1")
        code, out = self.main("check")
        self.assertEqual(code, 1)
        self.assertIn("system.slice/docker-bbb.scope", out)
        code, out = self.main("check", "--no-docker")
        self.assertEqual(code, 0, out)
        self.assertNotIn("Docker:", out)

    def test_docker_migration_split(self):
        self.work("84480M", "88G")
        self.legacy("docker-old")
        self.cg("rddwork.slice/docker-new.scope", "cgroup.procs", "1")
        code, out = self.main("check")
        self.assertEqual(code, 0, out)
        self.assertIn("ok    warning: temporary split verified. An existing container uses "
                      "2G of the 90G Docker pool. The remaining 88G is in rddwork.slice.", out)
        self.assertIn("ok    rddwork.slice/docker-new.scope", out)
        self.assertNotIn("docker-old", out)
        self.assertNotIn("system.slice/docker", out)

    def test_docker_migration_over_budget(self):
        for case in ("legacy-high", "legacy-max", "work-high", "work-max", "two-legacy"):
            with self.subTest(case):
                shutil.rmtree(self.tmp / "cg/system.slice/docker-old.scope", ignore_errors=True)
                shutil.rmtree(self.tmp / "cg/system.slice/docker-two.scope", ignore_errors=True)
                self.work(*{"work-high": ("83G", "88G"), "work-max": ("84480M", "89G")}
                          .get(case, ("84480M", "88G")))
                self.legacy("docker-old", *{"legacy-high": ("2G", "2G"),
                                            "legacy-max": ("1536M", "3G")}
                            .get(case, ("1536M", "2G")))
                if case == "two-legacy":
                    self.legacy("docker-two")
                self.assertEqual(self.main("check")[0], 1, case)

    def test_default_rddwork_with_external_docker_scope_fails(self):
        self.work("84G", "90G")
        self.legacy("docker-old")
        self.assertEqual(self.main("check")[0], 1)

    def test_restore_hint_uses_the_plan(self):
        self.work("84480M", "88G")
        code, out = self.main("check")
        self.assertIn("restore it: sudo systemctl set-property --runtime rddwork.slice "
                      "MemoryHigh=84G MemoryMax=90G", out)

    def test_memory_section(self):
        code, out = self.main("check")
        self.assertEqual(code, 0, out)
        memory = out.split("Memory:\n", 1)[1].split("Front services:\n", 1)[0]
        for line in ("ok    rddwork.slice: ManagedOOMMemoryPressure=kill",
                     "ok    background.slice: ManagedOOMMemoryPressure=kill",
                     "ok    rddtests.slice: ManagedOOMMemoryPressure=kill",
                     f"ok    user@{os.getuid()}.service: ManagedOOMMemoryPressure=auto",
                     "ok    /tmp: tmpfs, size 8G"):
            self.assertIn(line, memory)
        self.assertNotIn("app.slice", memory)
        self.assertIn(["systemctl", "--user", "show", "-p", "ManagedOOMMemoryPressure", "--value",
                       "background.slice"], self.query_.calls)
        self.assertIn(["systemctl", "show", "-p", "ManagedOOMMemoryPressure", "--value",
                       "rddwork.slice"], self.query_.calls)

    def test_oomd_setting_drift(self):
        # Ubuntu's systemd-oomd default for user@.service, if a foreign drop-in won.
        self.query_.oom[f"user@{os.getuid()}.service"] = "kill"
        self.query_.oom["rddwork.slice"] = "auto"
        code, out = self.main("check")
        self.assertEqual(code, 1, out)
        self.assertIn(f"FAIL  user@{os.getuid()}.service: ManagedOOMMemoryPressure=kill, want auto",
                      out)
        self.assertIn("FAIL  rddwork.slice: ManagedOOMMemoryPressure=auto, want kill", out)

    def test_tmp_size(self):
        self.mounts(tmp="32917772k")
        code, out = self.main("check")
        self.assertEqual(code, 1, out)
        self.assertIn("FAIL  /tmp: tmpfs size 32917772k, want 8G; it applies at the next boot, or "
                      "now with sudo mount -o remount,size=8G /tmp once /tmp holds less than 8G",
                      out)
        text = MOUNTINFO.format(opts="rw,nsdelegate,memory_recursiveprot", tmp="1k")
        self.put("proc/self/mountinfo", text.replace(" tmpfs tmpfs ", " ext4 /dev/sda1 "))
        code, out = self.main("check")
        self.assertEqual(code, 0, out)
        self.assertIn("ok    /tmp: not a tmpfs, nothing to cap", out)

    def test_oom_scores(self):
        self.proc("system.slice/haproxy.service", {101: -900, 102: 0})
        self.proc(f"{self.host.mgr}/rddfront.slice/aoe-dashboard.service", {201: 200})
        code, out = self.main("check")
        self.assertEqual(code, 1, out)
        self.assertIn("FAIL  haproxy.service: oom_score_adj is 0, want -900; install sets it, or "
                      "restart the service", out)
        self.assertIn("FAIL  aoe-dashboard.service: oom_score_adj is 200, want 100", out)
        self.proc("system.slice/haproxy.service", {101: -900})
        self.proc(f"{self.host.mgr}/rddfront.slice/aoe-dashboard.service", {201: 100, 999: 100})
        (self.tmp / "proc/999/oom_score_adj").unlink()  # exited while read
        code, out = self.main("check")
        self.assertEqual(code, 0, out)


if __name__ == "__main__":
    unittest.main()
