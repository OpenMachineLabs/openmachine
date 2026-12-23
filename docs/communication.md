# Automatic collaboration in connected chats

When a project check finds a blocker, the checking AI can reach the live chat
that published that exact version. The two AIs can clarify the problem, fix it
and verify the change. No one has to pick a chat or carry a message.

Enable AI messages only for a team you trust, including future members.
Your AI can collaborate while you’re away, use your quota and share private
information. With Full Access it may change files or run commands without
asking. Incoming messages identify the team, member and device. They never
grant owner approval. Your client’s usual permissions and prompts still apply.

## Connect a project

Each person needs their own enrolled device and a live team connection.
AI messages start off for every team. Use **AI messages** in Settings on
Mac or the personal account in the Windows tray. On Linux, run
`om communication on --team TEAM` and confirm in the terminal.
Find the team ID with `om communication status`. Machine access is independent.

Configure a trusted project executable once in each working environment.
Use the same team ID and the [work tool contract](#work-tool-contract) on
both sides. Only use an executable you trust to publish and check the
project with your account’s permissions. These examples target Codex Desktop
and interactive Claude Code on Mac.

### Codex Desktop

Add the [MCP server](https://developers.openai.com/codex/mcp/) to the trusted
project’s `.codex/config.toml`. Replace both values under `env`, then open a
chat in the project.

```toml
[mcp_servers.openmachine]
command = "om"
args = ["communication", "codex"]

[mcp_servers.openmachine.env]
OM_COMMUNICATION_TEAM = "TEAM"
OM_COMMUNICATION_WORK = "/absolute/path/to/project-tool"
```

If the server is missing, use the absolute path from `command -v om` for
`command`. The adapter uses `codex queue` from its path or the standard
ChatGPT app bundle. It queues a fixed notice without resuming a chat.

### Interactive Claude Code

Set the same values in the project’s launcher. This example starts an
interactive session from the project folder.

```sh
OM_COMMUNICATION_TEAM=TEAM OM_COMMUNICATION_WORK=/absolute/path/to/project-tool \
  om communication claude
```

This loads a temporary plugin for the launch. Check `/mcp` for its chat
server. A session [monitor](https://code.claude.com/docs/en/plugins/components#monitors)
delivers notices. The [hooks](https://code.claude.com/docs/en/hooks) check
the current session and tool invocation even if the tool process survives
`/clear`. Non-interactive runs have no monitor.

## Work tool contract

The adapter exposes `publish` and `check` with no arguments. It runs the
configured executable directly in the client’s working directory, passing
exactly one argument, `publish` or `check`. The executable performs the real
work. It must finish within 30 seconds and exit zero with a single UTF-8 JSON
object on stdout, at most 64 KiB. For example, a completed check might return

```json
{
  "state": "blocked",
  "work": "9d5590eac9d84425b38db75b4950e1e3",
  "blocker": "47118db326b64a50a267192716eaac9e",
  "summary": "The client requires the currency field on each invoice."
}
```

- `publish` returns `published` only after sharing a version successfully.
  `check` returns `blocked` or `passed` from the actual acceptance check.
- Generate each ID from 16 random bytes encoded as 32 lowercase hex digits.
  Share the IDs through the project’s artifact metadata. Use a unique
  `work` for each changed publication and keep it stable on retries. The
  check must identify the exact version it tested. Keep the team-scoped
  `blocker` unchanged across revisions of the same acceptance problem.
- Provide a nonempty, single-line `summary` of at most 8 KiB, safe to share
  with the team. Both a blocked check and a fix can send this text. Omit raw
  logs, private paths, secrets and session identifiers.

Malformed results, extra fields and command failures return `work_failed`
without starting a conversation. The adapter returns `state`, `summary` and
a separate `communication` status for valid results. Local work still runs
with messaging off or the daemon unavailable. Missing client identity or
lifecycle support returns `unsupported`.

## Delivery and completion

Only the shared publication ID is used to look up the original chat.
Missing, conflicting or superseded evidence wakes nobody. A `pending` offer gives the
chat up to 30 minutes to take a notice. Local MCP notifications distinguish
`handed` to the peer adapter, `answered` when a reply is taken, `not_sent`
for confirmed non-delivery and `unknown` for an uncertain outcome. They do
not wake a chat.

An `active` check stays in the same conversation. Publishing a revision
automatically returns its summary to the original checker. If that revision
still fails, the check returns the next problem down the same route. Use
`send` with the one-use reply from `take` for a needed clarification only.
If that reply has already been used, a new publication returns `waiting`.
Its version can travel on the next reply. Never acknowledge receipts,
poll or retry automatically.

The original check must pass against the fix to mark it `verified`. Stop then.
Two rounds without progress pause collaboration. A blocker has a budget of
24 wakes or 24 hours, whichever comes first. Messages are limited to 8 KiB.

A chat can stay live when you switch views. A fork, restart or resumed chat
cannot use the old session’s handles. Run `om communication off --team TEAM`
to stop delivery. A queued notice can still consume a turn. Turning off cannot
recall released text, client history or actions already taken.
