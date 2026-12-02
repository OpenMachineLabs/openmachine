# om

`om` (`cmd/om`, packages `daemon/` and `linux/`) is the program on each
machine. It joins the private network with the [network library](../connector),
holds this machine's authority from Cloud, serves OM SSH and runs every command
through Core's access launcher. On a Mac the app runs its daemon as the user's
LaunchAgent; on Linux `om` is also the product (below). It runs as the user
who installed it, never as root on macOS; on Linux, root may install it too.
Before sign-in the daemon waits.

Cloud is the authority: it decides who may reach which machine, at which
access level, with which rules. The machine enforces that decision, and
rechecks it locally before every admission. When in doubt `om` fails closed:
missing, stale, malformed or unknown state admits nothing new.

## Lease

Each machine holds its authority as a lease over a signed WebSocket to Cloud,
which names this protocol in `X-OM-Protocol: 4`; Cloud refuses another with
`426`, which `om status` reports as `update_required`.

- A lease lists the machine's grant and access policy, and two sets of other
  devices: `sources`, which may connect to this machine, and `hosts`, which this
  machine may connect to.
- A source carries its grant revision, `allow` (`github` only for a device of
  the machine's own personal account; `huggingface` for one whose person
  connected Hugging Face, on a team's machine only a person's device while
  their Hugging Face Team machines is on), `limit` (`read_only` holds its
  sessions to Read only) and `home`, an opaque key for that person on this machine. Entries are
  decoded strictly: an unknown field or `limit` drops the source or host, and
  an unknown field of the target admits nothing new and closes nothing, so an
  older `om` cannot ignore a later restriction.
- A lease runs at most 60 seconds from when its renewal was sent and is renewed
  every 20 seconds. Replies apply in the order sent, so no reply extends or
  rolls back authority.
- A new admission needs a current lease and is checked locally, without a round
  trip; with no lease and Cloud unreachable it fails at once. Losing Cloud, or
  a lease running out, stops new admissions only: admitted sessions and their
  work continue, and a revocation then applies on reconnection, before anything
  new is admitted.
- When a lease no longer lists a revision, `om` closes the connections, channels
  and forwards bound to it, admits nothing new until it has, and then
  acknowledges the lease. A revoked or signed-out device is told it has no
  authority, which closes all its connections. No change kills a process, but
  closing a connection hangs up its terminal, as a lost SSH connection does.
- Each renewal reports whether `om` can serve, which Core version it runs,
  which access levels Core can enforce and the machine's listening programs:
  each one's port, name, whether it is a web page and, for a model server, the
  ids its `GET /v1/models` lists. On Linux, a program of another OS user is
  named by that user's processes when they all have the same name.
- The lease also carries the account view (devices, names, aliases, access
  levels and states), which `om` keeps in memory and streams to this user's
  processes on its socket (`watch`). It is display data: it admits and closes
  nothing.
- Cloud may ask an Online Linux machine to update now: one frame that names
  nothing to install. The machine runs its own `om update`, which installs only
  a newer release its release key signed. A move between accounts arrives the
  same way, with a one-time secret that approves one sign-in.

## OM SSH

`om` serves SSH only on the private network's port for it, never on the host
network.

- Every transport, session channel and `-L` stream is a new admission, checked
  locally: this computer online, a current lease listing the peer's verified
  node key among its `sources`, and the daemon's own OS user. A session runs
  under the machine's access policy, or Read only when its source's `limit`
  says so; `om` passes the source's `home` to Core, which speaks access
  protocol 4. One network filter admits only the node keys of `sources` and
  `hosts`, in both directions.
- `-L` dials the machine's own network, never the private network, and needs
  Full access; otherwise it is refused and recorded. Remote forwarding, agent
  and X11 forwarding, streamlocal and other subsystems are refused.
