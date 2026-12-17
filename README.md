<div align="center">

<picture><source media="(prefers-color-scheme: dark)" srcset="assets/openmachine-mark-dark.svg" /><img src="assets/openmachine-mark-light.svg" height="40" alt="" /></picture>

# OpenMachine

### Every job makes your AI smarter

OpenMachine is one memory for all your AI agents.<br />
Fully local. Built for code and ML.

<a href="https://openmachine.app/download"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-download-dark.svg" /><img src="assets/button-download-light.svg" height="36" alt="Download OpenMachine" /></picture></a>
<a href="https://console.openmachine.app"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-console-dark.svg" /><img src="assets/button-console-light.svg" height="36" alt="Open the Console" /></picture></a>

<a href="https://github.com/OpenMachineLabs/openmachine/releases/latest"><img src="https://img.shields.io/github/v/release/OpenMachineLabs/openmachine?style=flat-square&amp;color=141414&amp;label=release" alt="Latest release"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-43A047?style=flat-square" alt="Apache-2.0 License"></a>
<a href="https://discord.gg/SPz5v4Qf86"><img src="https://img.shields.io/badge/Discord-Join-5865F2?style=flat-square&amp;logo=discord&amp;logoColor=white" alt="Join Discord"></a>
<a href="https://x.com/OpenMachineAI"><img src="https://img.shields.io/badge/X-Follow-181717?style=flat-square&amp;logo=x&amp;logoColor=white" alt="Follow on X"></a>

English · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Deutsch](README.de.md) · [Français](README.fr.md)

</div>

<br />

<p align="center">
  <img src="assets/readme-hero.webp" width="1000" alt="Claude Code fine-tunes vision-v5 on gpu-01 and gpu-02, starting from what om memory holds; what it learns appears in om memory view." />
</p>

<p align="center">Works with Claude Code, Codex, Gemini CLI, GitHub Copilot, OpenCode and <a href="https://openmachine.app/docs/features/memory#the-agents">9 more</a>.</p>

## How it works

| | What it does |
| --- | --- |
| **[Machines](https://openmachine.app/docs/features/machines)** | All your machines, one private network. Your agents reach each one by name. |
| **[Memory](https://openmachine.app/docs/features/memory)** | Every job is remembered. What any agent learns on any machine, all your agents can use. |
| **[Skills](https://openmachine.app/docs/features/skills)** | What works becomes a skill. Add it once, and every machine you choose gets it. |
| **[Team](https://openmachine.app/docs/features/teams)** | Bring your team. Share machines, skills and memory, and choose who gets what. |

See each one at work on [openmachine.app](https://openmachine.app/#machines).

How it compares with Claude Code's own memory, claude-mem, Mem0 and others: [compare](https://openmachine.app/docs/compare/memory-for-coding-agents).

## Quick start

**1. Add your machines.** On a Mac with Apple silicon,
[download the app](https://openmachine.app/download/mac) and sign in. On
Linux, run this and open the sign-in link it prints:

```bash
curl -fsSL https://openmachine.app/install.sh | sh
```

**2. Turn on memory.** In the Mac app, open Settings → General and select
**Let AI tools remember what they learn**. On Linux:

```bash
om memory setup
```

To share it with your other machines, also select **Sync with my other
machines**, or run `om memory sync on`.

**3. Work as usual.** Your agents now start each task from what earlier jobs
learned, and keep what they learn. They reach your other machines by name:

```bash
ssh gpu-01.om
```

`om memory view` shows everything they have kept. The
[docs](https://openmachine.app/docs) cover the rest.

## Your work stays on your machines

Each promise is kept by code in this repository, so you can check it.

| Promise | The code |
| --- | --- |
| **No ports to open.** Your machines reach each other privately, encrypted end to end. | [`connector/`](connector) |
| **Memory stays local.** It syncs straight between your machines. We never see it. | [`daemon/internal/memory/`](daemon/internal/memory), [`daemon/internal/sharing/memory.go`](daemon/internal/sharing/memory.go) |
| **Nothing runs in our cloud.** Every command runs on your own machine. | [`access/`](access), [`daemon/ssh.go`](daemon/ssh.go) |
| **Open source.** The code in this repository runs on your machines and is open under Apache 2.0. | [`LICENSE`](LICENSE) |

## You set the limits

Agents that reach a machine get the access you set for it: **Read only**,
**Workspace** (changes only in the folders you choose) or **Full access**. At
every level, rules stop what you never want done:

- **Commands:** block risky ones, such as erasing a disk or rewriting Git
  history. The agent is told why, and what to do instead.
- **Files:** keep agents from reading or changing secrets such as `.env` and
  `~/.ssh`, or let them read a file but not change it.

Every account starts with built-in rules; change them in the Console under
[Machines → Rules](https://console.openmachine.app/machines?view=rules). Each
machine signs what it records and sends it to
[Logs](https://openmachine.app/docs/features/logs).
[How rules work](https://openmachine.app/docs/features/rules) ·
[What they do not guarantee](SECURITY.md)

## What is in this repository

| Part | Source | Does |
| --- | --- | --- |
| `om` | [`cmd/om`](cmd/om), [`daemon/`](daemon), [`headless/`](headless) | The program on each machine. Joins the private network, serves OM SSH, keeps memory and skills, matches rules and records logs; on Linux, also installs and updates itself. See [docs/om.md](docs/om.md). |
| Device identity | [`device/`](device) | This machine's key, sign-in and sign-out, its permission, and the bundle it runs. See [docs/device.md](docs/device.md). |
| Core | [`access/`](access) | Starts each session with the access you chose. |
| Network library | [`connector/`](connector) | Joins one device to the private network; a Go module of its own. |

## Contributing

To send a change, see [CONTRIBUTING.md](CONTRIBUTING.md). Ask questions on
[Discord](https://discord.gg/SPz5v4Qf86).

Thanks to everyone who contributes to OpenMachine.

<a href="https://github.com/OpenMachineLabs/openmachine/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=OpenMachineLabs/openmachine&amp;max=1000&amp;columns=12" alt="OpenMachine contributors" />
</a>

## License

Copyright 2026 Open Machine Technologies, Inc. Licensed under [Apache-2.0](LICENSE).
