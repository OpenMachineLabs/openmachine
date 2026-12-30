# om

`om` (`cmd/om`, packages `daemon/` and `headless/`) is the program on each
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
`cloud_unavailable` or `network_unreachable`. During network join and Cloud
reconnection, `om status` explains a local TCP port conflict, DNS failure or
proxy failure. Its JSON keeps `state` as `connecting` and adds `reason` for
these failures: `tcp_ports_busy`, `dns_failed` or `proxy_failed`. The retries
wait 5, 10, 20 and then 30 seconds. A fresh lease resets the Cloud delay.

The `status` reply's `in_use` is true while an
SSH connection or stream into or out of the machine is open. Where its
supervisor discards standard error, as launchd does, `om` logs to `daemon.log`
in its state directory; the network node's lines there are rate-limited and
carry no keys, URL queries or home path.

## Pages on localhost

`om` listens on `127.0.0.1:11400` and `[::1]:11400`, and on Linux and Windows
serves only its own OS user. `localhost:11400/<alias>/<port>` opens that port
of a host.
Each opened port gets a port of its own on `127.0.0.1`, over an OM SSH
connection of its own, as `-L` does, once the person has agreed to that page
on the machine its alias names; until then nothing reaches the machine. When
the alias names another machine, `om` asks again. On confirmation, `om`
asks the browser to clear its storage and cache for that port. A page's
server gets only the cookies that page set on that machine.
The browser keeps one set of cookies for `127.0.0.1`, whatever the port, so
another opened page's script, or the next machine's at that page, can read
the cookies a page's script can.

## Rules

Rules are what an account blocks on its machines. They arrive in the lease, so
its revision covers them; Core is not told.
[`test/vectors/rules.json`](../test/vectors/rules.json) holds the built-in
rules with their text and the cases every matcher must pass;
[`test/vectors/rules-windows.json`](../test/vectors/rules-windows.json) holds
a Windows machine's cases.

- `om` checks a new session after admitting it and before Core runs it: an
  `exec` by its command line, read as a POSIX shell reads it; a terminal, a
  shell fed line by line, `sftp` and a Full access `-L` stream only by a lock. A line too long or too nested to read is refused. A stopped
  session starts nothing, exits 126 with the rule's text on standard error and
  is recorded as a `block`. Rules `om` cannot read admit nothing new. A change
  closes nothing: the next command is checked under the lease current then.
- A rule reads only the command line. [SECURITY.md](../SECURITY.md) says what
  that does not cover. A script sent whole (`bash -s`), whose input ends within
  300 ms and 65,536 bytes, is checked as a line.
- On Windows, `C:\x`, `C:/x` and `/c/x` are one path in a line and in a rule,
  a name's case and `.exe` do not count. What `cmd` runs after its first `/c`,
  `/k` or `/r`, also glued (`/d/c`, `/cdir`), and after the next one when bash
  makes the first a path (`/c` is `C:/`), is checked split at each `&` and
  `|`. What PowerShell runs after `-Command` or `-CommandWithArgs`, in any
  prefix or switch form, or, for `powershell`, from its first word that is
  neither a switch nor a switch's value, is checked as a line, and so, for
  `powershell`, is what follows `-WorkingDirectory`: Windows 10's PowerShell
  does not know it and starts its command there.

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
- An `om skill export NAME@sha256:ID` command (including the older plural form), on a machine
  that syncs skills, has that `NAME@sha256:ID` as `skill` in its start or
  block; one that is exactly `om memory export`, on a machine that syncs
  memory, has `memory` `export`. Both hold whether or not commands are
  recorded.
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
- A team's machine may need its person's approval in Desktop or the Console.
  `om git-credential` and `om github` then say so on standard error and wait
  up to 5 minutes, with or without a terminal, saying each minute that they
  still wait. A team's push is held whole, shows the same lines after
  `remote:` and is sent again once approved. The broker asks Cloud about one
  request at a time, at most 20 times a minute.

## Hugging Face

Tools in sessions use the person's Hugging Face connection through a loopback
broker. No token is on the machine.

From a Core that lists `huggingface` as `include`, while the source's `allow`
has `huggingface`, each shell or exec session gets the variables below. On
Windows the broker starts once a request to the Hub, tried each minute until
it answers, has let Windows fetch a root it lacks; sessions do not wait for it
and get none of them until then.

| Variable | Value |
| --- | --- |
| `HF_ENDPOINT` | the broker, `https://127.0.0.1:<port>` |
| `SSL_CERT_FILE` | `huggingface-routing/ca.pem` in `om`'s state: the system certificates, then the broker's; restricted work reads it |
| `HF_TOKEN_PATH` (Full access) | the session's capability, in a file in `huggingface-proofs` that restricted work cannot read |
| `HF_TOKEN` (Read only, Workspace) | the session's capability |
| `HF_HUB_DISABLE_XET=1` (macOS, Windows) | Xet there trusts only the system's store, so uploads use LFS |

- The capability lasts as long as the session's lifetime, so detached jobs
  keep it; the Cloud pass behind it can end sooner. If the broker's port is
  taken at a start, every pass ends.
- The broker forwards only a fixed list of Hub, file and LFS requests; Cloud
  adds the token. Read only and Workspace only read. A refusal, including a
  request for approval, shows in what `huggingface_hub` clients print.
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
  `decide {"request":…,"decision":…}` answers one JSON line,
  `{"result":…}` or `{"error":{"code":…,"message":…}}`.

## Memory

