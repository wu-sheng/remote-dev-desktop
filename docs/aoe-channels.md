# AoE Channels (optional)

[AoE Channels](https://github.com/wu-sheng/aoe-plugin-channels) is an AoE plugin that
lets an agent session ask a question in a Slack channel. A reply in that Slack thread goes back
to the same session. The desktop works without it, and nothing in this repository installs it.

## How it fits

- The plugin's worker is a Node.js process that `aoe serve` starts and stops. On this VM it
  runs inside `aoe-dashboard.service`. It adds no systemd unit, daemon or desktop-server
  change.
- The worker connects out to Slack through Socket Mode, a WebSocket, and calls Slack's Web
  API. Slack never connects in, so the plugin needs no public webhook, HAProxy rule or DNS
  change.
- Agents get the tools `ask` and `reply` under the MCP server name
  `ws_remotedev_aoe_channels__channels`. AoE supplies the session identity, so an agent cannot
  name another session.

| Agent in a structured session | How the tools reach it |
| --- | --- |
| Claude Code | AoE's own plugin MCP endpoint, the native path |
| Codex, Kiro and other host agents that accept stdio MCP servers | a small stdio connector that AoE adds to each session at launch. It relays tool calls to the worker over a private Unix socket. |

Terminal-only sessions get no tools. The connector cannot reach sandboxed agents. Claude Code
in a sandbox relies on AoE's native MCP routing. See
[architecture.md](architecture.md#aoe-channels-optional) for where the worker sits.

## Requirements

- AoE 1.28 or later in the 1.x series.
- Node.js 22.15 or later. The worker has no npm dependencies.
- A Slack workspace where you can create and install an app, and a dedicated channel with only
  trusted members.

## Set up

### 1. Create the Slack app

1. **[Create AoE Channels in Slack][create-app]**. Choose the workspace and review the prefilled
   permissions. To enter the manifest manually, open [Your Apps](https://api.slack.com/apps),
   choose **Create New App → From a manifest** and paste
   [slack-app-manifest.yaml](https://raw.githubusercontent.com/wu-sheng/aoe-plugin-channels/v0.2.0/slack-app-manifest.yaml).
2. Install the app to the workspace. Copy the **Bot User OAuth Token** (`xoxb-…`).
3. Under **Basic Information → App-Level Tokens**, generate a token with the
   `connections:write` scope. Copy this app token (`xapp-…`).
4. In the channel, run `/invite @aoe-channels`.

The manifest turns on Socket Mode and asks for three bot scopes. `chat:write` posts questions,
and `channels:history` and `groups:history` read thread replies in public and private
channels. It subscribes to `message.channels` and `message.groups` and leaves interactivity and
token rotation off.

### 2. Find the IDs

- **Workspace and channel.** Open the channel in Slack's web app. In an address of the form
  `https://app.slack.com/client/T…/C…`, the `T…` part is the workspace ID and the `C…` part
  is the channel ID.
- **Allowed users.** For each person who may answer, open their Slack profile and choose
  **Copy member ID** (`U…`).

Put the real IDs in AoE's settings only. Keep them out of this repository and its docs.

### 3. Install the plugin

```sh
aoe plugin install gh:wu-sheng/aoe-plugin-channels
```

AoE lists the capabilities the plugin asks for before it installs. Compare them with
[Trust limits](#trust-limits). The plugin ID is `ws.remotedev.aoe.channels`.

### 4. Write the credential file

As the account that runs AoE, create an empty private file first.

```sh
mkdir -p -m 700 ~/.config/aoe-channels
(umask 077 && touch ~/.config/aoe-channels/slack.json)
chmod 600 ~/.config/aoe-channels/slack.json
```

Open it in a local editor and fill in both tokens.

```json
{
  "bot_token": "xoxb-…",
  "app_token": "xapp-…"
}
```

Keep the tokens out of shell history, command lines, Git and agent prompts. When
`XDG_CONFIG_HOME` is set, the worker reads `$XDG_CONFIG_HOME/aoe-channels/slack.json`
instead, and `AOE_CHANNELS_CREDENTIALS` can name another file. The worker accepts the file only
when it is a regular file owned by the account with no group or other access. Every process of
that account can still read it.

### 5. Set the channel and the allowlist

Use the plugin's settings in the AoE dashboard, or edit AoE's `config.toml`. The IDs below are
examples.

```toml
[plugins."ws.remotedev.aoe.channels".settings]
team_id = "T0123ABCD"
channel_id = "C0123ABCD"
allowed_user_ids = ["U0123ABCD"]
dashboard_wait_seconds = 120
question_ttl_minutes = 1440
max_active_questions = 200
```

| Setting | What it does |
| --- | --- |
| `team_id` | The workspace. The worker checks the bot token's workspace with Slack's `auth.test` and stays offline when it differs. |
| `channel_id` | The one channel for questions. Replies in other channels are ignored. |
| `allowed_user_ids` | The Slack member IDs whose thread replies reach a session. With an empty list nobody gets through. |
| `dashboard_wait_seconds` | This VM waits 120 seconds for an AoE dashboard reply. The plugin default of 0 sends immediately. |
| `question_ttl_minutes` | How long a question stays linked to its session. The default is 24 hours, the maximum 30 days. |
| `max_active_questions` | How many links the worker keeps. The oldest go first. |

The worker reloads settings saved through AoE. Restart the service after editing files by hand.

### 6. Restart AoE and the sessions

AoE runs as a systemd user service on this VM. Restart it after installing the plugin or
changing the credential file.

```sh
systemctl --user restart aoe-dashboard.service
```

This restarts the worker with AoE. The dashboard is unavailable for a moment.
Use `aoe serve --restart` only for a daemon that AoE manages itself.

Then start new structured sessions, or restart the running ones that should get the tools.
Codex and Kiro sessions started before any AoE restart keep a connector whose socket is gone,
and their calls report a lost connection until the session restarts. Thread replies still
reach those sessions in the meantime.

## Use it

### Give the website two minutes

With `dashboard_wait_seconds = 120`, the agent shows its question in the session.
Answer in that session's dashboard composer within two minutes to keep Slack quiet.
If you leave it unanswered, the worker sends the question to Slack and routes thread
replies back to that session.

| What happens during the two minutes | Result |
| --- | --- |
| You send a message in the same session on the website | The worker suppresses that Slack notification. |
| You open the page, scroll, type without sending, or leave a tab open | The timer continues. |
| You answer in another session | Only that other session's pending question is affected. |
| You archive, trash or delete the session | The worker cancels its pending question. |

AoE can clear an unread indicator just because a tab is open. Instead, the worker
looks for a new dashboard prompt in the session after the question was registered.
It uses a read-only query against AoE 1.28's local `acp_events.db`. SQLite checks the
event type, sequence, and source without returning message text. Any submitted dashboard
message counts, even if it changes the subject. The worker cannot judge what an answer means.
AoE plugin storage holds one pending question per session across restarts. A new question
in that session replaces the previous one. If the worker cannot check the event database,
it keeps Slack quiet and reports the problem to the session.

### Try a question

Try this in a structured session.

> Show me the question “Which chart should appear first?” here and use Channels ask.
> Wait for my answer. If I reply in Slack, confirm my choice there with Channels reply.

- **`ask(question)`** returns a question ID. If a Slack thread is created, the message shows the AoE
  session title, the agent, a short session ID and the question ID. The agent then ends its
  turn and waits.
- **A thread reply** from an allowed user goes to the session that asked. AoE resumes a stopped
  session, or queues the reply while the agent works.
- **`reply(question_id, message)`** posts a follow-up in a thread this session started. An
  answer reaches Slack only when the agent calls `reply`.

Slack sees only what these tools post. Ordinary chat, progress and transcripts stay in AoE. The
plugin does not forward an agent's built-in question prompts, so tell the agent when to use
`ask`. A new top-level message in the channel starts nothing.

## Trust limits

- **Allowed users are operators.** Their replies enter the session as messages and can make the
  agent do anything that session may do.
- **The channel is visible.** Everyone who can read it sees the questions, session titles and
  follow-ups.
- **One account.** The worker runs with the rights of the account that runs AoE. Other
  processes of that account can read the credential file and connect to the connector's
  sockets. Review the plugin's code before installing it.
- **Filtering.** The worker accepts thread replies from allowed users in the configured
  workspace and channel. It ignores bot messages, edits and deletions. The worker does
  not forward chat transcripts to Slack.
- **Delivery is best effort.** A reply can be lost during an outage or when AoE refuses it.
  Check the session before you repeat an important instruction.
- **Links expire.** Thread links survive worker restarts and expire after
  `question_ttl_minutes`. After a change of workspace or channel, replies to old threads stop
  arriving.

| AoE capability | What the plugin uses it for |
| --- | --- |
| `runtime.worker` | running the worker and storing thread links |
| `mcp.serve` | the tools for Claude Code |
| `mcp.rewrite` | adding the connector to other agents' launches. This also shows the hook the session's other MCP server definitions. |
| `net` | Slack's Web API and Socket Mode |
| `session.read` | session titles, and dropping links when a session is archived, trashed or deleted |
| `session.message` | delivering replies. AoE allows any session, and the plugin delivers only to the session that asked. |

## Verify

`scripts/check-boot.sh` does not check AoE Channels or Slack. Check them by hand.

1. Run `aoe plugin list`. Look for `ws.remotedev.aoe.channels` with state `enabled`.
   Dashboard delay requires version 0.2.0 or later.
2. Run `aoe plugin logs ws.remotedev.aoe.channels`. It prints the path of the worker's latest
   log. These lines in that log point to a setup problem.

   | Log line | Meaning |
   | --- | --- |
   | No connection and an empty log | Check the credentials file, both tokens, `team_id`, `channel_id` and the allowed users. |
   | `credentials file …` or `credentials path …` | The file cannot be read, has the wrong owner or mode, or is not valid JSON. |
   | `auth.test failed …` | Slack refused the bot token, or Slack was unreachable. |
   | `auth.test workspace does not match configured team_id …` | The token belongs to another workspace. |
   | `socketmode: could not open a connection, retrying` | The outbound connection to Slack fails. Check the app token. |

   The worker never logs the credential file's contents.
3. In a new structured session, run the prompt from [Use it](#use-it). Leave it unanswered
   until the delay expires. Check that one question appears in Slack, your thread reply
   reaches the session, and the agent's `reply` lands in the same thread.
4. Repeat step 3 with Codex or Kiro to check the connector path.

## Turn it off

- `aoe plugin disable ws.remotedev.aoe.channels` turns the plugin off and keeps its settings.
- `aoe plugin uninstall ws.remotedev.aoe.channels` removes its files and capability grant.
  Delete the credential file and the Slack app yourself.

[create-app]: https://api.slack.com/apps?new_app=1&manifest_json=%7B%22display_information%22%3A%7B%22name%22%3A%22AoE%20Channels%22%2C%22description%22%3A%22Ask%20a%20human%20in%20Slack%20from%20inside%20an%20Agent%20of%20Empires%20session%2C%20and%20route%20the%20reply%20back%20to%20that%20session.%22%2C%22background_color%22%3A%22%232c2d30%22%7D%2C%22features%22%3A%7B%22bot_user%22%3A%7B%22display_name%22%3A%22aoe-channels%22%2C%22always_online%22%3Atrue%7D%7D%2C%22oauth_config%22%3A%7B%22scopes%22%3A%7B%22bot%22%3A%5B%22chat%3Awrite%22%2C%22channels%3Ahistory%22%2C%22groups%3Ahistory%22%5D%7D%7D%2C%22settings%22%3A%7B%22socket_mode_enabled%22%3Atrue%2C%22event_subscriptions%22%3A%7B%22bot_events%22%3A%5B%22message.channels%22%2C%22message.groups%22%5D%7D%2C%22interactivity%22%3A%7B%22is_enabled%22%3Afalse%7D%2C%22org_deploy_enabled%22%3Afalse%2C%22token_rotation_enabled%22%3Afalse%7D%7D
