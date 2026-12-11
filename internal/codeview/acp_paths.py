# Reads the path metadata of one AoE session's tool calls from AoE's acp_events.db, read-only.
# desktop-server embeds this file and runs it as `python3 -I -S -c <this> <args>` (see acp.go).
#
# Arguments: db session after anchor_seq anchor_at incarnation window
#   after                the last seq read before (0 for none)
#   anchor_seq/at        the seq and created_at of the last event at or before `after`, to tell
#                        an appended history from a rewritten one
#   incarnation          AoE's history store incarnation seen before ("" for none)
#   window               how many seqs to read past `after`
#
# Prints one JSON object: {"incarnation", "reset", "hi", "upto", "anchor_seq", "anchor_at",
# "rows": [{"s": seq, "t": type, "i": tool call id, "v": value}]}, rows by seq, where type 0 is a
# tool call's start (v: its kind), 1 a path it names (v: "f" for a file, or "p" for a file or
# directory, then the absolute path), 2 its completion (v: "0" when it succeeded, "1" when not).
#
# Only tool call events are read, and SQLite hands this script only the fields named here: tool
# call ids, kinds, error flags, the arguments' file_path, filePath, path, cwd, working_dir,
# working_directory, workdir and operations[].path, the edits' diffs[].path, and the filePath of
# the file a tool's metadata names (Claude Code's toolResponse.file and bashEditDiff.files[]).
# No message, prompt, command, title, tool output or file content is selected, so none can be
# printed.
import json
import sqlite3
import sys
import urllib.parse

ROWS = """
WITH ev AS (
  SELECT seq, discriminant AS d, event_json AS j FROM acp_events
  WHERE session_id = :s AND discriminant IN ('ToolCallStarted', 'ToolCallUpdated', 'RawAgentUpdate', 'ToolCallCompleted')
    AND seq > :lo AND seq <= :hi
),
args AS (
  SELECT seq,
    CASE d WHEN 'ToolCallStarted' THEN json_extract(j, '$.ToolCallStarted.tool_call.id')
      ELSE json_extract(j, '$.ToolCallUpdated.tool_call_id') END AS id,
    CASE d WHEN 'ToolCallStarted' THEN json_extract(j, '$.ToolCallStarted.tool_call.args_preview')
      ELSE json_extract(j, '$.ToolCallUpdated.args_preview') END AS a
  FROM ev WHERE d IN ('ToolCallStarted', 'ToolCallUpdated')
),
good AS (SELECT seq, id, a FROM args WHERE json_valid(a) AND json_type(a) = 'object'),
paths AS (
  SELECT good.seq, good.id, CASE WHEN f.key IN ('file_path', 'filePath') THEN 'f' ELSE 'p' END AS k, f.value AS p
    FROM good, json_each(good.a) AS f
    WHERE f.key IN ('file_path', 'filePath', 'path', 'cwd', 'working_dir', 'working_directory', 'workdir')
  UNION ALL SELECT good.seq, good.id, 'p', json_extract(o.value, '$.path')
    FROM good, json_each(good.a, '$.operations') AS o WHERE o.type = 'object'
  -- A preview cut short is no longer JSON: its first key alone is taken, if it names the file.
  UNION ALL SELECT seq, id, 'f', substr(a, length(pre) + 1, instr(substr(a, length(pre) + 1), '"') - 1)
    FROM args, (SELECT '{"file_path":"' AS pre UNION ALL SELECT '{"filePath":"')
    WHERE NOT json_valid(a) AND substr(a, 1, length(pre)) = pre AND instr(substr(a, length(pre) + 1), '"') > 1
  UNION ALL SELECT ev.seq, json_extract(ev.j, '$.ToolCallUpdated.tool_call_id'), 'f', json_extract(x.value, '$.path')
    FROM ev, json_each(ev.j, '$.ToolCallUpdated.diffs') AS x WHERE ev.d = 'ToolCallUpdated' AND x.type = 'object'
  -- The file a tool's metadata names, which comes before the call's completion.
  UNION ALL SELECT seq, json_extract(j, '$.RawAgentUpdate.payload.toolCallId'), 'f',
      json_extract(j, '$.RawAgentUpdate.payload._meta.claudeCode.toolResponse.file.filePath')
    FROM ev WHERE d = 'RawAgentUpdate'
  UNION ALL SELECT ev.seq, json_extract(ev.j, '$.RawAgentUpdate.payload.toolCallId'), 'f', json_extract(x.value, '$.filePath')
    FROM ev, json_each(ev.j, '$.RawAgentUpdate.payload._meta.claudeCode.toolResponse.bashEditDiff.files') AS x
    WHERE ev.d = 'RawAgentUpdate' AND x.type = 'object'
)
SELECT seq, 0, json_extract(j, '$.ToolCallStarted.tool_call.id'), json_extract(j, '$.ToolCallStarted.tool_call.kind')
  FROM ev WHERE d = 'ToolCallStarted'
UNION ALL SELECT seq, 1, id, k || p FROM paths
  WHERE typeof(p) = 'text' AND substr(p, 1, 1) = '/' AND length(p) <= 4096 AND instr(p, char(92)) = 0
UNION ALL SELECT seq, 2, json_extract(j, '$.ToolCallCompleted.tool_call_id'),
    CASE json_type(j, '$.ToolCallCompleted.is_error') WHEN 'false' THEN '0' ELSE '1' END
  FROM ev WHERE d = 'ToolCallCompleted'
ORDER BY 1, 2
"""


