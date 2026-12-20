# OpenMachine plugin

This plugin teaches Claude Code and other agents how to use [OpenMachine](https://openmachine.app).
They can check what worked on earlier tasks, work on another
machine by name and use the skills you choose to install.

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
