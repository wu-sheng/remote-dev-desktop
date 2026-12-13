#!/usr/bin/env python3
"""Register this workstation's code_view_link, Published Sites and file transfer tools with Agent of Empires."""

import argparse
import json
from pathlib import Path
import shutil
import subprocess
import sys

NAME = "desktop-code-view"
# The tools the stdio server must offer: the code view link, the Published Sites tools and the
# file transfer tools.
TOOLS = ("code_view_link", "demo_publish", "demo_list", "demo_unpublish",
         "file_mount", "file_unmount", "file_list", "file_request_upload", "file_request_download",
         "file_request_status", "file_request_cancel", "file_link")


def verify_tool(command):
    messages = [
        {"jsonrpc": "2.0", "id": 1, "method": "initialize",
         "params": {"protocolVersion": "2025-06-18", "capabilities": {},
                    "clientInfo": {"name": "desktop-setup", "version": "1"}}},
        {"jsonrpc": "2.0", "method": "notifications/initialized"},
        {"jsonrpc": "2.0", "id": 2, "method": "tools/list"},
    ]
    request = "".join(json.dumps(msg) + "\n" for msg in messages)
    result = subprocess.run(command, input=request, text=True, stdout=subprocess.PIPE,
                            check=True, timeout=10)
    for line in result.stdout.splitlines():
        reply = json.loads(line)
        if reply.get("id") != 2:
            continue
        offered = {tool.get("name") for tool in reply.get("result", {}).get("tools", [])}
        missing = [name for name in TOOLS if name not in offered]
        if missing:
            raise ValueError("the selected desktop-server does not offer " + ", ".join(missing) +
                             "; install the current build first")
        return
    raise ValueError("the selected desktop-server did not list its MCP tools")


def configured_server(agent):
    command = ["aoe", "--no-autostart", "mcp", "list", "--json"]
    if agent:
        command.extend(["--agent", agent])
    data = json.loads(subprocess.check_output(command, text=True))
    return next((entry for entry in data["effective"] if entry["name"] == NAME), None)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", default=shutil.which("desktop-server") or
                        str(Path.home() / ".local/bin/desktop-server"),
                        help="installed desktop-server executable")
    parser.add_argument("--site", default="https://remotedev.ws", help="public desktop URL")
    parser.add_argument("--check", metavar="AGENT",
                        help="only verify this agent's effective configuration")
    opts = parser.parse_args()
    binary = str(Path(opts.binary).expanduser().absolute())
    args = ["mcp", opts.site.rstrip("/")]
    verify_tool([binary, *args])
    entry = configured_server(opts.check)
    if entry is None:
        if opts.check:
            raise ValueError(f"{NAME} is missing for {opts.check}")
        subprocess.run(["aoe", "--no-autostart", "mcp", "add", NAME, "--transport", "stdio",
                        "--command", binary, "--arg", args[0], "--arg", args[1]], check=True)
        entry = configured_server(None)
    if not entry or (entry.get("command"), entry.get("args"), entry.get("transport")) != (
        binary, args, "stdio"
    ):
        raise ValueError(f"{NAME} resolves to a different command. Inspect 'aoe mcp list' before changing it.")
    if not opts.check and entry.get("provenance") != "global":
        raise ValueError(f"{NAME} already exists at {entry.get('provenance')} scope. Inspect 'aoe mcp list'.")
    scope = opts.check or "the default agent"
    print(f"{NAME} is configured for {scope}. Verified {', '.join(TOOLS)} on stdio.")


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        sys.exit(f"code-view setup: {error}")
