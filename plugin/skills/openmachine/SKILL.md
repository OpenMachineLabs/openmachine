---
name: openmachine
description: Use OpenMachine, one memory for all of a person's AI agents. Use when the person wants their agents to share memory across agents or machines, to work on another of their machines by name (such as `ssh gpu-01.om`), or to install the same skills for every agent.
---

# OpenMachine

OpenMachine is one memory for all your AI agents: what Claude Code, Codex or
another agent learns on one of the person's machines, the agents on their other
machines use too. Agents also reach the person's other machines by name, with
`ssh <name>.om`, and use skills added once for the machines the person chooses.

## If `om` is installed

Use `om` from the `PATH`, or else `~/.local/bin/om`, where the Mac app keeps
it, and run it by that path:

- At the start of a task, run `om memory brief` and follow it.
- `om memory guide` says how to keep what a task learned.

`om memory setup --status` shows which agents have the OpenMachine line in
their instructions. If this agent has none yet, ask the person, then run
`om memory setup` on Linux; on a Mac, point them to the app's Settings →
General → **Let AI tools remember what they learn**.

## If it is not

Say what OpenMachine does and ask before installing anything.

- Mac with Apple silicon: the app from https://openmachine.app/download/mac,
  then sign in there.
- Linux on x86_64 or aarch64: run
  `curl -fsSL https://openmachine.app/install.sh | sh`, then open the sign-in
  link it prints.

Then turn memory on as above. To share it with the person's other machines,
select **Sync with my other machines** in the Mac app, or run
`om memory sync on`.

## Docs

https://openmachine.app/docs
