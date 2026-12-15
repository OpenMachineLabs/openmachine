<div align="center">

<picture><source media="(prefers-color-scheme: dark)" srcset="assets/openmachine-mark-dark.svg" /><img src="assets/openmachine-mark-light.svg" height="40" alt="" /></picture>

# OpenMachine

### 每一次任务，都让你的 AI 更聪明

OpenMachine 是你所有 AI 智能体共用的一份记忆。<br />
完全本地。为代码和机器学习而生。

<a href="https://openmachine.app/download"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-download-dark.svg" /><img src="assets/button-download-light.svg" height="36" alt="Download OpenMachine" /></picture></a>
<a href="https://console.openmachine.app"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-console-dark.svg" /><img src="assets/button-console-light.svg" height="36" alt="Open the Console" /></picture></a>

<a href="https://github.com/OpenMachineLabs/openmachine/releases/latest"><img src="https://img.shields.io/github/v/release/OpenMachineLabs/openmachine?style=flat-square&amp;color=141414&amp;label=release" alt="Latest release"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-43A047?style=flat-square" alt="Apache-2.0 License"></a>
<a href="https://discord.gg/TAxEWV7fgZ"><img src="https://img.shields.io/badge/Discord-Join-5865F2?style=flat-square&amp;logo=discord&amp;logoColor=white" alt="Join Discord"></a>
<a href="https://x.com/OpenMachineAI"><img src="https://img.shields.io/badge/X-Follow-181717?style=flat-square&amp;logo=x&amp;logoColor=white" alt="Follow on X"></a>

[English](README.md) · 简体中文 · [日本語](README.ja.md) · [한국어](README.ko.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Deutsch](README.de.md) · [Français](README.fr.md)

</div>

<br />

<p align="center">
  <img src="assets/readme-hero.webp" width="1000" alt="Claude Code 在 gpu-01 和 gpu-02 上微调 vision-v5，从 om memory 已有的内容出发；它学到的东西会出现在 om memory view 中。" />
</p>

<p align="center">支持 Claude Code、Codex、Gemini CLI、GitHub Copilot、OpenCode 以及<a href="https://openmachine.app/docs/features/memory#the-agents">另外 9 个</a>。</p>

## 工作原理

| | 作用 |
| --- | --- |
| **[机器](https://openmachine.app/docs/features/machines)** | 你所有的机器，组成一个私有网络。你的智能体按名字访问每一台。 |
| **[记忆](https://openmachine.app/docs/features/memory)** | 每一次任务都被记住。任何智能体在任何机器上学到的，你所有的智能体都能用。 |
| **[技能](https://openmachine.app/docs/features/skills)** | 行之有效的做法会变成技能。添加一次，你选中的每台机器都会获得它。 |
| **[团队](https://openmachine.app/docs/features/teams)** | 带上你的团队。共享机器、技能和记忆，并决定谁能得到什么。 |

在 [openmachine.app](https://openmachine.app/#machines) 上看看它们各自如何工作。

它与 Claude Code 自带的记忆、claude-mem、Mem0 等工具相比如何：[对比](https://openmachine.app/docs/compare/memory-for-coding-agents)。

## 快速开始

**1. 添加你的机器。** 在搭载 Apple 芯片的 Mac 上，[下载应用](https://openmachine.app/download/mac)并登录。在 Linux 上，运行下面的命令，并打开它打印出的登录链接：

```bash
curl -fsSL https://openmachine.app/install.sh | sh
```

**2. 开启记忆。** 在 Mac 应用中打开 Settings → General，选中 **Let AI tools remember what they learn**。在 Linux 上：

```bash
om memory setup
```

要与你的其他机器共享记忆，再选中 **Sync with my other machines**，或运行 `om memory sync on`。

**3. 照常工作。** 现在，你的智能体会从之前任务学到的内容开始每个任务，并保留它们新学到的东西。它们按名字访问你的其他机器：

```bash
ssh gpu-01.om
```

`om memory view` 会列出它们保留的一切。其余内容见[文档](https://openmachine.app/docs)。

## 你的工作留在你的机器上

每一项承诺都由本仓库中的代码兑现，你可以亲自核查。

| 承诺 | 代码 |
| --- | --- |
| **无需开放端口。** 你的机器之间私密互联，端到端加密。 | [`connector/`](connector) |
| **记忆留在本地。** 它直接在你的机器之间同步。我们永远看不到它。 | [`daemon/internal/memory/`](daemon/internal/memory), [`daemon/internal/sharing/memory.go`](daemon/internal/sharing/memory.go) |
| **不在我们的云端运行任何东西。** 每条命令都在你自己的机器上运行。 | [`access/`](access), [`daemon/ssh.go`](daemon/ssh.go) |
| **开源。** 本仓库中的代码运行在你的机器上，以 Apache 2.0 开源。 | [`LICENSE`](LICENSE) |

## 限制由你设定

访问某台机器的智能体，会获得你为这台机器设置的权限：**Read only**、**Workspace**（只能在你选择的文件夹中修改）或 **Full access**。无论哪个级别，规则都会拦下你绝不希望发生的事：

- **命令：** 拦截有风险的命令，例如擦除磁盘或改写 Git 历史。智能体会被告知原因，以及应该改做什么。
- **文件：** 阻止智能体读取或修改 `.env`、`~/.ssh` 等机密，或者允许它们读取某个文件但不能修改。

每个账户一开始就带有内置规则；可在 Console 的 [Machines → Rules](https://console.openmachine.app/machines?view=rules) 中修改。每台机器都会对它记录的内容签名，并发送到 [Logs](https://openmachine.app/docs/features/logs)。
[规则如何工作](https://openmachine.app/docs/features/rules) ·
[规则不能保证什么](SECURITY.md)

## 本仓库包含什么

| 部分 | 源码 | 作用 |
| --- | --- | --- |
| `om` | [`cmd/om`](cmd/om), [`daemon/`](daemon), [`headless/`](headless) | 每台机器上的程序。加入私有网络，提供 OM SSH，保存记忆和技能，匹配规则并记录日志；在 Linux 上还会自行安装和更新。见 [docs/om.md](docs/om.md)。 |
| 设备身份 | [`device/`](device) | 本机的密钥、登录与退出、它的权限，以及它运行的软件包。见 [docs/device.md](docs/device.md)。 |
| Core | [`access/`](access) | 以你选择的权限启动每个会话。 |
| 网络库 | [`connector/`](connector) | 将一台设备接入私有网络；一个独立的 Go 模块。 |

## 参与贡献

要提交改动，请参阅 [CONTRIBUTING.md](CONTRIBUTING.md)。有问题请到 [Discord](https://discord.gg/TAxEWV7fgZ) 提问。

感谢每一位为 OpenMachine 做出贡献的人。

<a href="https://github.com/OpenMachineLabs/openmachine/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=OpenMachineLabs/openmachine&amp;max=1000&amp;columns=12" alt="OpenMachine 贡献者" />
</a>

## 许可证

Copyright 2026 Open Machine Technologies, Inc. 依据 [Apache-2.0](LICENSE) 授权。

本文译自英文 [README](README.md)；两者不一致时，以英文版为准。