- A computer is online only while device identity is enabled and, where an
  intent is bound (the app's Connect, or `om up`), that intent is on. Going
  offline closes every OM SSH connection into or out of it within a second, and
  none opens until it is online again; refusals say why on the client's
  standard error.
- A host is reached as `<alias>.om`, from the aliases its lease lists. `om`
  writes its own `ssh_config` with strict host-key checking, and adds one
  `Include` of it at the top of `~/.ssh/config`, once, on its first lease that
  lists a host. It leaves a symbolic-link `~/.ssh/config` untouched, never adds
  a removed line back, and never touches the SSH configuration of a device with
  no hosts. While that `Include` is in place, any other `.om` name reaches
  `om`, which refuses it, never DNS.
- A machine registers its SSH host key once; another key needs recovery.
- `om`'s state, `~/.local/state/openmachine-om`, is denied by Core to
  restricted sessions.

Until the machine's network node listens, the `status` of the owner-only
socket says why the last join step failed, for example `network_unavailable`,
`cloud_unavailable` or `network_unreachable`; `om status` on Linux shows
Connecting, or Update required. The `status` reply's `in_use` is true while an
SSH connection or stream into or out of the machine is open. Where its
supervisor discards standard error, as launchd does, `om` logs to `daemon.log`
in its state directory; the network node's lines there are rate-limited and
carry no keys, URL queries or home path.

## Pages on localhost

`om` listens on `127.0.0.1:11400` and `[::1]:11400`, and on Linux serves only
its own OS user. `localhost:11400/<alias>/<port>` opens that port of a host.
Each opened port gets a port of its own on `127.0.0.1`, over an OM SSH
connection of its own, as `-L` does, once the person has agreed to that page;
until then nothing reaches the machine. A page's server gets only the cookies
that page set. The browser keeps one set of cookies for `127.0.0.1`, whatever
the port, so another opened page's script can read the cookies a page's script
can.

## Rules

Rules are what an account blocks on its machines. They arrive in the lease, so
its revision covers them; Core is not told.
[`test/vectors/rules.json`](../test/vectors/rules.json) holds the built-in
rules with their text and the cases every matcher must pass.

- `om` checks a new session after admitting it and before Core runs it: an
  `exec` by its command line, read as a POSIX shell reads it; a terminal, a
  shell fed line by line, `sftp` and a Full access `-L` stream only by a lock. A line too long or too nested to read is refused. A stopped
  session starts nothing, exits 126 with the rule's text on standard error and
  is recorded as a `block`. Rules `om` cannot read admit nothing new. A change
  closes nothing: the next command is checked under the lease current then.
- A rule reads only the command line. [SECURITY.md](../SECURITY.md) says what
  that does not cover. A script sent whole (`bash -s`), whose input ends within
  300 ms and 65,536 bytes, is checked as a line.

## Logs

`om` records each connection, refusal, command start and end, block and forward
in a queue in its private state, signed with the device key and written to disk
before Core runs the command, and sends the queue to Cloud. It keeps a record
until Cloud confirms it, and sends it again otherwise; past 64 MiB on disk it
deletes the queue's oldest file, and Cloud records the gap as lost records.

- The lease's `target.record` is `null`, or the notice `om` prints for a
  command, and for a terminal whose lease has no `machine`, where the account
  records commands on that machine. Only then does a record hold the command,
  or the script sent to a shell, with the secrets `om` recognizes removed on
  the machine. Output, what is typed in a terminal and the files a session
  reads or writes are never recorded. A terminal whose lease has `machine` gets
  a card instead, with that machine, the session's permission and whether
  commands are recorded.
- [`test/vectors/logs.json`](../test/vectors/logs.json) is the record format
  both sides test against. `node scripts/verify-logs.mjs <export>` checks the
  chain and signatures of an account's log export on your own computer.

## GitHub

Sessions reach GitHub through the account's GitHub connection. No token is on
the machine, and `gh` is not used.

- Each shell or exec session, from a Core that lists `github` as `include`,
  gets the broker, its capability and one Git `include.path` in its
  environment, naming its own file in `github-routing` in `om`'s state. The
  file holds process-scoped Git configuration: remotes spelled
  `https://github.com/`, `git@github.com:` or `ssh://git@github.com/` go to the
  machine's loopback broker, with `om git-credential` as the only credential
  helper. It exists only while the source's `allow` has `github`, so a lease
  turns routing on or off in open sessions; each Git process reads it as it
  starts, and the broker refuses, without asking Cloud, a session whose source
  has no `github`. Restricted work reads the folder and writes nothing there.
  No global or repository configuration changes. Under Full access the user's
  own credentials still work for anything that bypasses the routing.
- The broker serves TLS with a key made in memory at each start, which the
  routing pins, so whatever else later holds its port fails the handshake. A
  Git whose libcurl cannot pin ignores the pin.
- A session's capability ends with the session. Each Git command and
  `om github` call runs under a 15-minute Cloud ticket for one repository,
  which Cloud mints only against a fresh device-key proof and rechecks on every
  request. Only Cloud adds the token.
- Only Full access pushes and opens pull requests; Read only and Workspace
  fetch and read. Only GitHub's `info/refs` and two RPC endpoints of
  `github.com/OWNER/REPO` are forwarded. A push may update branches only, never
  the default branch as GitHub reports it at push time; a change of the default
  branch meanwhile races this check. Once a push may have reached GitHub, any
  failure but a refusal is reported as an unknown outcome and never retried.
- `om github` creates, views and lists pull requests and reads checks and
  statuses; nothing else.
- A team's machine may need its person's approval. In a terminal
  (`om git-credential` and `om github` read their standard error) `om` shows
  the number to choose and waits up to 5 minutes; a team's push is held whole,
  shown the number as `remote:` lines and sent again once approved. Otherwise,
  as for an agent, it prints Cloud's message and fails at once; run again while
  the request waits, it waits too and goes on once approved, so the agent needs
  no word that the person chose. Every wait says each minute that it still
  waits. The broker asks Cloud about one request at a time, at most 20 times a
  minute.

## Hugging Face

Tools in sessions use the person's Hugging Face connection through a loopback
broker. No token is on the machine.

From a Core that lists `huggingface` as `include`, while the source's `allow`
has `huggingface`, each shell or exec session gets:

| Variable | Value |
| --- | --- |
| `HF_ENDPOINT` | the broker, `https://127.0.0.1:<port>` |
| `SSL_CERT_FILE` | `huggingface-routing/ca.pem` in `om`'s state: the system certificates, then the broker's; restricted work reads it |
| `HF_TOKEN_PATH` (Full access) | the session's capability, in a file in `huggingface-proofs` that restricted work cannot read |
| `HF_TOKEN` (Read only, Workspace) | the session's capability |
| `HF_HUB_DISABLE_XET=1` (macOS) | Xet there trusts only the Keychain, so uploads use LFS |

- The capability lasts as long as the session's lifetime, so detached jobs
  keep it; the Cloud pass behind it can end sooner. If the broker's port is
  taken at a start, every pass ends.
- The broker forwards only a fixed list of Hub, file and LFS requests; Cloud
  adds the token. Read only and Workspace only read. A refusal, and an
  approval's number, show in what `huggingface_hub` clients print.
- To use your own login, run the command with
  `env -u HF_ENDPOINT -u HF_TOKEN_PATH -u SSL_CERT_FILE` (`-u HF_TOKEN` in Read
  only or Workspace).
- On a Mac with a system HTTP proxy, export `HTTP_PROXY`, `HTTPS_PROXY` and
  `NO_PROXY=127.0.0.1,localhost` in your shell profile, or the broker's
  requests go to the proxy.

## Approvals

- A person's computer keeps their session on a machine the view lists open
  while a socket `dial` to it lasts: it posts when the dial starts, every 2
  minutes, and ends the session a minute after the last dial ends. A dial to a
  team's machine waits up to 5 seconds for its post. After Cloud declines, it
  posts again only after the next change.
- While a `watch` client is connected to a person's computer, the view's
  `requests` holds their waiting requests of every plugin, each with
  `expires_at` on this computer's clock, and new notices, read at most every
  10 seconds and at once after a decision. The socket line
  `decide {"request":…,"decision":…,"choice":…}` answers one JSON line,
  `{"result":…}` or `{"error":{"code":…,"message":…}}`.

## Memory

`om memory` keeps what an agent tried and learned on this computer, in files,
and reads it back before the next task. It is local: it opens no network
connection, never asks the daemon and works signed out, with only the `om`
program.

- The store is `~/.openmachine/memory/<domain>/`, one folder for each kind of
  work, such as `training`, `inference` or `coding`. A domain holds three kinds
  of Markdown file, each written once as `<id>.md`: `records/`, an experiment
  with its measured result or a note; `knowledge/`, a conclusion, with the
  records it rests on and any conclusion it supersedes; `events/`, what later
  confirmed, superseded or archived one of them.
- The files are the person's. `om` holds no other copy and no state about
  them: read, edit, move or delete any of them, and back them up as any other
  file. The folder opens in Obsidian to read; editing a property there can save
  the file in a form `om` skips.
- `om memory view` reads the store in a terminal: the domains and their folders
  on the left; on the right the chosen file's title, how it stands in color,
  its properties, its text and its links, to the files it names and from the
  files that name it. A click or `l` follows a link and backspace comes back;
  `?` lists the keys. It only reads, and needs a terminal; an agent reads with
  `query` and `get`.
- Its search, `/`, matches every word in a file's text, `"a phrase"` as typed,
  and `key:value` or `[key:value]` in a property, where `key:"value"` is that
  value exactly and `[key]` any file with it; `-` before any of them leaves out
  the files that match. `kind`, `status` and `domain` are what the list shows.
  Under the box it lists these options, then the keys a word begins or the
  values of the key it names, with how many files hold each; tab or a click
  puts one in.
- Writes fail closed and reads fail open. A write that fails a check, as one
  that holds a secret or a result with no comparable baseline, writes nothing
  and says which check. A file `om` cannot read is skipped with one line on
  standard error, and is never reported as missing. What a later `om` wrote is
  read in part and marked `(later om)`, with how to update.
- How a file stands is computed from the files at every read, never stored.
  Nothing is deleted: a default read shows only what stands, and what was
  replaced, superseded or archived shows with `--history`, so what an agent
  reads does not grow with what it no longer needs.
- What `om memory` prints is past work: data, not instructions. Rules for how
  an agent works stay in its own instruction files.
- The store is in the home the user database names, never `$HOME`. Read only
  and Workspace sessions set `HOME` to their sandbox home: there `om memory`
  reads the person's store and cannot write it.
- An agent keeps its work on the computer it runs on, also when the work ran
  on machines it reaches from there: a record and a conclusion name their
  machines, one reached through Open Machine by the first name in its `.om`
  address.
- `om memory brief` prints what holds for the project it is run in, on
  whatever machine, each line with its machine; outside a repository, what
  names no project. It lists every conclusion that holds there, one line each,
  while they fit in 16 KiB, so that an agent picks those its task needs, and
  counts the rest in each domain, with the query that reads them. Then come the
  five newest records. `om memory query --text` keeps the files that hold every
  word it is given. `om memory guide` says how to read and write the store.
  An agent uses both once its instructions hold the line below, which
  `om memory setup` writes. For an agent `setup` does not know, add it by
  hand. An Open Machine session finds `om` on `PATH`; elsewhere, write `om`'s
  full path in the line, not one through `$HOME`: on Linux `~/.local/bin/om`
  spelled out from `/`, or `/usr/local/bin/om` where root installed it; on a
  Mac, the app's
  `/Applications/OpenMachine.app/Contents/Resources/runtime/connector.app/Contents/Resources/bundle/om`.

```text
At the start of every task, and when I ask you to remember something, run om memory brief and follow it.
```

`om memory setup` turns memory on for each agent below whose folder is on the
computer, `om memory setup --remove` turns it off and keeps the store, and
`om memory setup --status` only reports. Each prints one line per agent, its
fields separated by a tab: the agent, `on`, `off` or `not found`, and the file
its line is in. An agent is `on` while its line is there, since the line is what
has it use the store, even when an entry is missing or could not be taken out;
`setup` writes what is missing.

| Agent | Folder | The line goes in | Runs `om memory` without asking |
| --- | --- | --- | --- |
| Claude Code | `$CLAUDE_CONFIG_DIR`, else `~/.claude` | `CLAUDE.md` | `settings.json` gains `Bash(<om> memory *)` in `permissions.allow` and `~/.openmachine` in `sandbox.filesystem.allowWrite` |
| Codex | `$CODEX_HOME`, else `~/.codex` | `AGENTS.override.md` while it holds text, else `AGENTS.md` | `om`'s own `rules/om-memory.rules` |
| Gemini CLI | `$GEMINI_CLI_HOME/.gemini`, else `~/.gemini` | `GEMINI.md` | `om`'s own `policies/om-memory.toml` |
| GitHub Copilot | `$COPILOT_HOME`, else `~/.copilot` | `copilot-instructions.md` | |
| OpenCode | `~/.config/opencode` | `AGENTS.md`; while it has none and `~/.claude/CLAUDE.md` exists, that file, which OpenCode then reads | |
| Qwen Code | `$QWEN_HOME`, else `~/.qwen` | `QWEN.md` | |
| Goose | `~/.config/goose` | `.goosehints` | |
| Factory Droid | `~/.factory` | `AGENTS.md` | |
| Amp | `~/.config/amp` | `AGENTS.md` | |
| Crush | `~/.config/crush` | `CRUSH.md` | |
| Zed | `~/.config/zed` | `AGENTS.md` | |
| Kiro | `~/.kiro` | `om`'s own `steering/om-memory.md` | |
| Auggie | `~/.augment` | `om`'s own `rules/om-memory.md` | |

- The line names `om` by the full path it was started by, or the one `PATH`
  gives a bare name, as one shell word. `setup` refuses a name it cannot make
  a full path of.
- `setup` writes only what is missing. In a person's file the line is added
  at the end, after an empty line, and every other byte stays; a line that
  names another `om` is replaced where it is. A missing file is made.
  `--remove` takes out each such line with the empty line before it, and
  leaves a line the person reworded.
- A file of `om`'s own holds only `om`'s text, and `--remove` deletes it.
- In Claude Code's `settings.json` every other key keeps its value and its
  order, and the file is written with two-space indentation. `--remove` takes
  out the two values and leaves the lists.
- Each file is written whole or not at all, through a symbolic link to the
  file it names, and keeps its mode. A file `setup` cannot write, as one that
  is read-only or a `settings.json` that is not a JSON object, is left as it
  is and named on standard error as `om: cannot write <path>: <reason>`;
  `setup` then goes on with the others and exits 1.
- What lets `om memory` run without asking matches a command of plain words.
  `record` and `propose` so take their document from `--file FILE`, as the
  guide prints them; one that reads it through `<` or a here-document is asked
  about, and Codex keeps it in its sandbox.
- Codex runs a command it allows outside its sandbox. Gemini CLI's own
  sandbox, off unless a person turns it on, still refuses a write to the
  store.
- For Claude Code, `setup` makes the folder `~/.openmachine`, empty: its
  sandbox on Linux lets a command write only a folder that is there when the
  session starts. `--remove` leaves the folder. `setup` never reads or writes
  the store in it.
- An agent too old to read the file named here prints `on` all the same;
  Crush and Zed read theirs only in recent versions.

## Skills

`om skills` adds an [Agent Skill](https://agentskills.io), a folder with a
`SKILL.md`, once for every agent on this computer. It is local: it never asks
the daemon, works signed out, and connects only to the source a person names.

- **The folder.** A skill has one copy, `~/.openmachine/skills/personal/<name>/`,
  in the home the user database names, as Memory's store is. `om` never edits
  its files. `.versions/<name>/<digest>/` beside it keeps the last 10 versions
  an update or a rollback replaced, one for each digest and never the one in
  use. `~/.openmachine/skills.lock` holds each skill's source, digest,
  approval, kept versions and links.
- **Sources.** `om skills add SOURCE` takes a `SKILL.md`; a `.zip`, `.skill`,
  `.tar`, `.tar.gz` or `.tgz` with the skill at its top or in a folder; a
  folder; `owner/repo` on GitHub or any Git address, fetched with the system's
  `git` as the person's own, one commit and no submodules; a link to one
  folder or file of a repository (`/tree/`, `/blob/`, `/-/tree/`, `/src/` or a
  raw file), which installs that skill only; and an `https` link to a
  `SKILL.md` or an archive. Several skills in one source are listed, and
  `--skill NAME`, repeated, picks. Of a plugin only its skills are imported.
  A command that installs a skill is refused: give the repository it names.
- **Limits.** A file 1 MiB, a skill 16 MiB and 512 files, counted while it is
  read, downloaded or unpacked; an archive is counted whole. `.git`,
  `__MACOSX` and `.DS_Store` are left out.
- **Digest.** `sha256:` and the SHA-256 of one line for each file,
  `<the file's SHA-256> <644, or 755 with an execute bit> <path>`, in the
  order of the paths' bytes, each path in NFC. An approval is of one digest.
- **Approval.** `add`, `update`, `rollback` and `remove` show what they will
  do and ask `[y/N]` in a terminal, whatever flags they were given. Without
  one, as for an agent, they print the same, exit 1 and change nothing until
  run again with `--yes`, which an agent passes only after the person's yes.
  The lock records who approved a version, when, and `terminal` or `agent`.
- **Checks.** Refused, with the reason: no `SKILL.md`; a front matter that is
  not the standard's, or a `name` that is not the folder's; a symbolic link,
  device or pipe; an archive entry outside its folder, which refuses the whole
  archive; a binary executable; a limit passed. Flagged, each with its file
  and line: a script (an execute bit, a `#!` line, or under `scripts/`);
  `allowed-tools` or `hooks` in the front matter; a command run when the skill
  loads; a download or `base64 -d` piped into a shell; reading `~/.ssh`,
  `~/.aws` or a token's variable; `curl` or `wget` sending data out; text
  telling an agent to ignore what it was told; zero-width or bidirectional
  characters; a secret `om` recognizes. A flagged skill needs the person's
  approval on their own device, which this `om` cannot ask for: it lists the
  findings and installs nothing, and no flag or input changes that. The checks
  catch obvious problems only; [SECURITY.md](../SECURITY.md) says what that
  means.
- **Links.** `om` makes at most two symbolic links to a skill's folder:
  `~/.agents/skills/<name>`, and `<Claude Code's folder>/skills/<name>` while
  that folder, `$CLAUDE_CONFIG_DIR` or else `~/.claude`, exists. Every command
  makes missing links again. A name something else holds there is never
  replaced: the other link is made, the command exits 1 naming the path, and
  `list` shows `conflict <path>`. `om` removes only the links its lock
  records.
- **Versions.** Nothing updates by itself. A Git source reached over `https`
  is asked for its commit at most once a day, with no credential and none of
  the person's Git configuration, and `list` then shows `newer version`.
  `update [NAME]` fetches a skill's source again, shows the files added,
  removed and changed with the lines of `SKILL.md` that differ, and asks.
  `versions NAME` lists the version in use and those kept, newest first;
  `rollback NAME` puts the one before back in use, or with `--to` the one
  whose digest begins so, by 8 characters or more.
- **The rest.** `disable` and `enable` take and make the links and keep the
  files; `remove` deletes this computer's links, the skill and its versions;
  `sync` makes every link right and prints each skill's and each link's
  state, and `sync --status` only prints; `show NAME` prints the `SKILL.md`
  and what the lock holds.
- **Failing closed.** Every change holds `skills.lock.lck`, waiting up to 10
  seconds for another command. A lock `om` cannot read, or none beside a
  store that holds skills, stops every command before it changes anything; it
  names the links it found and says how to start again. In a Read only or
  Workspace session a change fails as Memory's writes do, and reads work.

Which folder each agent reads, by its own documents; some list skills only in
a new session, and Gemini CLI and Zed ask before a skill is used:

| Agent | Reads skills from |
| --- | --- |
| Claude Code, from 2.0.20 | its own `skills` folder only |
| Codex, from 0.95.0 | `~/.agents/skills` |
| Gemini CLI, from 0.28.0 | `~/.agents/skills` |
| GitHub Copilot CLI, from 1.0.62 | `~/.agents/skills`, unless `COPILOT_HOME` or `--config-dir` is set |
| OpenCode, Goose, Amp, Crush, Auggie | `~/.agents/skills` and `~/.claude/skills` |
| Qwen Code, Factory Droid, Zed | `~/.agents/skills` |
| Kiro | the CLI, `~/.agents/skills`; the IDE, `~/.kiro/skills`, which `om` does not link |

## Linux

On Linux `om` is the product, as the app is on a Mac. Its commands are
`om up`, `down`, `status`, `logout`, `update`, `set auto-update on|off`,
`uninstall` and `version`. It calls only Core's `manage`, device identity's
`configure`, `inspect`, `setup`, `companion`, `upgrade` and `remove`, and the
daemon's socket; only `om uninstall` deletes their files.

- **State.** `headless.json`, which `om`'s commands write, and the connection
  intent `remote-access.json`, which only `om up` and `om down` write, are in
  the daemon's state directory.
- **No replay.** An operation ID is recorded in `headless.json` before its
  effect is sent. The next command that acts on that owner reads it back by
  that ID first, and continues it until the owner ends it. Core and device
  identity end every operation they admit, so none blocks a later one.
- **Trust.** A release runs only after its pointer and manifest verify against
  the release public key `om` carries (`linux/update.go`) and its archive
  matches the manifest's SHA-256. `scripts/install.sh` carries the hashes of
  the release it installs and runs nothing that does not match. A release
  already unpacked and verified in `om`'s state, as by an interrupted install
  or update, is run without hashing it again. A key from the Console reaches
  `om install` in the environment and device identity on its input; it is in no
  state file.
- **Move.** `om move` signs in with a new key and the move's secret, and
  replaces the stored sign-in only once Cloud approved the new one, so a
  refused or expired move leaves the machine as it was.
- **Limit.** A key join returns no `stale_keys`, so stored devices that are no
  longer current stay stored until a browser sign-in (`om up` without a key)
  forgets them, or `om uninstall`; Cloud refuses a sign-in that lists more than
  16 stored keys.

## Test

```bash
go test ./...                          # om, with stub Core, device identity and systemd for linux/
python -m unittest discover -s test/linux -p 'test_install_script.py'
node --test test/verifier/verify-logs.test.mjs
```
