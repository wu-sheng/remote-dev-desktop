# Engineering memory

The optional memory service gives structured AoE sessions one shared Qdrant store for approved engineering knowledge, runbooks, prompts, cleanup policy and the repository list. Schedule execution stays with the existing desktop user and timers. Search has no path to run a scheduled job.

## Install or upgrade

Use the workstation account on an x86-64 Ubuntu 26.04 host with Python 3.14, pip, Git, Go, curl, OpenSSL, OpenSSH, systemd, AoE and GitHub CLI. Select an existing private repository with a `main` branch. The signed-in GitHub account needs permission to manage its deploy keys.

```sh
make install-ai-memory MEMORY_REPO=OWNER/remotedev.ws-ai-memory
make check-ai-memory
scripts/check-boot.sh
```

The installer builds the Go daemon and its stdio adapter, verifies pinned Qdrant, ONNX model and Python wheel hashes, creates a non-login `ai-memory` account and installs units in the system manager. It creates a repository-specific SSH deploy key with write access for backups. It checks the GitHub host key against GitHub's metadata API. The account has its own clone under `/var/lib/ai-memory/backup`. It has no need for the desktop user's GitHub token or home directory. Keep this key private. Revoke the deploy key in the repository settings when retiring the host.

Both services run in `rddwork.slice` with a 2 GiB memory ceiling each. The installer only restarts these two services. Qdrant listens on `127.0.0.1:6333` with an API key in `/etc/ai-memory/qdrant.env`. The Go service uses `/run/ai-memory.sock`, restricted to its account and the desktop user's primary group. Members of that group share read access to all indexed content and can submit proposals. Use a private primary group. Processes with unrestricted sudo can still administer both services.

## Agent access

AoE registers `/opt/ai-memory/ai-memory mcp` globally. Start a fresh structured session to pick up the tools. For standalone clients the same command works as a stdio MCP server on this host. Run `make check-ai-memory` to check the bridge and the effective configuration for Claude, Codex, Kiro Opus and Antigravity.

