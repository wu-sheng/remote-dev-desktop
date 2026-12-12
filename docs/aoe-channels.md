# AoE Channels (optional)

[AoE Channels](https://github.com/wu-sheng/aoe-plugin-channels) is an AoE plugin that
lets you choose a session by direct message or answer an agent’s question in a Slack thread.
Each thread routes your replies to one session. The desktop works without it, and nothing in this repository installs it.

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
- A Slack workspace where you can create and install an app, and a DM with the bot or a dedicated
  channel with trusted members.

## Set up

### 1. Create the Slack app

**For a personal DM**, use [Slack Apps](https://api.slack.com/apps) → **Create New App → From a manifest** and paste the [DM manifest](https://raw.githubusercontent.com/wu-sheng/aoe-plugin-channels/v0.7.0/slack-dm-manifest.yaml).
It enables replies in **App Home → Messages Tab** and subscribes to `message.im`. Install the
app and generate both tokens as in steps 2 and 3 below. Skip the channel invitation. Set
`channel_id` to the DM conversation ID, the `D…` part following `/archives/` in a copied
Slack message link. Limit `allowed_user_ids` to your member ID.

**For a shared channel**, use the following steps.

1. **[Create AoE Channels in Slack][create-app]**. Choose the workspace and review the prefilled
   permissions. To enter the manifest manually, open [Your Apps](https://api.slack.com/apps),
   choose **Create New App → From a manifest** and paste
   [slack-app-manifest.yaml](https://raw.githubusercontent.com/wu-sheng/aoe-plugin-channels/v0.7.0/slack-app-manifest.yaml).
2. Install the app to the workspace. Copy the **Bot User OAuth Token** (`xoxb-…`).
3. Under **Basic Information → App-Level Tokens**, generate a token with the
   `connections:write` scope. Copy this app token (`xapp-…`).
4. In the channel, run `/invite @aoe-channels`.

The channel manifest turns on Socket Mode and asks for three bot scopes. `chat:write` posts questions,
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
examples. Replace the example dashboard origin with your site.

```toml
[plugins."ws.remotedev.aoe.channels".settings]
team_id = "T0123ABCD"
channel_id = "D0123ABCD"  # D for a bot DM, C for a channel
session_search_agent = ""  # optional, see the search section below
allowed_user_ids = ["U0123ABCD"]
dashboard_wait_seconds = 120
dashboard_activity_window_seconds = 1800
slack_activity_window_seconds = 300
blocking_question_timeout_seconds = 1800
dashboard_url = "https://desktop.example.org"
native_replies = false  # optional, personal DM only
native_replies_port = 8080
question_ttl_minutes = 1440
max_active_questions = 200
```

| Setting | What it does |
| --- | --- |
| `team_id` | The workspace. The worker checks the bot token's workspace with Slack's `auth.test` and stays offline when it differs. |
| `session_search_agent` | With plugin 0.5.0, set this to `"claude"` for assisted search in DMs. The default empty string keeps searches local. |
| `channel_id` | The one DM or channel for questions. Messages elsewhere are ignored. |
| `allowed_user_ids` | The Slack member IDs whose thread replies reach a session. With an empty list nobody gets through. |
| `dashboard_wait_seconds` | Wait two minutes if the desktop is open with no known input, or its status is unavailable. |
| `dashboard_activity_window_seconds` | Enable adaptive delivery and keep the website active for 30 minutes after input. A value of 0 disables adaptive delivery. |
| `slack_activity_window_seconds` | In Auto, prefer Slack for five minutes after activity in the selected channel, until newer dashboard input. |
| `blocking_question_timeout_seconds` | Remind once after 30 minutes if an active dashboard user left a blocking question unanswered. |
| `dashboard_url` | HTTPS origin for links back to a native question or approval. |
| `native_replies` | With plugin 0.7.0 or later, allow one trusted DM user to answer native questions and authorize individual actions. Off by default. |
| `native_replies_port` | Port of the trusted local AoE HTTP server. The default is 8080. |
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

### Choose a session in a DM

AoE Channels 0.4.0 adds commands for direct messages. Try this sequence on your phone.

1. In the app's **Messages** tab, send `sessions` to list active sessions, or `search api` to find sessions whose title, agent or ID prefix matches. Use `all` to include idle and stopped sessions.
2. Send a result number, for example `2`. To choose from a particular list, reply with the number in that list's thread. The worker remembers results for 15 minutes. You can also send `open <session title>`.
3. The bot posts a new message naming the chosen session. Use **Reply in thread** on that message to start the conversation. The bot confirms delivery or queueing. The agent receives instructions to answer and ask follow-up questions in that thread.

Every pick opens a fresh thread, even for the same session. **Both threads stay usable and share one agent context.** Instructions, earlier decisions and file changes in one can affect the other. Start separate AoE sessions for independent work. Replying in either thread targets its original session. Top-level DM text is reserved for commands. Type `help` for the list or use `next` and `prev` to page through results.

### Search by description

With AoE Channels 0.5.0 you can send `search the project that monitors AI agents` to find a session whose title uses different words. A name, agent or ID match works locally. If you enable assisted search, make sure the account running AoE can run the signed-in Claude CLI. Set `session_search_agent = "claude"` in the plugin settings.

The worker asks Claude Haiku to rank candidates when a direct match fails. This can use your Claude quota. The search passes your query and numbered candidate titles, agent names and statuses to the model. Keep sensitive text out of queries and titles. It does not send transcripts, filesystem paths or internal IDs as search fields. Results are suggestions. You still choose a session before sending it a message. Use `all` or a more specific name if the agent is unavailable.

### Auto and Leaving

Open the profile at the right of the desktop header. **Slack Not Connected** means the
desktop has no live connection report from the plugin. The mode controls appear once the
plugin verifies the workspace, connects to Slack and has adaptive delivery enabled. The
choice applies to **every session** on this workstation, across browsers and devices.
The separate connection light reports desktop health. It can be green while Slack is offline.

**Log out** is available in either state. Choose **Log out** a second time to sign out on
this browser. Cancel, Escape or tapping outside the dialog keeps the session open.

**Leaving** sends new questions straight to Slack and releases unanswered questions already
waiting. Replies stay in their original threads. A background tab or a quiet period on Slack
leaves the mode unchanged. Choose **Auto** or give an agent input to switch back. Input clears Leaving even during a Slack disconnect.

**Reading keeps the current timer and mode.** You can open or reload the page, switch sessions, search, scroll, copy a message or inspect a plan. These actions keep the tab online without restarting the countdown. They also leave Slack forwarding on if it has already started.

**Input to an agent restarts the timer.** Editing a chat draft counts even before you send it. Sending or queuing a message, answering a question and making an approval decision count too. The phone toolbar follows the same rule.

With AoE Channels 0.6.0 or later, **Auto 29:59** in the profile shows minutes and seconds until Slack takes over. The timer starts from the last dashboard input on any device. Reading the page or opening the menu leaves it running. At zero, **Leave (Auto)** means the plugin forwards new questions immediately and checks unanswered ones on its next poll. The switch stays on Auto. No message is sent just because the clock reaches zero.

The next dashboard input restarts the timer. A newer Slack message can also put the profile in **Leave (Auto)** during the Slack activity window. The timer describes global forwarding. A blocking question can have an earlier reminder of its own.

In **Auto**, the most recent explicit input takes priority when both channels are active. These examples use the settings above.

| What you do | What happens |
| --- | --- |
| Close the last desktop tab | Questions go straight to Slack once the server detects the closure. |
| Open a tab with no recorded input | The profile shows **Auto**. The plugin gives you two minutes to reply to each question. |
| Leave the dashboard idle for 30 minutes after input | **Leave (Auto)** appears even with the tab open. Unanswered and new questions go to Slack. |
| Edit a draft, send a message or answer an agent | The website takes priority for 30 minutes. Routine questions stay quiet. |
| Leave a blocking choice unanswered while using the website | The plugin reminds you once, 30 minutes after the question first appeared. Activity in other sessions cannot push that deadline back. |
| Post or reply in the configured Slack channel | All sessions prefer Slack for five minutes. Only replies in linked threads reach an agent. |

The desktop registers each tab with a random ID and sends a heartbeat every ten seconds.
A tab that closes normally reports its departure. A tab that disappears without reporting
expires after 75 seconds, plus up to ten seconds for cleanup. Background browser throttling can
also expire a tab. Presence and automatic return to Auto require the **/desktop** frame.
Plain AoE pages, including unframed full-screen and standalone views, do not send these
heartbeats. A worker checks for changes about every five seconds. If desktop state is stale,
the ordinary dashboard wait provides a fallback.

### Answering a question

- **Channels questions** use the MCP tool `ask`. An agent can pass `blocking=true` when it
  cannot proceed. A dashboard message submitted in that same session after the question
  counts as an answer, even if the subject changes. The plugin checks event metadata in
  AoE 1.28's local `acp_events.db`. Each session can have one pending MCP question.
- **Native choices and approvals** use their own request IDs. By default Slack gets a reminder
  with the session name and a link when configured. Shared channels always use this mode.

### Answer native requests in a personal DM

Use AoE Channels 0.7.0 or later with adaptive delivery, one bot DM and exactly one allowed
member. For an existing app, enable **Interactivity & Shortcuts → Interactivity** in
[Slack Apps](https://api.slack.com/apps) and save. Socket Mode carries the button clicks.
Set `native_replies = true` in AoE’s plugin settings. Only enable this if Slack may receive
the question text, options and tool details for your sessions.

The same Auto and Leaving rules apply. On a new card, check what the agent is requesting,
then use a button or follow the typed instructions in that card’s thread. An answer on the
website closes the same request. Permanent permission changes, older reminders and requests
marked dashboard-only still require the website. See the [plugin guide](https://github.com/wu-sheng/aoe-plugin-channels#native-questions-and-approvals).

### Try a question

Try this in a structured session.

> Show me the question “Which chart should appear first?” here and use Channels ask.
> Wait for my answer. If I reply in Slack, confirm my choice there with Channels reply.

- **`ask(question)`** returns a question ID. If a Slack thread is created, the message shows the AoE
  session title, the agent, a short session ID and the question ID. The agent then ends its
  turn and waits.
- **A thread reply** from an allowed user goes to the session that asked. AoE resumes a stopped
  session, or queues the reply while the agent works.
- **`reply(question_id, message)`** posts a follow-up in a thread linked to that session.
  A host agent without the tool may receive a one-use local reply command in the prompt. Keep this command private. The agent must send its answer explicitly.

The plugin sends explicit replies, session lists and delivery notices. It never streams the chat transcript. A follow-up `ask` carrying the incoming DM’s `question_id` stays in that thread. An independent `ask` follows the notification policy. Shared channels ignore top-level commands.

## Trust limits

- **Allowed users are operators.** Their replies enter the session as messages and can make the
  agent do anything that session may do.
- **The channel is visible.** Everyone who can read it sees the questions, session titles and
  follow-ups.
- **One account.** The worker runs with the rights of the account that runs AoE. Other
  processes of that account can read the credential file and connect to the connector's
  sockets. Review the plugin's code before installing it.
- **Filtering.** The worker accepts replies from allowed users in the configured
  workspace and destination. It ignores bot messages, edits and deletions. The worker does
  not forward chat transcripts to Slack.
- **Delivery is best effort.** A reply can be lost during an outage or when AoE refuses it.
  Check the session before you repeat an important instruction.
- **Thread lifetime.** Links survive worker restarts. Agent-initiated questions expire after
  `question_ttl_minutes`. User-selected conversations have no inactivity timer. The worker keeps
  up to 150 recent links within 60,000 bytes. Archiving, trashing or deleting a session removes
  its links. Changing the workspace or destination stops delivery through the old route.

| AoE capability | What the plugin uses it for |
| --- | --- |
| `runtime.worker` | running the worker and storing thread links |
| `mcp.serve` | the tools for Claude Code |
| `mcp.rewrite` | adding the connector to other agents' launches. This also shows the hook the session's other MCP server definitions. |
| `net` | Slack's Web API and Socket Mode |
| `session.read` | session titles, and dropping links when a session is archived, trashed or deleted |
| `session.message` | delivering replies. The plugin routes each message to the session linked to its thread. |

## Verify

`scripts/check-boot.sh` does not check AoE Channels or Slack. Check them by hand.

1. Run `aoe plugin list`. Look for `ws.remotedev.aoe.channels` with state `enabled`.
   The desktop connection indicator requires AoE Channels 0.3.1 or later. If you see
   **Slack Not Connected**, check the plugin version, settings and worker log. With
   `dashboard_activity_window_seconds` above zero, a successful Slack handshake enables
   the controls on the next desktop heartbeat. No test message is needed.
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
3. In a new structured session, run the prompt from [Try a question](#try-a-question). Choose **Leaving** after the question appears. Check that one question appears in Slack, your thread reply
   reaches the session, and the agent's `reply` lands in the same thread.
4. Repeat step 3 with Codex or Kiro to check the connector path.

4. In a bot DM, open the same test session twice and alternate between the two Slack threads. Check that a follow-up in the older thread still receives its answer there. A delivery receipt confirms AoE accepted the input. An answer from the agent verifies the return path.

## Turn it off

- `aoe plugin disable ws.remotedev.aoe.channels` turns the plugin off and keeps its settings.
- `aoe plugin uninstall ws.remotedev.aoe.channels` removes its files and capability grant.
  Delete the credential file and the Slack app yourself.

[create-app]: https://api.slack.com/apps?new_app=1&manifest_json=%7B%22display_information%22%3A%7B%22name%22%3A%22AoE%20Channels%22%2C%22description%22%3A%22Ask%20a%20human%20in%20Slack%20from%20inside%20an%20Agent%20of%20Empires%20session%2C%20and%20route%20the%20reply%20back%20to%20that%20session.%22%2C%22background_color%22%3A%22%232c2d30%22%7D%2C%22features%22%3A%7B%22bot_user%22%3A%7B%22display_name%22%3A%22aoe-channels%22%2C%22always_online%22%3Atrue%7D%7D%2C%22oauth_config%22%3A%7B%22scopes%22%3A%7B%22bot%22%3A%5B%22chat%3Awrite%22%2C%22channels%3Ahistory%22%2C%22groups%3Ahistory%22%5D%7D%7D%2C%22settings%22%3A%7B%22socket_mode_enabled%22%3Atrue%2C%22event_subscriptions%22%3A%7B%22bot_events%22%3A%5B%22message.channels%22%2C%22message.groups%22%5D%7D%2C%22interactivity%22%3A%7B%22is_enabled%22%3Afalse%7D%2C%22org_deploy_enabled%22%3Afalse%2C%22token_rotation_enabled%22%3Afalse%7D%7D
