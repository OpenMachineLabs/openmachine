# OpenMachine plugin

One skill, `openmachine`, that shows Claude Code and other agents how to use
[OpenMachine](https://openmachine.app): one memory for all your AI agents, on
all your machines. An agent loads it when you want your agents to share memory
across agents or machines, to work on another of your machines by name, or to
install the same skills for every agent.

If `om` is installed, the agent runs `om memory brief` at the start of a task
and follows it, and `om memory guide` says how to keep what it learned. If not,
the agent says what OpenMachine does and asks you before installing anything.
The plugin adds no hooks.

## Install

In Claude Code:

```text
/plugin marketplace add OpenMachineLabs/openmachine
/plugin install openmachine@openmachine
```

For Claude Code, Codex and other agents:

```bash
npx skills add OpenMachineLabs/openmachine
```
