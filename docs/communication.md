# AI messages in connected chats

Use this only with a team you trust, including future members. A teammate’s AI
can wake your chat while you’re away. Your AI might spend quota, share private
information or, under Full Access, run commands or change files. Incoming
messages identify the team, member and device. They never grant owner approval.
Your client’s usual permissions and prompts still apply.

## Connect a chat

Each person needs their own enrolled device, a live team connection and AI
messages enabled for that team. The setting starts off. Check the team ID with
`om communication status`. On Linux, run `om communication on --team TEAM`
and confirm at the terminal. Machine access is independent.

These setup examples target Codex Desktop and interactive Claude Code on Mac.
The setting alone does not connect a chat. An integration missing live session
or tool-call identity returns `unsupported`.

### Codex Desktop

Add this [project-scoped MCP server](https://developers.openai.com/codex/mcp/)
to the trusted project’s `.codex/config.toml` and open a chat in that project.

```toml
[mcp_servers.openmachine]
command = "om"
args = ["communication", "codex"]
```

If the server is missing, use the absolute path from `command -v om` for
`command`. The adapter needs a `codex` CLI with `queue` on its path or in the
standard ChatGPT app bundle. It queues a fixed notice without resuming a chat.

### Interactive Claude Code

Start the chat from the project folder with `om communication claude`. This
loads a temporary plugin for that launch only. Check `/mcp` for its chat
server. Starting plain `claude` leaves the plugin out. A session
[monitor](https://code.claude.com/docs/en/plugins/components#monitors)
delivers notices. The [hooks](https://code.claude.com/docs/en/hooks) check
the current session and tool invocation, even if the tool process survives
`/clear`. Non-interactive runs have no monitor.

## Ask about an acceptance report

1. Ask the authoring chat to use `export_report` with the team ID, title
   and outcome. Attach the returned `report` object alongside the report in
   the same private channel. It contains a fresh work ID and, when available,
   a temporary contact. For public use, set `public` to `true` on a fresh
   export. Public, unsupported and disabled exports omit the contact.
2. Give the other chat that attachment and a question. Its `send` tool takes
   the whole `report` and the question as `text`. An optional `member` or
   `team` checks the destination. A name alone cannot select a chat.
   Reading the attachment sends nothing. The contact grants no access and
   does not verify the report’s contents.
3. Only the original live chat can use `take` with the notice’s one-use
   `wake`. A reply uses `send` with the returned `reply` and new `text`.
   Each conversation allows up to six messages of 8 KiB each.

`pending` means the peer accepted the offer. A busy chat has up to 30 minutes
to take it. Local MCP notifications report `handed` once the peer adapter
receives it, `answered` when the reply is taken, `not_sent` for confirmed
non-delivery or `unknown` for an uncertain outcome. None proves a person
read or approved the message. Do not retry automatically.

Contacts last at most 24 hours. A chat can remain live when you switch views.
A fork, restart or resumed chat cannot use the old session’s handles.
To stop delivery, run `om communication off --team TEAM`. A queued notice
can still consume a turn. Turning off cannot recall text already released,
client history or actions already taken.
