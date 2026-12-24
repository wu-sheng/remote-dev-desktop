#!/usr/bin/env python3
"""Verify the system service and expose its local stdio bridge to AoE."""
import argparse
import json
import subprocess
import time
from pathlib import Path

BINARY = "/opt/ai-memory/ai-memory"
AGENTS = ("claude", "codex", "kiro-opus", "antigravity")


def verify():
    messages = [
        {"method": "initialize", "params": {"protocolVersion": "2025-06-18"}},
        {"method": "tools/list"},
        {"method": "tools/call", "params": {"name": "memory_context", "arguments": {}}},
    ]
    request = "".join(json.dumps(dict(m, jsonrpc="2.0", id=i)) + "\n"
                      for i, m in enumerate(messages, 1))
    result = subprocess.check_output([BINARY, "mcp"], input=request, text=True, timeout=10)
    init, tools, context = [json.loads(line)["result"] for line in result.splitlines()]
    names = {t["name"] for t in tools["tools"]}
    if not {"memory_context", "memory_search", "memory_read", "memory_propose",
            "memory_handoff", "memory_resume"} <= names:
        raise ValueError("Unexpected MCP tool list")
    if context["isError"]:
        return False
    info = json.loads(context["content"][0]["text"])
    guidance = info.get("maintenance")
    if not guidance or guidance not in init.get("instructions", ""):
        raise ValueError("Missing or inconsistent memory maintenance guidance")
    if "repositories.csv" in info["documents"]:
        current = Path("/var/cache/ai-memory-schedules/current.json")
        if not current.exists():
            return False
        manifest = json.loads(current.read_text())
        if not 0 <= time.time() - manifest["verified_at"] < 900:
            raise ValueError("Schedule cache is stale. Check ai-memory.service")
        if not (current.parent / manifest["revision"] / "repositories.csv").is_file():
            raise ValueError("Missing schedule cache")
    print(f'{len(info["documents"])} documents, last backup sync {info["last_backup_sync"]}')
    return True


def server(agent):
    cfg = json.loads(subprocess.check_output(
        ["aoe", "--no-autostart", "mcp", "list", "--json", "--agent", agent]))
    return next((s for s in cfg["effective"] if s["name"] == "ai-memory"), None)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    deadline = time.monotonic() + (10 if args.check else 120)
    while not verify():
        if time.monotonic() >= deadline:
            raise SystemExit("Check journalctl -u ai-memory.service")
        time.sleep(2)
    if not args.check and not any(server(a) for a in AGENTS):
        subprocess.run(["aoe", "--no-autostart", "mcp", "add", "ai-memory",
                        "--command", BINARY, "--arg", "mcp"], check=True)
    for agent in AGENTS:
        cfg = server(agent) or {}
        if (cfg.get("command"), cfg.get("args"), cfg.get("transport"),
                cfg.get("provenance")) != (BINARY, ["mcp"], "stdio", "global"):
            raise SystemExit(f"Check aoe mcp list --agent {agent} for missing or conflicting ai-memory")
        print(f"{agent} resolves the global ai-memory server")


if __name__ == "__main__":
    main()