def main():
    db, session = sys.argv[1], sys.argv[2]
    after, anchor_seq, anchor_at = int(sys.argv[3]), int(sys.argv[4]), int(sys.argv[5])
    seen_incarnation, window = sys.argv[6], int(sys.argv[7])
    con = sqlite3.connect("file:" + urllib.parse.quote(db) + "?mode=ro", uri=True, timeout=2,
                          isolation_level=None)
    try:
        con.execute("PRAGMA query_only = ON")
        con.execute("BEGIN")  # one snapshot for every query below
        try:
            row = con.execute("SELECT incarnation FROM acp_history_store WHERE id = 1").fetchone()
            incarnation = row[0] if row and isinstance(row[0], str) else ""
        except sqlite3.OperationalError:
            incarnation = ""  # an older store without one
        hi = con.execute("SELECT max(seq) FROM acp_events WHERE session_id = ?", (session,)).fetchone()[0] or 0
        reset = False
        if after > 0:
            same = anchor_seq == 0 or con.execute(
                "SELECT 1 FROM acp_events WHERE session_id = ? AND seq = ? AND created_at = ?",
                (session, anchor_seq, anchor_at)).fetchone() is not None
            if incarnation != seen_incarnation or hi < after or not same:
                reset, after = True, 0  # the history was replaced or rewritten: read it again
        upto = min(hi, after + window)
        rows = [{"s": s, "t": t, "i": i, "v": v}
                for s, t, i, v in con.execute(ROWS, {"s": session, "lo": after, "hi": upto})
                if isinstance(i, str) and isinstance(v, str)]
        anchor = con.execute(
            "SELECT seq, created_at FROM acp_events WHERE session_id = ? AND seq <= ? ORDER BY seq DESC LIMIT 1",
            (session, upto)).fetchone() or (0, 0)
    finally:
        con.close()
    json.dump({"incarnation": incarnation, "reset": reset, "hi": hi, "upto": upto,
               "anchor_seq": anchor[0], "anchor_at": anchor[1], "rows": rows}, sys.stdout)


if __name__ == "__main__":
    try:
        main()
    except Exception as e:  # the kind of failure only: no data from the store
        sys.stderr.write(type(e).__name__ + "\n")
        sys.exit(1)