- `memory_context` lists paths and the last successful sync. Supply `repo` as `owner/name` and optionally `job` as the schedule directory.
- `memory_read` takes an exact `path` and returns the full document.
- `memory_history` lists approved record changes on the remote backup branch with known push times.
- `memory_search` takes a `query` and optional `repo` and `job` filters. It returns up to six passages. Embeddings run locally in short-lived workers using [all-MiniLM-L6-v2](https://huggingface.co/Xenova/all-MiniLM-L6-v2). Always consult the full approved source before acting.
- `memory_propose` takes `path`, complete UTF-8 `text` up to 64 KiB and a `base` version. Use the version from `memory_context` for that path. Use `new` for new knowledge under `knowledge/global/slug.md` or `knowledge/owner/repo/slug.md`. Schedule proposals require a matching base and an existing supported path. Keep secrets, reports, transcripts and execution state out of proposals.

Scope filters guide retrieval. They do not provide access control. Clients decide whether to consult MCP instructions.

## Memory on the desktop

**Agents → Unified Memory** on the desktop (**Menu → Agents → Unified Memory** on phones) shows the approved records, by project and task. Open a record for its full text, its version, where it applies and its source links. Tick records to ask only about those.

Type a question and choose an agent beside the prompt. A question is a read-only search. desktop-server reads the matching approved records in full and gives them to the chosen agent in a restricted run. The answer cites the records it used, and a citation opens the record. The view warns when an answer cites nothing, and when you open a cited record that has changed since.

To have code checked or records audited, say so in the prompt, for example "Check the retry rule against the current code". The line under the prompt then says that sending it starts an AoE session, with which agent and in which project. For two or three independent answers, name the agents, for example "Ask claude and claude-company what the retry rule is".

- Changing the agent sends nothing and keeps the prompt, the selected records and the conversation on screen.
- Follow-ups include up to three recent answers from the same project, task and record selection, newest first within a 30,000-byte budget. Earlier turns are reference material. The desktop re-reads cited sources in scope. Context follows a change of agent on the next send, including across logins. Use **Exclude from context** to omit an answer. Independent comparisons and separate AoE work sessions receive no automatic context.
- Send `/new` or `/ new` to clear the chat, selected records and open drafts. This keeps the agent, project and task. It cancels outstanding reader requests. It cannot undo a confirmed change or stop a separate AoE session.
- Agents marked **sessions only** cannot be limited to reading. With one of them selected, a question lists the matching records and asks no agent.
- Describe one knowledge change in ordinary language. For example, ask to add a rule, update the guidance just discussed or remove a clause. Select the exact record if the target is unclear. Clear the selection to add a new document. The agent can propose a draft or ask for clarification. Refine the draft in chat or discard it.
- Check the path and diff. **Review change** validates the base against the current source. Only the separate **Confirm** button queues that exact edit. Typing “yes” cannot publish. Confirmation expires after ten minutes. Check **History** after the next successful sync. A conflict needs a fresh review.
- Removing part of a document updates it. For a whole record, review the deletion diff and choose **Confirm deletion**. The next successful sync removes the record from the current private backup, Qdrant and search. Earlier commits and the removal event remain in History. Schedule definitions and proposals from other agents use [host review](#review-and-backup).

Open **History** to see approved changes and GitHub sync events across all projects. Filter by record path or commit, open a path for its current contents or follow the commit link for the historical diff. The list covers up to 100 export commits. Times use your local timezone. When a push timestamp has expired from Git's reflog, the commit time remains available. History excludes searches, answers and work sessions.

For Codex, Kiro and Antigravity readers, install Bubblewrap at `/usr/bin/bwrap` and enable its normal Linux user namespaces. The reader needs a file-based login under the selected account. Unsupported profiles stay available for work sessions where AoE supports them. To test a specific login with a synthetic question that uses its quota, set `TEST_MEMORY_READERS` to the selected agent name and run `scripts/bounded /usr/local/go/bin/go test -count=1 -run TestInstalledReader ./internal/memory/`.

The view uses `memory_context`, `memory_read`, `memory_search` and `memory_history` over the same socket as `ai-memory mcp`. Each question uses the quota of the login it runs with. [The architecture](architecture.md#memory-view) describes the limits and how they are enforced.

### Enable browser confirmation

The optional review route assumes the HAProxy session cookie checks and the `/var/lib/haproxy` chroot from this deployment. Every signed-in desktop user can confirm knowledge edits. Enable it only for a trusted desktop. After installing ai-memory, run `make install-memory-review` and install the desktop with `make install`. The service requires the new systemd socket on subsequent boots. Use the [proxy deployment procedure](../README.md#deploy) with `--memory-review` and retain `--demos` on demo hosts. The test listener refuses publication even with its test password. Without the review route the desktop can still show drafts.

Only the proxy connects to the separate review socket. Both POST requests require a valid signed-in cookie at the proxy and the desktop's exact HTTPS origin, same-origin fetch metadata, JSON and `X-Desk-Request: 1` at the service. The first returns a short-lived ticket bound to one proposal digest and the current source. The second consumes that ticket, verifies the edit again and moves the matching proposal into the approved queue. The normal sync checks versions and competing edits. MCP and the loopback desktop API have no approval operation.

## Shared context and task handoffs

Use `memory_context` with the canonical `repo` and an activity such as `review`, `merge`, `implement` or `design` in `task`. The response lists complete document paths and a content version for each. Read applicable guidance with `memory_read` before relying on search. Pass the same filters to `memory_search`. A `job` selects its current scheduler files, including its full runbook. Job names and activity names serve different purposes.

An optional first line in Markdown narrows the audience for retrieval. A record shared by two repositories can use a single path under `knowledge/global/`.

```markdown
<!-- memory {"repos":["org/api","org/client"],"tasks":["review","design"]} -->
# Network compatibility
```

Each listed activity matches independently. Omitting `tasks` includes all activities. Use `jobs` to target scheduler names. An explicit repository or job list takes precedence over the path. Without a list the existing global and per-repository paths apply. Calling context without filters returns the catalog. Filters are for relevance, and everyone with socket access can read the catalog.

For a transfer between agents, use a specific work item ID as `task` on the two handoff tools. For example, a reviewer can call `memory_handoff` with this input.

```json
{"repo":"org/api","task":"pr-123","base":"new","text":"Reviewed the mixed-version request path. Client tests pass. Check the old-reader fixture next."}
```

The receiving agent calls `memory_resume` with `{"repo":"org/api","task":"pr-123"}`. It should verify the current branch and PR status before acting, and pass the returned `revision` as `base` on an update. A stale revision fails, so re-read the entry before merging changes. A handoff never grants permission to perform a new action.

Keep handoffs under 8 KiB. Include scope, evidence, unresolved issues and the next step. Omit secrets, customer data and transcripts. The current summary is available to other local clients for seven days after the last update. The service stores it under `state/handoffs` outside Git and Qdrant, and removes expired entries during sync. No external messages are sent. Use `memory_propose` for durable decisions.

On an installed host, `make upgrade-ai-memory-service` updates the Go executable and service unit, provisions the schedule cache and restarts the memory API. Refresh older agent sessions to rediscover the tool list.

## Learning from previous reviews

Keep each reusable lesson in a single record. Lead with the engineering principle and the risk it addresses. Identify the affected components, features, versions, exceptions and a way to test the claim. Link to the relevant discussion, decision or code revision for provenance. Keep PR numbers, merge state and acceptance history out of the rule itself. A merged change documents a choice under particular constraints. It may have been a temporary workaround or one of several valid implementations.

For example, a past fix may have added a lock to protect a shared queue. The durable question is which operations must be atomic and which threads own the data. When another component switches to a single writer, check callbacks, shutdown paths and ownership transfers before carrying the old lock requirement forward. Ask for a concurrency test and relevant performance measurements.

When current evidence conflicts with an earlier conclusion, cite that conclusion and its reasoning. Identify the changed assumption, compare current implementations and supported consumers, and discuss whether to retain, narrow, replace or retire the guidance. A new feature can need a different rule while older deployments still rely on the original contract. Preserve both scopes when appropriate. Update existing guidance in place and use Git history for earlier wording.

## When to ask about memory changes

The MCP server sends maintenance guidance at initialization and repeats it in the `maintenance` field of every `memory_context` result. Read the repository’s `architecture.md` when present. It gives a starting point for any task. Verify its pinned snapshot against the branch and applicable root and nested instructions.

Ask as soon as a conflict affects the current decision. Show both sources, the affected versions and what depends on the answer. Continue independent work while the decision is open. For other material changes, group suggestions into one question before handing off or finishing.

- **Add** a lasting decision, interface, dependency or deployment constraint that another agent will need and existing records omit.
- **Update** an existing record when behavior changes. When a component stabilizes, cite evidence such as an accepted contract, release or regression coverage. Ask whether to replace experimental caveats with the supported behavior, compatibility expectations and remaining exceptions.
- **Retire** obsolete or duplicate advice after checking maintained branches and consumers. Propose the replacement or a short retirement note pointing to the current guidance. Preserve decisions that explain why the constraint existed. When the maintainer explicitly requests full removal, use `memory_propose` with `action=remove`, empty text and the current knowledge version as `base`. This only stages a proposal. Schedule deletion is unsupported.

Show the target path, repository, component, task scope, current wording, proposed change and supporting source. Reuse the existing path where possible. Keep shared rules in one place. For example, “The released API now supports retries and the integration tests cover reconnects. May I update the transport section in this project's architecture guide and keep the old warning only for clients before version 2?”

Skip routine edits, transient incidents and guesses. Use handoffs for unfinished work. Scheduled agents should leave suggestions in their normal review output without blocking the job. After the user agrees, re-read the current version and stage the complete document via `memory_propose`. A changed base needs reconciliation. Agents must never approve their own proposals.

## Review and backup

A proposal stays on disk until a human reviews it. Compare it with the current document before approving a replacement. With the ID returned by `memory_propose`, inspect the pending file. Only after approval, move it into the approved directory.

```sh
id=REPLACE_WITH_ID
dir=/var/lib/ai-memory/state
sudo -u ai-memory cat "$dir/pending/$id.json"
# After review and approval
sudo -u ai-memory mv -n "$dir/pending/$id.json" "$dir/approved/"
```

Every five minutes the daemon fetches the private repository, fast-forwards its clone and checks the content IDs and base versions in the approved queue. Competing or stale edits move to `state/conflicts/` for a new review. Read the current record, reconcile differences and submit a fresh proposal. The daemon saves the accepted documents to Qdrant, exports only approved paths, and pushes to `main`. A failed push leaves the approval available for retry. Never edit an exported record directly. Qdrant will restore its own version.

## Schedule definitions

For scheduler setup, changes or recovery, start with `memory_context` using `{"task":"schedule"}`. Omit `job` so discovery also works before a new job exists. Read `knowledge/global/scheduler-setup.md` when listed. Then query an existing job by name to get its current definitions and versions. Adding a new job requires extending the service and launcher path lists before enabling a timer.

Use the same proposal and human approval process for the 11 baseline records and the optional weekly audit.

| Scope | Records |
|---|---|
| All jobs | `repositories.csv` |
| `sw-cve-fixer` and `sw-gha-watcher` | Each has `JOB.md`, `WATCH.md` and `RUNBOOK.md` |
| `sw-graalvm-sync` | `JOB.md` and `RUNBOOK.md` |
| `cleanup` | `RUNBOOK.md` and `policy.json` |
| `memory-audit` | Optional self-contained `RUNBOOK.md` for weekly review |

Inspect repository scope, reviewer names, approval policy and deletion thresholds as permission-sensitive changes. The CSV validator checks the existing Apache and SkyAPM scope, unique order, branches, approval modes and reviewers. The cleanup validator accepts exactly the predefined positive integer settings. Scripts, timer calendars, unit templates, secrets, execution state and reports cannot be proposed as scheduling records. Maintain executable code and timers in Git. Keep state and reports local.

On first installation a trusted backup containing schedules must include the complete set. Before upgrading an older installation, extract its existing cleanup thresholds into `cleanup/policy.json` and deploy the matching runtime scripts. The daemon imports a full set when no schedule records exist. A partial Qdrant set stops synchronization and requires recovery. A knowledge-only installation can omit all schedule paths.

For a weekly audit, first deploy the compatible scheduler reader and service. An existing installation retains its baseline generation until a human approves `memory-audit/RUNBOOK.md` with base `new`. Only this extra schedule path supports new proposals and it requires the complete baseline. A missing audit record after backup stops refresh. The approved runbook doubles as the trigger, so it has no separate editable prompt. Verify the expanded snapshot and preview the pinned trigger before enabling the timer. Keep reports and progress local. The job reports recommendations for human review and cannot confer approval.

After successful backup and indexing the service publishes the complete generation under `/var/cache/ai-memory-schedules`. The installer grants the desktop group read access. A manifest switches to the new generation atomically. Each successful sync refreshes its verification time. Old generations stay available for runs that already started.

At dispatch the scheduler fetches the full definitions with `memory_context` and `memory_read`, compares versions and file contents, and checks the generation digest. Agents receive the approved prompt with pinned runbook and repository paths. The Actions helper rejects an outdated pin. Cleanup reads only validated numeric policy values into fixed variables. When the bridge is unreachable or initializing, the scheduler can use a verified generation less than 15 minutes old. Missing data, a future date, corruption, an expired cache or a persistent disagreement stops dispatch. Semantic search never supplies job instructions.

Check the installed scheduler without triggering a job.

```sh
cd ~/workspaces/schedules
python3 -I schedule.py check
python3 -I sw-gha-watcher/audit.py targets
cleanup/run.sh --check-policy
```

Run `./use-runtime-checkout.sh` in a clean scheduler checkout to hide exported documents with Git sparse checkout. Scripts, systemd units and ignored runtime data remain in place. The service uses its own full clone. The user checkout can lag the latest backup commit. Fast-forward before changing scripts or timers.

## Recovery and verification

On a fresh host, install against the same repository. The service imports missing approved records from Git and rebuilds its search collection. Pending proposals and edits that have not reached Git are local. Restore the live scheduler checkout separately following the private repository README. Installation does not start jobs.

Check `journalctl -u ai-memory -u ai-memory-qdrant` for errors. Failed syncs retry after 30 seconds. A non-fast-forward update stops publication. Inspect the service clone and resolve any divergence before restarting `ai-memory.service`. Never force-push a recovery.

To exercise the write and restore path in isolation, run the following after installation. The test starts its own temporary Qdrant instance and uses a local Git remote.

```sh
TEST_QDRANT=/opt/ai-memory/qdrant scripts/bounded /usr/local/go/bin/go test -race -count=1 ./cmd/ai-memory
```
