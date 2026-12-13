#!/usr/bin/env python3
"""Point Docker's default cgroup-parent at rddwork.slice.

Usage: python3 scripts/docker-resources.py plan|install|check|remove

Run as the workstation user; sudo -n is used only to read a private config,
validate the candidate and write it. Nothing restarts dockerd. The config's
values are never printed. Run `remove` only if you installed the key with
`install`: it deletes "cgroup-parent" only when it is "rddwork.slice".
"""
import json
import os
import stat
import subprocess
import sys

CONFIG = "/etc/docker/daemon.json"
SLICE = "/etc/systemd/system/rddwork.slice"
KEY, VALUE = "cgroup-parent", "rddwork.slice"


class Refused(Exception):
    pass


def _no_duplicates(pairs):
    keys = [k for k, _ in pairs]
    if len(keys) != len(set(keys)):
        raise Refused(f"{CONFIG} has duplicate keys; fix it by hand")
    return dict(pairs)


def parse(raw):
    """Parse the config's bytes. An empty, non-UTF-8 or ambiguous file is refused."""
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError:
        raise Refused(f"{CONFIG} is not valid UTF-8") from None
    if not text.strip():
        raise Refused(f"{CONFIG} is empty; dockerd rejects it, fix it by hand")
    try:
        cfg = json.loads(text, object_pairs_hook=_no_duplicates)
    except ValueError as e:
        raise Refused(f"{CONFIG} is not valid JSON (line {e.lineno})") from None
    if not isinstance(cfg, dict):
        raise Refused(f"{CONFIG} is not a JSON object")
    return cfg


def merge(cfg):
    """Return (new config, changed). Refuses a different existing parent."""
    if KEY in cfg and cfg[KEY] != VALUE:
        raise Refused(f"{CONFIG} already sets {KEY} to another value; not changing it")
    if cfg.get(KEY) == VALUE:
        return dict(cfg), False
    return {**cfg, KEY: VALUE}, True


def unmerge(cfg):
    """Return (new config, changed). Deletes the key only when it is ours."""
    if KEY not in cfg:
        return dict(cfg), False
    if cfg[KEY] != VALUE:
        raise Refused(f"{CONFIG} sets {KEY} to another value; not removing it")
    return {k: v for k, v in cfg.items() if k != KEY}, True


def sudo(*args, data=None):
    r = subprocess.run(["sudo", "-n", *args], input=data, capture_output=True)
    if r.returncode != 0:
        raise Refused(f"sudo -n {args[0]} failed (exit {r.returncode})")
    return r.stdout


def _lstat(p):
    """lstat p; None only when it is truly absent. Unreadable is an error."""
    try:
        return os.lstat(p)
    except FileNotFoundError:
        return None
    except PermissionError:
        raise Refused(f"cannot inspect {p} (permission denied); refusing") from None


def _identity(st):
    return None if st is None else (st.st_dev, st.st_ino, st.st_size, st.st_mtime_ns)


def load():
    """Return (config, lstat of the config or None when absent)."""
    d = _lstat(os.path.dirname(CONFIG))
    if d is None:
        return {}, None
    if not stat.S_ISDIR(d.st_mode):
        raise Refused(f"{os.path.dirname(CONFIG)} is not a directory (or is a symlink); refusing")
    st = _lstat(CONFIG)
    if st is None:
        return {}, None
    if not stat.S_ISREG(st.st_mode):
        raise Refused(f"{CONFIG} is not a regular file; refusing")
    try:
        fd = os.open(CONFIG, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except PermissionError:
        raw = sudo("cat", "--", CONFIG)
    else:
        with os.fdopen(fd, "rb") as f:
            if _identity(os.fstat(f.fileno())) != _identity(st):
                raise Refused(f"{CONFIG} changed while reading; try again")
            raw = f.read()
    return parse(raw), st


def write(cfg, st):
    data = (json.dumps(cfg, indent=2) + "\n").encode()
    parent = os.path.dirname(CONFIG)
    if _lstat(parent) is None:
        sudo("mkdir", "-m", "0755", "--", parent)  # fails if it appeared meanwhile
    tmp = sudo("mktemp", os.path.join(parent, ".daemon.json.XXXXXX")).decode().strip()
    try:
        sudo("tee", "--", tmp, data=data)
        mode = f"{st.st_mode & 0o7777:o}" if st else "600"
        owner = f"{st.st_uid}:{st.st_gid}" if st else "0:0"
        sudo("chown", owner, "--", tmp)
        sudo("chmod", mode, "--", tmp)
        sudo("dockerd", "--validate", f"--config-file={tmp}")
        if st is None:
            sudo("ln", "-T", "--", tmp, CONFIG)  # refuses to replace a file created meanwhile
            sudo("rm", "-f", "--", tmp)
        else:
            if _identity(_lstat(CONFIG)) != _identity(st):
                raise Refused(f"{CONFIG} changed since it was read; not overwriting it")
            sudo("mv", "-fT", "--", tmp, CONFIG)
    except Refused:
        subprocess.run(["sudo", "-n", "rm", "-f", "--", tmp], capture_output=True)
        raise


def main(argv):
    if len(argv) != 2 or argv[1] not in ("plan", "install", "check", "remove"):
        print(__doc__.strip(), file=sys.stderr)
        return 2
    cmd = argv[1]
    cfg, st = load()
    if cmd == "check":
        ok_cfg = cfg.get(KEY) == VALUE
        ok_slice = os.path.isfile(SLICE)
        print(f"{CONFIG} {KEY}: {'ok' if ok_cfg else 'not set to ' + VALUE}")
        print(f"{SLICE}: {'installed' if ok_slice else 'missing'}")
        return 0 if ok_cfg and ok_slice else 1
    new, changed = (unmerge if cmd == "remove" else merge)(cfg)
    verb = "remove" if cmd == "remove" else "set"
    if cmd == "plan":
        print(f"would {verb} {KEY}={VALUE} in {CONFIG}" if changed else "nothing to change")
        if not os.path.isfile(SLICE):
            print(f"note: {SLICE} is missing; install would refuse")
        return 0
    if cmd == "install" and not os.path.isfile(SLICE):
        raise Refused(f"{SLICE} is missing; install the slice first")
    if not changed:
        print("nothing to change")
        return 0
    write(new, st)
    print(f"{verb} {KEY}={VALUE} in {CONFIG}")
    print("dockerd was not restarted: restart it manually (sudo systemctl restart docker) to apply")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv))
    except (Refused, OSError) as e:
        print(f"error: {e}", file=sys.stderr)
        sys.exit(1)