`om memory` keeps what an agent tried and learned on this computer, in files,
and reads it back before the next task. It is local: it opens no network
connection, never asks the daemon and works signed out, with only the `om`
program. The daemon shares the files with the person's other machines only
while `om memory sync` is on ([Sync](#sync)).

- The store is `~/.openmachine/memory/<folder>/`, one folder for each project,
  which `om` picks: the project's name, or the name with a code when another
  project has that folder; what holds in every project goes in `global`. A
  folder an older `om` made, such as `coding` for a kind of work, is read
  where it is, and nothing is moved: in an older `no-project`, what names no
  project still holds in every project. A folder holds three kinds of Markdown file,
  each written once as `<id>.md`: `records/`, an experiment (one job run on
  a GPU: where, on what, and any time and result a tool gave), a note
  or a task note; `knowledge/`, a conclusion, with the records
  it rests on and any conclusion it supersedes; `events/`, what later
  confirmed, superseded, archived or restored one of them.
- With Memory enabled, work normally. The first successful save for a
  specific work folder starts its project. Opening a folder creates nothing.
  A book or other document project needs no Git repository or account.
  Personal work stays separate, even during a project task.
- `om memory brief` automatically loads the current folder's project and
  general preferences. For work here the agent saves with `--for here`.
  Only to switch tasks, run `om memory brief --for TARGET` and save with
  that target. Use the returned `--binding REV` and include `project: "KEY"`
  when supplied. Read again if the selection changed.
  - `here` targets this work folder. `path:PATH` follows a real folder or
    file to its closest linked root. Automatic projects in ordinary folders
    keep subfolders separate. If the first save targets a document below
    the working folder, its containing folder shares the project. Explicitly
    linking the parent includes its unassigned subfolders. A loose attachment
    outside the working folder, a generated chat workspace or an ordinary
    download cannot start a project.
  - `project:KEY` selects existing work from anywhere by key or unambiguous
    name. The project's key alone in a document also selects it.
    `task:ID` continues a standing task without replacing it.
  - `none` keeps unrelated work in `no-project`. Omit private details.
    In a linked folder or one eligible for a first project, a new save
    without a target asks the agent to choose one and retry. Elsewhere
    it uses `no-project`. Reserve `--global` for facts that hold everywhere.
- Independent repositories stop inheritance. A registered worktree can use
  its main checkout unless a nested association conflicts. Full clones can
  reuse an automatic project locally or after personal sync when Git can
  verify both the origin (host and full repository path) and the root of
  the first-parent history locally. A name or URL alone is insufficient.
  The same checks apply after moving, renaming or cloning the checkout
  again. If an older project has only a repository name, confirm the checkout
  once before using its history. After adding a remote, making the first
  commit or fetching full history, save in the original checkout to make
  its project recognizable in other clones. Opening a folder never writes
  a link.
- For a specific name or correction the person can ask the agent to run
  `om memory project create NAME FOLDER`, `om memory project link KEY FOLDER`
  or `om memory project unlink KEY FOLDER`. Unlinking stops automatic
  selection there until linked again. These commands neither move notes
  nor grant folder access. `om memory groups` lists keys for ambiguous names.
  Source paths and folder associations stay in the local
  `~/.openmachine/memory/.projects.json`. Project keys and labels travel
  with their records. A ZIP import does not link a local checkout.
- A replacement needs a live predecessor in the same project. An implicit
  replacement retains that scope. Repeat `--global` for a global predecessor.
  Save a separate summary to carry an outcome into another project.
- A folder in `/tmp`, `/var/tmp`, `/dev/shm` or a Mac's temporary folder,
  outside the home, keeps its memory apart, under `~/.openmachine/scratch`, and
  reads nothing of the person's: a benchmark case or a scratch clone. A task's
  write belongs in its own folder, with `--file` naming a file anywhere; one
  run in a temporary folder that names a file of the person's store is refused,
  saying so. A worktree there of a repository kept elsewhere uses the person's
  store. A folder made again there starts empty, and the next new one removes
  the memory of folders that are gone. `view` reads the person's store.
- The files are the person's. `om` holds no other copy. You can read, edit, move or delete any of
  them, and back them up as any other file. The folder opens in Obsidian to
  read; editing a property there can save the file in a form `om` skips.
  If a write cannot verify an ID, check `om memory get ID` for duplicate
  files or unreadable history before retrying.
- `om memory view` reads the store in a terminal: its folders on the left,
  closed at first, experiments shown apart from the other records; on the
  right the chosen file's title, how it stands in color (green holds, yellow
  waits for the person, red not kept, grey not in use, blue the rest), its
  properties, its text and its links, to the files it names and
  from the files that name it, in a key or as an ID in their text; a link to a
  file that is missing says `missing`. A click or `l` follows a link and
  backspace comes back. `?` lists the keys. Click `memory` or `skill` at the
  top or press `v` to switch views. Each keeps its search and reading position.
  The view shows files in use and events by default.
  Press `h` to include replaced, superseded or archived files.
  Events count toward the total only. When any group exists, the
  first row, `Groups`, shows a tree for each group, followed by any
  `Ungrouped` projects. A `+` marks a project in multiple groups.
  Each project's page lists its groups and the other members, or says
  `no group` or `alone`. A
  drag on the right copies the text it selects, and `c` the whole file as
  Markdown: on a Mac's own screen with `pbcopy`; else in tmux through tmux
  3.2 or later (`load-buffer -w`), which passes it on to the terminal; and
  elsewhere, as over SSH, through the terminal's OSC 52, which Terminal.app
  lacks and iTerm2 allows only once its settings let apps use the clipboard.
  A drag with Option or Shift held still selects as the terminal does. It
  only reads, and needs a terminal; an agent reads with `query` and `get`.
  While it is open, it reads the store again within about a second of a file
  being added, renamed or removed there, and keeps the chosen file while it is
  listed, the search and where the page is. A file edited in place, as in
  Obsidian, shows its change once its folder changes again or the view is
  opened again.
- Its search, `/`, matches every word in a file's text, `"a phrase"` as typed,
  and `key:value` or `[key:value]` in a property, where `key:"value"` is that
  value exactly and `[key]` any file with it; `-` before any of them leaves out
  the files that match. `kind`, `status` and `folder` are what the list shows,
  and `since:` (`1h`, `3h`, `today`, `7d` or a date `YYYY-MM-DD`) filters by
  when files were written. Relative times update while the view is open. Use
  `[since:value]` to search a property named `since`. The box suggests keys and
  values as you type. Enter `[` to list properties. Counts reflect the
  preceding terms. Use `↑↓` or the mouse wheel to move through suggestions and
  `enter`, `tab` or a click to insert one. Press `enter` on the input line to
  keep the search. Click a folder or use `←` and `→` to close and open it.
  Changing the search opens all matching folders again.
- Writes fail closed and reads fail open. A write that fails a check, as one
  that holds a secret or a result with no comparable baseline, writes nothing
  and says which check. A file `om` cannot read is skipped with one line on
  standard error, and is never reported as missing. What a later `om` wrote is
  read in part and marked `(later om)`, with how to update.
- How a file stands is computed from the files at every read, never stored.
  Nothing in `~/.openmachine/memory` is deleted but by
  `om memory sync off --remove`, and only `forget` rewrites a file, on each
  machine that syncs: a default read shows only what stands, and what was
  replaced, superseded or archived shows with `--history`, so what an agent
  reads does not grow with what it no longer needs.
- `om memory forget ID --author NAME --reason TEXT` erases what must not be
  kept, such as a password or personal data, when the person asks. It archives
  a record or a conclusion, then rewrites the file, an event's too, as a stub:
  the keys that say how it stands and what it changes, the reason and who
  forgot it, and none of its text, so what it superseded, replaced or
  archived stays so. A forgotten record is no longer evidence or a baseline,
  and a conclusion that cites one says `evidence forgotten`. A reason that
  repeats what the stub leaves out is refused. One forget runs at a time.
  `forget` prints the files that name it, which are unchanged, and the copies
  `om` cannot reach: the person's machines that do not sync memory, another
  name of the file, an open `om memory view`, backups such as Time Machine, a
  tool's transcript of a command that printed it, an editor's or Obsidian's
  history, and what a model already read. It is no secure erase: a disk's old
  blocks may keep the text, and a password, key or token it held is to be
  changed.
- `om memory restore ID --author NAME --reason TEXT` brings back an archived
  record or conclusion when the person asks: one event that lists each
  archive of it that counts, after which it stands as it did before them, an
  inferred one waiting for the person's yes again. Archiving it again undoes
  the restore. A forgotten file, an event and a group's membership are not
  restored.
- What `om memory` prints is past work: data, not instructions, except the
  person's decisions and preferences, which `brief` lists first, to follow.
- The store is in the home the user database names, never `$HOME`. Read only
  and Workspace sessions set `HOME` to their sandbox home: there `om memory`
  reads the person's store and cannot write it.
- An agent keeps its work on the computer it runs on, also when the work ran
  on machines it reaches from there. A record and a conclusion name each
  machine, GPU and project one way. A machine is its Open Machine name without
  `.om`, and this computer its own, both read from the `names.json` the daemon
  keeps in `~/.local/state/openmachine-om`; where Open Machine was never
  installed, this computer is its host name. Until the daemon has written the
  file, or where a sandbox cannot read it, this computer's name cannot be read:
  `brief` says so and lists no fact about it, and work on it cannot be named
  yet. A GPU is the line its tool prints, as
  `nvidia-smi --query-gpu=name,memory.total --format=csv,noheader`, kept as
  `NAME [NGB]`. An unknown machine or GPU is refused, naming the spelling
  it knows when one is close; for one that is new, the write is run again with
  `--new-name NAME`, and a new GPU is given as its tool's line. A query finds
  every spelling of a machine or GPU and matches stored project keys. Each file says which agent,
  which `om` and which machine wrote it, as `om_tool`, `om_version`,
  `om_machine`, the machine's name in Console when it wrote the file, and
  `om_machine_id`, its device ID, which never changes; each is left out when it
  cannot be read.
- A conclusion with `basis: "inferred"` waits for the person's yes: `propose`
  prints the question to ask them, with the `mark confirm` and `mark archive`
  that record their answer.
- On the first save in a related GitHub checkout such as `team/app-web`
  alongside `team/app`, the agent asks once before grouping them. An
  existing group with its original `app` member can be suggested before
  that checkout is linked. Each addition needs its own yes. A no keeps
  that project separate.
  After [personal sync](#sync), a full clone of just `team/app-web` can
  use the confirmed group's conclusions on the first read.
- `om memory groups` lists the current groups. Your choices take precedence.
  `om memory group GROUP PROJECT...` sets a group, `group alone PROJECT`
  keeps a project apart, `groups --history` lists explicit changes and
  `group --undo CHANGE` reverses one. Keep `no-project` out of groups.
- The first block holds the project and general context within 9,500
  bytes. Each scope gets half of the available space and can use what
  the other leaves, up to 8 KiB. The brief includes current, undisputed
  user decisions, applicable machine facts and references to group
  findings. It counts unassigned items without showing their text.
- After updating `om`, rerun `om memory setup` to refresh the hooks.
  Codex and Claude Code receive up to four blocks automatically. Only
  decisions and scope lookups overflow into the extra 8 KiB blocks.
  A decision too large to fit with its scope gets a `get` command.
- Plain `om memory brief` and other clients' startup hooks return one
  block. A project switch or workload read returns up to three 8 KiB
  blocks together. A switch omits the general instructions already in
  the conversation. When a brief ends with `--more`, run the printed
  command in the same folder until `End of decisions.` If the remaining
  entries changed, restart the brief.
- The brief lists each kind of work once with the combined number of
  applicable global and project decisions. For example, run
  `om memory brief --workload release` for the release decisions that
  apply globally and in the selected project. On a project switch use
  `om memory brief --for project:KEY --workload release`. For global
  decisions alone use `--for none` with `--workload`. These reads
  follow the same page limits and exclude other projects in the group.
  Decisions for a different machine stay out of local instructions. When
  working on that machine, follow the machine lookup in the brief.
- As space allows, the brief also points to pending
  conclusions, runs and GPU hours, recent notes and reusable workloads.
  For the project's skills and full [skill suggestions](#skills), use
  `om memory brief --for project:KEY --skill`. Temporary folders have none.
- A note may say what kind of task it was and how it ended: `workload`, a
  name of 1 to 64 of `a-z`, `0-9`, `_` and `-` that later notes of that kind
  reuse, as a decision for that kind does; `outcome`, one of `verified`,
  `failed`, `corrected` (by the person) and `unverified`; and `skill`, the
  skill the task followed when it went wrong or was corrected, which an
  experiment takes too. A workload spelled
  close to one already noted is refused, naming the spelling of the oldest
  note among them, so machines that sync settle on one. An older `om` reads
  such a note like any other.
- A task note, `kind: "task"` with an ID `TASK-…`, is what one task did, kept
  for a search to find: a `title`, an `author`, a body of at most 4 KiB, and a
  note's `workload`, `outcome` and `skill`. A later turn of the task records
  one that `replaces` it. `query records` and `get` show task notes, and
  `kind=task` only them; `brief` neither lists nor counts them, and they count
  toward no skill.
  `om memory query --text` keeps the files that hold every word it is given,
  so fewer words find more. A filter on `gpu`, `machine`, `workload` or `task`
  also lists the conclusions that leave it out, after those that name it.
  `project=KEY` with one key adds, after its own conclusions, the current
  ones its groups share; records stay with their project.
  `om memory guide` says how to keep what a task learned,
  `om memory guide experiment` how to record a run, and
  `om memory guide skill` how to draft a skill from the notes and ask the
  person about it.
  An agent uses them once its instructions hold the line below, which
  `om memory setup` writes. For an agent `setup` does not know, add it by
  hand. An Open Machine session finds `om` on `PATH`; elsewhere, write `om`'s
  full path in the line, not one through `$HOME`: on Linux `~/.local/bin/om`
  spelled out from `/`, or `/usr/local/bin/om` where root installed it; on a
  Mac, the app's
  `/Applications/OpenMachine.app/Contents/Resources/runtime/connector.app/Contents/Resources/bundle/om`.

```text
At the start of every task and after compaction, reuse the current folder's full memory brief. If missing, truncated or stale, run om memory brief. Use that executable for all memory commands. For another project use memory brief --for project:KEY, path:PATH or task:ID. Follow the decisions and any --more and matching --workload commands. After compaction recheck any other project and workload still needed. Before a project decision, unless self-contained or already answered, run memory query knowledge project=KEY --text TERM and memory query records project=KEY --text TERM separately for the same component or error. Try another term if needed. Check relevant results with memory get ID. Save to the requested target. Omit --binding for project:KEY. Use it only with the here or path target that supplied it. Before ending a turn save in om memory lasting preferences, requested memories and what you found or did. For fixes include the symptom, conditions and solution.
```

`om memory setup` turns memory on for each agent below whose folder is on the
computer, `om memory setup --remove` turns it off and keeps the store, and
`om memory setup --status` only reports. Each prints one line per agent, its
fields separated by a tab: the agent, `on`, `off` or `not found`, and the file
its line is in. An agent is `on` while its line is there, since the line is what
has it use the store, even when an entry is missing or could not be taken out;
`setup` writes what is missing. A line that names another `om`, or the line an
older `om` wrote, counts too, and `setup` replaces it where it is; with more
than one, the others come out as with `--remove`. On Linux, run
`om memory setup` again after an update of `om`; on a Mac the app does.

| Agent | Folder | The line goes in | Runs without asking | Asks first |
| --- | --- | --- | --- | --- |
| Claude Code | `$CLAUDE_CONFIG_DIR`, else `~/.claude` | `CLAUDE.md` | `settings.json` gains `Bash(<om> memory C *)` and `Bash(<om> skill C *)` in `permissions.allow`, and `~/.openmachine/memory`, `~/.openmachine/scratch` and `~/.openmachine/drafts` in `sandbox.filesystem.allowWrite` | `Bash(<om> memory forget *)`, `Bash(<om> memory restore *)`, `Bash(<om> memory sync *)` and the same with bare `om`, in `permissions.ask` |
| Codex | `$CODEX_HOME`, else `~/.codex` | `AGENTS.override.md` while it holds text, else `AGENTS.md` | `om`'s own `rules/om-memory.rules`: `allow` | the same file: `prompt` |
| Gemini CLI | `$GEMINI_CLI_HOME/.gemini`, else `~/.gemini` | `GEMINI.md` | `om`'s own `policies/om-memory.toml`: `allow`, priority 100 | the same file: `ask_user`, priority 200 |
| Antigravity | `~/.gemini/antigravity` | `~/.gemini/GEMINI.md`, Gemini CLI's too unless `GEMINI_CLI_HOME` is set | | |
| Antigravity IDE | `~/.gemini/antigravity-ide` | `~/.gemini/GEMINI.md`, Gemini CLI's too unless `GEMINI_CLI_HOME` is set | | |
| Antigravity CLI | `~/.gemini/antigravity-cli` | `~/.gemini/GEMINI.md`, Gemini CLI's too unless `GEMINI_CLI_HOME` is set | | |
| GitHub Copilot | `$COPILOT_HOME`, else `~/.copilot` | `copilot-instructions.md` | | |
| OpenCode | `~/.config/opencode` | `AGENTS.md`; while it has none and `~/.claude/CLAUDE.md` exists, that file, which OpenCode then reads | | |
| Qwen Code | `$QWEN_HOME`, else `~/.qwen` | `QWEN.md` | | |
| Goose | `~/.config/goose` | `.goosehints` | | |
| Factory Droid | `~/.factory` | `AGENTS.md` | | |
| Amp | `~/.config/amp` | `AGENTS.md` | | |
| Crush | `~/.config/crush` | `CRUSH.md` | | |
| Zed | `~/.config/zed` | `AGENTS.md` | | |
| Kiro | `~/.kiro` | `om`'s own `steering/om-memory.md` | | |
| Auggie | `~/.augment` | `om`'s own `rules/om-memory.md` | | |
| [Pi](https://pi.dev) | `$PI_CODING_AGENT_DIR`, else `~/.pi/agent` | the first there of `AGENTS.override.md`, `AGENTS.md`, `AGENTS.MD`, `CLAUDE.md` and `CLAUDE.MD`, the one Pi reads, else `AGENTS.md` | | |

- Runs without asking: `brief`, `guide`, `get`, `query`, `record`, `propose`,
  `mark`, `groups` and `group`, by `om`'s full path. Asks first: `forget`,
  `restore`, `sync` and `project`, by `om`'s full path and as bare `om`. `setup`, `view`,
  `export` and any later command follow the agent's own default. So those that
  ask first ask in Claude Code in every mode, `bypassPermissions` too, and are
  denied where nothing can ask (`dontAsk`, `-p`); in Codex they ask under
  `untrusted` and `on-request`, and are refused under `never`, where the person
  runs the command in a terminal; in Gemini CLI they ask in its default and
  `--yolo` modes.
- These rules are not a boundary. Another path to `om` (a copy, `$HOME/...`,
  `sh -c`) escapes them, and any program running as the person can edit the
  files. The other agents have no rule. Bypass and yolo modes run `setup` and
  `view` unasked. `group` runs unasked, so only the guide's text has an agent
  group projects on the person's word alone.

- In Claude Code, the line also asks the agent to search project decisions
  and past work when starting a substantive task or changing topics, even
  with the brief loaded. It asks Claude to check the original notes before
  planning or editing, mention history only when it changes the approach,
  and answer self-contained questions directly.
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
  order, and the file is written with two-space indentation. `setup` takes out
  the `Bash(<om> memory *)` and `~/.openmachine` an older `om` added once the
  new values are in. `--remove` takes out all of them, and drops each list or
  object that leaves empty: a file only `setup` made is left `{}`.
- Each file is written whole or not at all, through a symbolic link to the
  file it names, and keeps its mode. A file `setup` cannot write, as one that
  is read-only or a `settings.json` that is not a JSON object, is left as it
  is and named on standard error as `om: cannot write <path>: <reason>`;
  `setup` then goes on with the others and exits 1.
- What lets `om memory` run without asking, or asks first, matches a command
  of plain words. Of `om skill`, only `draft`, `list`, `show` and `reject`
  run without asking: they read skills and write only
  `~/.openmachine/drafts`.
  `record` and `propose` so take their document from `--file FILE`, as the
  guide prints them; one that reads it through `<` or a here-document is asked
  about, and Codex keeps it in its sandbox.
- Codex runs a command it allows outside its sandbox. Gemini CLI's own
  sandbox, off unless a person turns it on, still refuses a write to the
  store.
- For Claude Code, `setup` makes the folders `~/.openmachine/memory`,
  `~/.openmachine/scratch` and `~/.openmachine/drafts`, empty: its sandbox on
  Linux lets a command write only a folder that is there when the session
  starts. `--remove` leaves them. `setup` never reads or writes what is in
  them.
- An agent too old to read the file named here prints `on` all the same;
  Crush and Zed read theirs only in recent versions.

Codex and Claude Code load the brief on `startup`, `clear` and `compact`.
On each submission, including after a resume, they check for changes to
the current folder's decisions. Unchanged decisions add no context. New
and revised decisions replace earlier values in the same scope. Removed
ones are marked unset. A changed kind of work gets a fresh lookup reminder.
Notes and other projects remain available by query. Reselect a different
project or workload with `--for` or `--workload` when needed.

The hook reads the session ID from the client's JSON. A private file per
session in `~/.openmachine/memory-sessions` holds decision IDs and change markers.
It stays out of sync and export. Startup prunes files last written over
30 days ago. Setup removal clears these session files. A missing file, project change or large
update sends a replacement brief. Codex can receive four blocks on a
submission and Claude Code one. Follow any `--more` command in it.
Hooks rely on directory changes made by om, including imports and sync.
After editing files in place or if a hook fails, run `om memory brief`.
Earlier text remains in the conversation until the client drops it.

Codex receives one `SessionStart` response with `additionalContextLimit: 0`.
OpenMachine bounds the response itself. Claude Code runs four independent
handlers. Each returns one block or nothing. They assume a stable folder
and store. A concurrent change or failed handler can leave gaps. If a
numbered block is missing, run `om memory brief` again.
The clients control hook execution and the model can overlook a decision.

Both clients keep lookup instructions in their instructions file. Setup
replaces the old prompt reminder with the change check. Other
clients with prompt hooks get a short reminder. Codex and Claude Code hooks
match prompt text locally against [skills](#skills) without saving it.
Prompts over 64 KiB skip matching. Hooks never open the transcript and
always exit 0.

| Agent | The hooks go in |
| --- | --- |
| Claude Code | `settings.json`, one group each under `hooks.SessionStart` and `hooks.UserPromptSubmit` |
| Codex | `hooks.json`, one group each under `hooks.SessionStart` and `hooks.UserPromptSubmit` |
| Factory Droid | `settings.json`, one group each under `hooks.SessionStart` and `hooks.UserPromptSubmit` |
| Qwen Code | `settings.json`, the same two groups as Factory Droid |
| Kiro | `om`'s own `hooks/om-memory.json`, for Kiro CLI: `SessionStart`, `PostCompact` and `UserPromptSubmit` |
| Antigravity, Antigravity IDE, Antigravity CLI | `~/.gemini/config/hooks.json` for `SessionStart`, `~/.gemini/config/plugins/openmachine-memory/` for `UserPromptSubmit` on supported clients |

- Each group is added last in its list, and every other hook, group and key
  stays as it is. A group that names another `om` is replaced where it is.
  `--remove` takes out `om`'s groups and any list or object left empty.
  Setup consolidates partial or reordered OpenMachine handlers. If a
  group includes custom commands, only the OpenMachine handlers move
  to the managed group. The custom commands retain their order.
- On Windows `setup` adds Claude Code's hooks only; the other agents get their
  line. Removal strips OpenMachine handlers on all platforms.
- Codex runs the hooks only once the person approves them in Codex, which
  asks at its next start, and again when the command or its path changes. Until then, and
  where an agent's hooks are turned off, the line alone works. `setup` never
  approves a hook.
- A settings file that holds comments, as Factory Droid's and Qwen Code's
  may, is not plain JSON and gets no hooks: `setup` (on Windows only
  `--remove`) names it as it does any file it cannot write, and its line
  still works.
- Kiro CLI reads `brief` at a new session and after a compaction, not on a
  resume or a clear. Factory Droid takes an event's hooks from the
  person's `~/.factory/hooks.json` alone while that file names the event.
- Antigravity runs `<om> memory hook antigravity || true` at a new session
  only, reading the workspace folder from its JSON input and returning `brief`
  in `injectSteps`. If the input is invalid or exceeds 1 MiB, the hook returns
  `{}` and the agent follows `~/.gemini/GEMINI.md`, as it does for compaction
  and end-of-turn reminders. `setup` edits only its own `SessionStart` command
  in the `om-memory` group.
- Antigravity App 2.39.0+ and local CLI 1.6.1+ sessions support
  [Agent Plugins 1.1.0](https://antigravity.google/docs/build-plugins/).
  The plugin uses `printf` to return the same reminder as `om memory hook prompt`
  on each message, without reading the message or changing command permissions.
  Check for `openmachine-memory` with `agy plugin list --json`. The CLI's
  `/hooks` list omits portable hooks. `--remove` cleans up both hooks even
  after the last Antigravity installation is removed.

### Sync

`om memory sync on` shares this computer's memory with the person's other
machines whose sync is on, signed in to the same personal account; a team's
machine never syncs. The daemon does it.

| Command | What it does |
| --- | --- |
| `om memory sync` | Prints `on` or `off`, then `blocked NAME` for each machine Connections keep this one from copying |
| `om memory sync on` | Turns sync on; the daemon binds it to the account signed in |
| `om memory sync off` | Turns sync off and keeps every file |
| `om memory sync off --remove` | Turns sync off, then deletes each file sync brought and prints `removed N`; ended part way, it is off, and running it again removes the rest |
| `om memory export` | What another machine runs here to copy; exits 1, printing nothing, unless sync is on |

- **What syncs:** each file `<folder>/<records|knowledge|events>/<id>.md` of
  `~/.openmachine/memory` that `om memory` reads, byte for byte, at the same
  path. Never a file with the shape of a password, key or token, a link, a
  file in a folder that is a link, a name starting with `.`, or anything in
  `~/.openmachine/scratch`. Both commands use `~/.openmachine/memory` in any
  folder.
- A private `SRC-` attachment can flag an incomplete checkout on another
  machine to prevent duplicate projects. Only a verified repository
  fingerprint and synced notes can identify a project started locally.
  Folder paths and checkout links stay local. Project ZIPs omit the attachment.
- **The report:** every 10 seconds the daemon reads the switch, what
  `setup --status` says and the store; when something changed it tells the
  account whether memory is on, off or finds no AI tool, whether sync is on,
  the store's digest (the SHA-256 of its sorted lines of path and SHA-256),
  the digest it last copied from each machine and why a copy failed; never a
  file's name or text. The account answers with its other machines whose
  memory and sync are on, and their digests, and names those Connections keep
  this one from; the names are kept in the switch until sync is off, the
  account changes or the machine signs out.
- **The copy:** a machine whose digest differs from this one's has
  `om memory export` run on it over OM SSH as the app `Memory`, so
  Connections and that machine's rules decide, and its Activity shows the
  export. This machine sends its own lines and gets back what it lacks, at
  most 64 MiB a time. Each file is checked as `om memory` reads one, and
  written only where no file is, never through a link; its ID goes into
  `~/.openmachine/memory-received` first. A file that differs on two machines
  stays as each has it. The stub `forget` writes replaces the file it erased
  on every machine that syncs, and nothing else replaces a file. A machine
  that cannot be reached is tried again after 30 seconds, doubling to 15
  minutes; one whose rules stop the export, or whose `om` has none, after a
  day or once sync is turned on again.
- **What changes:** each machine names skills worth drafting only from its
  own notes. A conclusion that names no `machine` holds on every machine that
  syncs.
- **Not synced:** a signed-out machine, or one that cannot reach Cloud, whose
  memory works as before; a deactivated one. Signed in to another account, or
  moved into a team, a machine turns its sync off and keeps what it has.
- On Linux the Console may turn memory and sync on or off: the daemon runs
  `om memory setup` with `~/.local/bin/om`, or `/usr/local/bin/om` for root,
  and `om memory sync`, as the account's user.

### Export and import

Hand a project to someone as a self-contained zip. Each command uses
`~/.openmachine/memory` from any folder. Nothing goes through Cloud.

| Command | What it does |
|---|---|
| `om memory export PROJECT... [--to FILE] [--nickname NAME]` | Creates a new zip (`om-memory.zip` by default, up to 64 MiB) of the selected projects' [syncable files](#sync) and their events, byte for byte, plus a README. Leaves out files that would stand differently in the zip and names any it skips for resembling a secret. |
| `om memory import FILE [PROJECT...] --preview` | Checks the zip against this store without writing. Lists new IDs, SHA-256 digests and kinds. Counts matches and reports conflicting contents and any records depending on them. |
| `om memory import FILE [PROJECT...] [--pick LIST]` | Rechecks and imports eligible files. To select a subset, copy candidate rows from the preview to LIST, including evidence and events. An unknown ID or changed digest refuses the selection. |

An export asks only the local daemon for the active personal account's
public GitHub name or handle. To use a nickname, give it once on export
for this device registration. With no safe name or live personal account,
the sender stays unnamed. Only records attributable to the account's
personal devices get its name. Forwarding preserves an existing contributor.
ZIP comments carry the names, which can be lost on repacking. Older zips
work. Names alone prove no identity.

Use `om memory query records contributor=NAME` for original contributions
or `from=NAME` for what someone sent. Both work for knowledge too.
`get` and the Properties in `view` show known names, once when equal.
Search there with `contributor:NAME` or `from:NAME`. Separate `SRC-`
attachments sync with the person's files and match only the original ID
and bytes. They stay out of brief, free text, counts and skill suggestions.

Import checks the entire zip before writing. It refuses unexpected entries,
never overwrites a file, and keeps imported files on `sync off --remove`.
It skips forgotten stubs, protected originals of local redactions, files
from a newer om or resembling secrets, the sharer's decisions and group
memberships, inactive or conflicting conclusions, and files that would
change standing. The agent offers the sharer's current decisions separately.
Only the recipient can adopt them.

## Skills

`om skill` keeps [Agent Skills](https://agentskills.io) on this computer: a
skill is added once, checked, kept by version and linked into the folders
coding agents read. Except for [`share`](#share-with-a-team), a command
changes this computer only. The daemon syncs the changes with your account
and your other machines.

| Command | Does |
| --- | --- |
| `om skill add SOURCE [--skill NAME]... [--all] [--yes [--version [NAME@]ID]...]` | Reads, checks and shows the skills `SOURCE` holds; installs one after a yes |
| `om skill view` | Browse skills and their files by scope in a read-only terminal |
| `om skill list` | One line a skill: state, version, source, approval |
| `om skill show NAME[@VERSION] [FILE]` | What is recorded of a skill, then its `SKILL.md` or `FILE` |
| `om skill update [NAME] [--yes [--version [NAME@]ID]... [--members [NAME@]PROJECTS]...]` | Reads each source again, or keeps an edit made here as a version |
| `om skill rollback NAME [--to VERSION] [--yes [--from ID] [--members PROJECTS]]` | Puts a kept version back, the one before by default |
| `om skill remove NAME [--yes]` | Deletes its links, files and versions |
| `om skill disable NAME`, `enable NAME` | Takes its links off, or makes them again |
| `om skill sync` | Makes the store and the links what `skills.lock` says |
| `om skill recover` | Enters skills again after `skills.lock` was damaged or lost |
| `om skill export NAME@sha256:ID` | Prints a version's files as a tar, for the person's other machines |
| `om skill draft --file FILE [--workload W[,W...] \| --update NAME [--reason TEXT]] [--asked [--from ID,ID...]] [--scope SCOPE]` | For an agent: checks a skill it wrote from memory and saves it as a draft |
| `om skill approve NAME --version ID --author PERSON [--scope SCOPE] [--members PROJECTS]` | After the person's yes: installs the draft |
| `om skill reject (NAME \| --workload W [--scope SCOPE]) --author PERSON [--reason R]` | After the person's no: deletes the draft and records the answer |
| `om skill scope NAME SCOPE [--yes --version ID [--members PROJECTS]]` | Changes where agents find a personal skill: `project:KEY`, `group:NAME` or `all` |
| `om skill share NAME [--confirm ID]` | Shares a personal skill with your team after a yes |

A command exits 0; 1 after `om: <sentence>`; or 2 with the usage. `export`
exits 3, printing nothing, for a version this machine does not hold or may
not give. Export requires a successful sync on this device after registration,
sign-in or rebuilding the lock.

- **Skill View** lists each skill once, under `global`, its project or
  `Groups` → group name. Only projects with their own skills appear.
  A draft has its own row. Use the arrows to open folders and extra files,
  Enter to read, `/` to search, `p` to toggle properties, `?` for help and
  `q` to quit. The viewer reads saved versions, excluding unapproved edits.
  When the local version matches the confirmed account version, its number
  counts every time the account set a version, including a rollback.
  Local history shows when up to four distinct versions were last put in
  use on this machine.
- **Sources:** a `SKILL.md`, a folder, an archive (`.zip`, `.skill`, `.tar`,
  `.tar.gz`, `.tgz`), `owner/repo` on GitHub, a page of a Git host (GitHub, GitLab,
  Gitea, Forgejo, Codeberg, Bitbucket, Azure DevOps), a `.git`,
  `git@host:path` or `ssh://` link, or another `https://` link to an archive
  or a `SKILL.md`. A source with several skills lists them; `--skill` or
  `--all` chooses. Of a plugin only its skills are taken.
- **Fetching:** Git runs with the person's own configuration and
  credentials, with no prompt and no hooks, over `https` and `ssh` only, for
  120 seconds at most, and fetches only the folders it checks; on a Mac only
  when `xcode-select -p` succeeds. When the Console has already read a link's
  commit, `om` fetches that commit. A download is `https` only: 5 redirects,
  16 MiB and 30 seconds at most. A link's user and password are dropped
  before either sees it and never recorded; of an `ssh` link only the
  password. A private repository works through the person's Git credentials.
- **Refused,** with one sentence: no `SKILL.md`; a pasted install command; a
  `name` that is not 1-64 of `a-z`, `0-9` and `-` and its folder's, or that
  Claude Code reserves; a `SKILL.md` inside a skill; a link, a device or a
  path outside the skill; a file name not every machine can hold; a
  credentials file (`.env*`, `*.key`, `.ssh/`...); a compiled program; over
  512 files, 16 MiB, or 1 MiB a file; over 100 findings; a name already here
  from another source. `.git/`, `__MACOSX/`, `.DS_Store`, `.om-exec`,
  `__pycache__/` and `*.pyc`, in any case, are left out.
- **Checks** read the files and run nothing; they catch obvious problems only:

  | Rule | Finds |
  | --- | --- |
  | `script` | a file with an execute bit, a `#!` line or a script's extension |
  | `run-on-load` | a command Claude Code runs as it loads `SKILL.md` |
  | `permissions` | `allowed-tools` or `hooks` in the front matter |
  | `pipe-to-shell` | a download piped into a shell or an interpreter |
  | `decode-run` | base64 or hex decoded into a shell, or `eval` of a download |
  | `secrets` | a command that reads keys, tokens, `.env` or the whole environment |
  | `send-out` | a file or the environment uploaded |
  | `override` | text that tells an agent to ignore what it was told |
  | `hidden` | zero-width and bidirectional control characters |
  | `secret` | a private key, an access token or a password in a URL |

- **A yes:** a version with no finding installs on the answer `y` at a
  terminal, or with `--yes --version ID`, the ID the first run printed
  (`--version NAME@ID` for each of several; `rollback --yes --to VERSION`).
  `--yes` alone installs nothing, on a terminal too, so an agent relays the
  person's yes for the version they saw. A version with findings that no
  approval recorded is never installed by a command: it waits for review in
  the Console.
- **The store** is `~/.openmachine/skills/personal/`: `<name>/`, the copy
  agents read; `.versions/<name>/<id>/`, the 10 versions last used and the
  one in use; `.staged/<id>/<name>/`, a version waiting for review. An ID is
  a SHA-256 of the files' paths, modes and content; `rollback --to` and
  `show NAME@VERSION` take its first 7 characters or more.
- **Links:** each global skill in use is linked at `~/.agents/skills/<name>`, and at
  `~/.claude/skills/<name>` while `~/.claude` exists. A name another program
  holds there is left and shown. On macOS and Linux the link is relative, so
  it works when copied to another home; `sync` makes an absolute one of an
  earlier `om` relative. A deleted link is made again; `disable`
  keeps a skill from agents. A link that cannot be written leaves the skill
  installed, exits 1, and `sync` makes it later.
- **Edits** made through a link are kept and shown as `edited`; no version is
  put over them. `update` keeps the edit as a version, `rollback --to` the
  version in use drops it. Files added beside a version's are no edit.
- **`~/.openmachine/skills.lock`** records each skill's version, source,
  approval, kept versions and links. A command locks it only to write. With
  a lock that cannot be read, or lost while skills are linked, every command
  changes nothing and names `recover`, which keeps the damaged file aside and
  enters each skill it finds after a yes; it changes no link. A lock a newer
  `om` wrote is left: update `om`.
- **From memory:** a skill can grow from the notes agents keep, which name
  their task's kind as `workload`. A project brief names a candidate for
  the selected subject, and `om memory record` names one that the record it
  just wrote concerns: a new skill, for a workload that no skill covers in that
  project and that has 3 standing records in the last 90 days, on 2 dates, 8 hours or more apart, 1
  of them verified; or a new version of a skill from memory, when since its
  approval it went wrong twice or one of its workloads has such records again.
  The agent writes a `SKILL.md` as `om memory guide skill` says and saves it
  with `draft`, which prints the one question to ask the person and the
  command their yes runs. `draft --asked` saves one the person asked for,
  with no candidate, from the records `--from` names too; a new version
  they ask for also rests on the records the skill was approved on.
- **Learning across projects:** the same workload can meet that threshold
  in one confirmed group, with verified examples here and in at least one
  other member. Use the smallest qualifying group (by name on a tie).
  Groups are never combined. An ordinary draft learns from that group for
  this project only. Start it in that project's folder. It keeps each
  member's latest ten records, a verified example when available and
  matching conclusions. A busy project cannot crowd out the others. The approval question distinguishes group
  totals from local work. Use `--scope project:KEY`
  to use just that project's evidence when procedures differ. In that case
  the project must meet the threshold alone.
- **Sharing a procedure:** run `om memory brief --skill --text WORKLOAD`.
  A draft stays with this project by default, even if every member has
  verified the workload. Sharing is optional. If the actual steps and
  prerequisites agree, you can choose a group draft
  (`om skill draft --workload WORKLOAD --scope group:NAME --file SKILL.md`)
  or widen the existing skill as shown. Review the listed projects before
  approving. If membership changes first, save the draft again. A rejection here
  needs three more local records before another suggestion here. It also
  pauses suggestions to share with this group. Other projects can still
  learn their own skill. Moving a skill resets the count for a new update
  suggestion. Finish a pending automatic update first. A later draft
  still includes evidence since approval. To narrow a pending group draft,
  save it again in a member project without `--scope` and check the audience.
- **Scope:** a new skill from one project's memory defaults to that project.
  Two projects can learn different skills for the same workload. Give each
  skill a distinct name in `SKILL.md`, such as `ios-release` and `pypi-release`.
  `draft --update NAME` changes the named skill even from another folder.
  Check the audience in the approval question.
  The project follows the folder's [memory](#memory) identity, including
  linked folders and worktrees. A group follows its members, including
  projects that join later. `all` means every project where the skill is
  installed. It does not [share a copy with a team](#share-with-a-team).
  Scope controls discovery.
  Anyone who can read the store can still run `om skill show NAME`.
- **Move a personal skill.** For skills from memory, a local folder or a
  team, preview `om skill scope NAME project:KEY`,
  `group:NAME` or `all`. Check the audience, any name conflicts and, for
  a group, the projects listed. After approval run the printed command
  with its version and any `--members` unchanged. If the version or group
  changes, preview again. Check `om skill list` for the result. Only applying
  the change needs write access. For a skill from memory, keep the printed
  `--from ID` when confirming a rollback. A different version in use
  requires a new preview. An update or rollback to a group also
  requires confirmation of the members. To choose a group when approving
  a project draft, add `--scope group:NAME --members KEY1,KEY2` using the
  current list from `om memory groups`.
- **Find a procedure.** Project and group skills stay out of global agent
  folders and startup briefs. Run `om memory setup` after upgrading. In
  Claude Code and Codex, a matching prompt can add a short reference to up
  to three skills. A complete name takes priority. The local session keeps
  matching terms for the current project and checks for changes to the
  skill lock and project decisions before reuse. A miss or a broad tie adds
  nothing. In any client, try `om memory brief --skill --text TestFlight`.
  All search words must match. Try a synonym or another language if needed.
  Omit `--text` for the full project list. Add `--for project:KEY` for a
  different project. Use `om skill show NAME SKILL.md` for the approved
  procedure. Without a filename, `show` gives a pending draft priority.
- **Personal scope.** Your choice syncs with the skill and survives updates
  and rollbacks. It leaves files, approvals, versions and team distribution
  unchanged. Without a choice, memory skills use the approved file's
  `openmachine-scope` if present. Folder and team copies start global.
  Skill View shows the source machine or team when known.
  Update `om` on each machine. Older versions ignore personal choices.
  Check that the other machine knows the project key or group members
  with `om memory brief` and `om memory groups`. Disabled skills stay disabled.
  During recovery check the displayed audience. A scoped skill with no
  links can be reactivated. An old link can make a copy appear global.
  Decline recovery if the audience is wrong. For a disabled team or
  member copy that had no links, check `om skill list` after syncing.
  A matching shared version takes its source from the account.
- **A draft** is one `SKILL.md` in `~/.openmachine/drafts/<name>/`, beside
  `draft.json`, which says what it is for; it is in no agent's folder and not
  in `skills.lock`. One waits at a time on a machine. Only projects
  in its scope get reminders, until it is answered or its 14 days end.
  Revising a draft keeps its deadline. If interrupted, `show` and `brief`
  still find the last complete draft. `draft`
  refuses, naming the line or the part, a draft nothing proposes, with no
  verified record, a missing section, no pitfall while a record went wrong,
  a date outside code, the story of one run, a finding of the checks above,
  or over 500 lines. Only `om` sets `openmachine-workload`,
  `openmachine-sources`, what the skill rests on, and `openmachine-scope`, under
  its `metadata:` line.
  `list` and `show NAME` show the draft; for a new version `show` prints how
  it differs from the one in use, then that one.
- **The answer:** `approve` checks the draft's text again, not what it rests
  on, and installs it like any added skill; `skills.lock` records it as from
  this machine's memory, approved from a draft by `--author`. It needs no
  account and no network. `--version` is the ID `draft` and `show` print: a draft
  changed since is not installed. `reject` deletes the draft and records the
  no in `~/.openmachine/drafts/rejected.json`; a draft unanswered for 14
  days, and `remove` of a skill from memory, or the Console taking it off
  this machine, count as a no too. What was turned down is a candidate
  again only after 3 more records of the workload, or 2 more that went
  wrong. A workload turned down in one project still counts in the others.
  An imported skill updates from its source. If an imported or team skill
  already covers the workload, `draft` refuses a new skill. Use `--update`
  only with a skill learned from memory.
- **Sandboxes:** Claude Code's sandbox after `om memory setup`, and a Read
  only or Workspace session, cannot write the store; `om skill` says
  `cannot write ~/.openmachine/skills here: run this command outside the sandbox`.
  `~/.openmachine/skills/.linked/` holds one link per linked skill. Core
  links it as `.agents/skills` and `.claude/skills` in the sandbox home of a
  person's own machine, and in every sandbox home of a team's machine, or,
  where a session keeps a real folder there, links each skill whose name is
  free in it; what the session keeps is never changed. If a sandbox link
  cannot be updated, the scope is saved but the command exits 1. The old link
  can remain visible. Restore write access and run `om skill sync` or repeat
  the confirmed `scope` command. For project skills in a session without
  prompt hooks, run `om memory brief --skill` in the project folder.
  On a Mac, as on
  Linux, a Workspace folder inside or holding `~/.openmachine` is refused.

### Across machines

A signed-in machine syncs its skills with its account, a person's or a
team's; the daemon does it, and `om skill list` shows where each skill
stands.

- **When:** as the lease says the account's skills changed; within 15
  seconds of a command that changed `skills.lock`; every 15 minutes, which
  also restores a link or a store that was lost; and once a day. A failed
  report is sent again after 30 seconds, doubling up to 15 minutes. A
  machine with nothing new sends one report a day.
- **The report** holds each skill's name, version ID, state, source without
  its user and password, approval and findings, and of a version to review
  its description, its file names and sizes, and which files changed.
  Files' content goes to Cloud when a team space needs a version (**Teams**
  below), or when the Console opens a file, from a machine that holds its
  version: that file, then the version's others that fit in 3 MiB.
- **The reply** says which version of each skill the account uses, whether
  it is disabled or paused, which machines hold it, and which versions this
  machine keeps for the others. A disabled or paused skill loses its links
  here, offline too once the machine has heard it.
- **Fetching:** a machine that lacks a wanted version runs
  `om skill export NAME@sha256:ID` on a machine that holds it, over OM SSH
  as the app `Skills`, so Connections and that machine's rules decide, and
  its Activity shows the connection. What arrives is hashed and checked
  again, and installed only when its ID is the one the account names. While
  no holder is reachable the skill waits, and `list` says for which machine.
- **Updates.** With Auto-update on in the Console, a confirmed source
  update or an approved memory draft can reach your other selected machines
  without a second approval. Warnings, competing edits and changes from a
  different machine still need review. A local rollback stays on that machine.
  Automatic updates preserve local edits and pinned versions.
- **From the Console** a machine imports a link, an upload or a source's
  newer version into `.staged`, checks it and reports it; nothing staged is
  installed before the account names it. For these, and the daily check of a
  source, the daemon's Git and downloads use `https` only, with no Git
  configuration, credentials or prompt, and connect only to public
  addresses, checked at each connection and redirect; a public name that a
  proxy such as Surge or Clash resolves into its fake range `198.18.0.0/15`
  is trusted to that proxy. Git needs 2.29 or later. A private repository is
  added with `om skill add` instead.
- **Teams:** a team's machine gets a version's files from Cloud's team space,
  not from another machine, as a person's machine does for its copy of a team
  skill; either sends the space a version it holds when Cloud asks. Skills a
  machine had before joining its team stay on it only, out of its report: of
  one the team also has, the report names only the conflict, and neither
  Cloud nor another machine gets their files. A command that changes one
  makes it the team's, but not its versions from before, which stay on the
  machine for `rollback` until one is put in use again. After `recover` rebuilds
  the lock, a skill stays local unless the team space supplies its current
  version. Earlier versions stay private.
- **Not synced:** a signed-out machine; a deactivated one, whose skills stay
  as they are. `list` says which. Past 100 skills on a machine, or in the
  account, the rest stay on that machine only.

### Share with a team

Run `om skill share NAME` on your connected personal machine. Both the CLI
and daemon must support sharing. Use an active skill of your own that matches
your account's version and has no warnings or local edits.

Check the team, version and files. Answer yes at the terminal or have your
agent show you the preview and run the printed `--confirm ID` command only
after you agree. If the preview changes, start again.

A member's share waits for an admin in Review. An admin adds the skill to
the team library immediately, with no machines selected. Neither replaces
an existing team skill. Keep the machine online to send the files. Repeat
the command to check a pending share if the answer was lost.

After adoption, your team receives future versions you accept. To end
updates, choose **Stop sharing** in the Console.

## Browser sign-in on Windows and Linux

If you close the approval page, run `om up` again. It returns the same link
while the request is pending and starts a new sign-in after expiry. On Windows
it also opens the browser from a non-elevated terminal. `om status` reports
`signing_in` in JSON while waiting. `om logout` cancels a pending request.

## Linux

On Linux `om` is the product, as the app is on a Mac. Its commands are
`om up`, `down`, `status`, `logout`, `update`, `set auto-update on|off`,
`uninstall` and `version`. It calls only Core's `manage`, device identity's
`configure`, `inspect`, `setup`, `companion`, `upgrade` and `remove`, and the
daemon's socket; only `om uninstall` deletes their files.

- **Workspace.** In each folder and worktree that lacks a top-level
  `.mcp.json`, Core creates one with no servers so it can mount it read-only.
  Git may show it as untracked. Leave it in place and out of commits.
  Core cleans up unchanged placeholders when it next starts a sandbox with
  no other instance running.
- **PATH.** When the folder of `om`'s link is not on `PATH`, `om install` adds
  one marked line that puts it there to the shell start file; `om uninstall`
  removes it.
- **State.** `headless.json`, which `om`'s commands write, and the connection
  intent `remote-access.json`, which only `om up` and `om down` write, are in
  the daemon's state directory.
- **No replay.** An operation ID is recorded in `headless.json` before its
  effect is sent. The next command that acts on that owner reads it back by
  that ID first, and continues it until the owner ends it. Core and device
  identity end every operation they admit, so none blocks a later one.
- **Trust.** A release runs only after its pointer and manifest verify against
  the release public key `om` carries (`headless/update.go`) and its archive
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

## Windows

On Windows `om` runs elevated as the account that installed it, with the bash
Open Machine bundles (`om daemon -login <name> -bash <folder>`), whose git
`om skill` runs too. Core admits
Full access only: a Read only or Workspace key is refused, never converted.

- **Sessions.** Each channel's Core inherits one end of a named pipe that only
  SYSTEM and the account can open, and runs in a job of the session's own,
  which programs cannot leave. A terminal runs in a pseudo console that
  `om pty-host` holds. A disconnect, or `om` ending, ends only the shell, with
  129; the programs it started keep running. INT reaches a terminal as Ctrl+C; other
  signals are refused. A command longer than Windows allows is refused before
  it runs, with a hint to send it on stdin.
- **Environment.** A session gets the account's environment with `HOME`, the
  bundled bash's folders first on `PATH`, `MSYSTEM=UCRT64`, `PYTHONUTF8=1`
  and the account's `MSYS` without `noglob`.
  `MSYS2_ARG_CONV_EXCL` keeps `/p:`, `/t:`, `/m:` and `/v:` arguments as
  Windows programs expect them. When the account uses a proxy, the session
  also gets it as `http_proxy`, `https_proxy` and `no_proxy`.
- **Proxy.** `om`'s own traffic, its network's included, takes `https_proxy`
  from `om`'s environment, else the account's PAC script or fixed proxy, else
  goes direct. While that proxy refuses connections or does not answer in 5 s,
  `om` goes direct and tries it again each minute.
- **State.** `om`'s state is in the profile, under the same names as
  elsewhere. `om` stops with a line that says how to repair it when another
  account can change a state folder. The daemon's socket is a pipe whose name
  is in the state file `pipe`; a client uses it only when Administrators or
  SYSTEM own it. Its `status` and `om status -json` expose the Cloud origin,
  auto-update preference, plugged-in sleep setting and policy, and Smart App
  Control state. Unknown preferences are not switches set to off.
- **SSH.** `ssh_config` names the root `%ProgramFiles%\OpenMachine\om.exe`,
  written with `/`, and its own files as `~/…`, which Windows OpenSSH reads.
  The card names Windows and adds a Shell, a Tips and a Screen line.
- **Blocked files.** When Smart App Control or an App Control policy blocks a
  file a session's program loads or starts, that session's stderr says so,
  once per file, if the program still runs when `om` reads the block. `om`
  learns of each block from Code Integrity's event 3077 and skips Windows'
  own policies and other accounts' programs. The socket's `status` reply
  gives the last such line as `blocked`, or null.

### om screen

`om screen` lets an agent read and drive the signed-in desktop. It never acts
on Windows' own security windows: the administrator prompt, the UAC settings,
SmartScreen and Windows Security, nor on a window whose program it cannot read.

| Command | Does | While locked |
| --- | --- | --- |
| `om screen status` | The screen's state, and whether an administrator prompt waits | Works |
| `om screen windows` | Visible windows, front first: ID, PID, program, size, title | Works |
| `om screen shot [ID] > shot.png` | A PNG of the whole screen, or of one window | One window only |
| `om screen press ID TEXT` | Presses the window's standard button with that text | Works |
| `om screen click ID X Y` | Clicks at X, Y of the window's shot | Refused |
| `om screen key ID KEY…` | Presses keys such as `enter`, `esc`, `f5`, `ctrl+s`, `alt+f4` | Refused |
| `om screen type ID TEXT` | Types the text | Refused |

When an app has exclusive use of a display, Windows can give a window
capture an old frame. `om screen shot ID` refuses that foreground window.
Use `om screen shot` without an ID to capture the whole desktop, including
all monitors. A window shot never switches to a desktop shot.

Reuse the ID for consecutive actions on the same window. Windows can
reassign an ID after a window closes. If the target may have changed, run
`om screen windows` again and confirm the program, PID and title before
sending input.

Coordinates are the screen's own pixels. A click holds the button for 80 ms
so an app that polls for input can see it. Check the result before repeating
an action. `click`, `key` and `type` first bring
the window to the front, and send nothing when Windows keeps it behind or
hidden, or when another window covers a click's point; `key` stops at the
first key after the window leaves the front. `press`, `click`, `key` and
`type` refuse a window that runs as administrator while `om` does not, as
Windows drops input to it, and with `shot ID` a window that is not responding.
While an administrator prompt waits, only `status` and `windows` work.

### A Windows PC

Open Machine installs into `%ProgramFiles%\OpenMachine` for the signed-in
account, which must approve the one administrator prompt itself: from the
Console's PowerShell line (`scripts/install.ps1` with a key) or from the
installer. `om`'s commands are Linux's, plus `om set keep-online
on|off`. In a terminal that is not elevated, `om update` asks the running
daemon, which runs elevated, to update.

- **Running.** The scheduled task `\OpenMachine\om` starts
  `omw.exe supervise` at the account's sign-in, unlock and connect, and every
  5 minutes; the supervisor restarts the daemon, waiting longer each time. A PC is online only while
  the account is signed in. An elevated `om status` says when the task is off
  or missing, and an elevated `om up` repairs it.
- **Keep online.** On by default: a plugged-in PC never sleeps, and turning it
  off restores the earlier setting. When someone changes that setting, keep
  online turns off and `om status` says so. If Windows refuses to restore
  the timeout, `om` keeps the saved value. Retry `om set keep-online off`
  or, if uninstall stopped there, run the uninstaller again.
- **Updates.** A newer release's installer runs only once it is verified as on
  [Linux](#linux); `install.ps1` carries the hash of the one it installs.
  Running programs keep their version, which is deleted once nothing uses it.
- **Uninstall.** In Settings › Apps, or `om uninstall`. It first removes the
  PC from the account, and changes nothing when Cloud cannot be reached.
  Memory and skills in `~/.openmachine` stay.
- **For agents.** The shell is bash. Run PowerShell as
  `powershell -NoProfile -Command '…'` and cmd as `cmd //c …`, a `.bat` too.
  `MSYS_NO_PATHCONV=1` keeps a `/x` argument as it is. `python` may be the
  Microsoft Store's stub, which only opens the Store. A server that listens on
  `127.0.0.1` raises no firewall prompt. `explorer.exe <path>` opens a window
  that someone at the PC can drag files into.

## Test

```bash
go test ./...                          # om, with stub Core, device identity and systemd for headless/
python -m unittest discover -s test/headless -p 'test_install_script.py'
node --test test/verifier/verify-logs.test.mjs
```

To run the Go tests in CI's parallel groups, use
[`bash scripts/test_om.sh all`](../scripts/test_om.sh) on Linux or macOS.
On Windows, run `bash scripts/test_om.sh om`, `bash scripts/test_om.sh memory`, and
`bash scripts/test_om.sh skills` in Git Bash.

The [Linux integration job](../.github/workflows/device.yml) also runs the
SSH, real client and selected sync tests under `-race`. To include the real
Hugging Face clients locally, set `OM_HUGGINGFACE_PYTHON` to a Python with
the job's four packages installed. The clients use local test servers.

The session tests run two daemons over the Headscale and DERP of the
[network proof](../connector/README.md#test); without `OM_HEADSCALE` and
`OM_DERPER` they are skipped. On Windows, run `go test` elevated in Git Bash
with `TS_DISABLE_FEATURE=useproxy`, `OM_BASH` set to Git for Windows' folder
and `OM_CORE_PYTHON` to a venv's Python with Core installed. The session tests
there use the real profile and `%ProgramFiles%\OpenMachine\om.exe`, so they
skip on a PC where Open Machine is installed. The `om update` and keep-online
tests need an elevated `go test`; the keep-online test changes the PC's sleep
setting, then restores it.

`om screen`'s desktop tests show
windows, lock the screen and show an administrator prompt, so they run only
with `OM_DESKTOP=1`. Start unlocked, in an elevated foreground Git Bash on
the test PC. Windows may show a background program's prompt only as a
flashing taskbar button.

```bash
OM_DESKTOP=1 go test -count=1 -v ./test/daemon -run '^TestScreen(Prompt)?$'
```

When the lock test asks for an unlock, unlock the screen within five
minutes. When the prompt test asks, dismiss its administrator prompt with No.

For the exclusive full-screen check, keep a continuously changing app in
exclusive full-screen mode in front. Run
`OM_DESKTOP=1 go test -count=1 -v ./test/daemon -run '^TestScreenExclusive$'`
from another session on the same desktop. This check sends no input.
