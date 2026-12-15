<div align="center">

<picture><source media="(prefers-color-scheme: dark)" srcset="assets/openmachine-mark-dark.svg" /><img src="assets/openmachine-mark-light.svg" height="40" alt="" /></picture>

# OpenMachine

### 모든 작업이 AI를 더 똑똑하게 만듭니다

OpenMachine은 모든 AI 에이전트를 위한 하나의 메모리입니다.<br />
완전히 로컬에서 실행됩니다. 코드와 ML을 위해 만들었습니다.

<a href="https://openmachine.app/download"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-download-dark.svg" /><img src="assets/button-download-light.svg" height="36" alt="Download OpenMachine" /></picture></a>
<a href="https://console.openmachine.app"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-console-dark.svg" /><img src="assets/button-console-light.svg" height="36" alt="Open the Console" /></picture></a>

<a href="https://github.com/OpenMachineLabs/openmachine/releases/latest"><img src="https://img.shields.io/github/v/release/OpenMachineLabs/openmachine?style=flat-square&amp;color=141414&amp;label=release" alt="Latest release"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-43A047?style=flat-square" alt="Apache-2.0 License"></a>
<a href="https://discord.gg/TAxEWV7fgZ"><img src="https://img.shields.io/badge/Discord-Join-5865F2?style=flat-square&amp;logo=discord&amp;logoColor=white" alt="Join Discord"></a>
<a href="https://x.com/OpenMachineAI"><img src="https://img.shields.io/badge/X-Follow-181717?style=flat-square&amp;logo=x&amp;logoColor=white" alt="Follow on X"></a>

[English](README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · 한국어 · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Deutsch](README.de.md) · [Français](README.fr.md)

</div>

<br />

<p align="center">
  <img src="assets/readme-hero.webp" width="1000" alt="Claude Code가 om memory에 있는 내용에서 출발해 gpu-01과 gpu-02에서 vision-v5를 파인튜닝합니다. 배운 내용은 om memory view에 나타납니다." />
</p>

<p align="center">Claude Code, Codex, Gemini CLI, GitHub Copilot, OpenCode 외 <a href="https://openmachine.app/docs/features/memory#the-agents">9개</a> 에이전트와 함께 작동합니다.</p>

## 작동 방식

| | 하는 일 |
| --- | --- |
| **[머신](https://openmachine.app/docs/features/machines)** | 모든 머신을 하나의 프라이빗 네트워크로. 에이전트가 각 머신에 이름으로 접근합니다. |
| **[메모리](https://openmachine.app/docs/features/memory)** | 모든 작업이 기억됩니다. 어떤 에이전트가 어떤 머신에서 배운 것이든, 모든 에이전트가 쓸 수 있습니다. |
| **[스킬](https://openmachine.app/docs/features/skills)** | 효과가 있던 방법은 스킬이 됩니다. 한 번 추가하면, 선택한 모든 머신이 받습니다. |
| **[팀](https://openmachine.app/docs/features/teams)** | 팀을 데려오세요. 머신, 스킬, 메모리를 공유하고 누가 무엇을 받을지 정하세요. |

각 기능이 일하는 모습은 [openmachine.app](https://openmachine.app/#machines)에서 볼 수 있습니다.

Claude Code 자체 메모리, claude-mem, Mem0 등과의 비교: [비교](https://openmachine.app/docs/compare/memory-for-coding-agents).

## 빠른 시작

**1. 머신을 추가하세요.** Apple 실리콘 Mac에서는 [앱을 다운로드](https://openmachine.app/download/mac)하고 로그인하세요. Linux에서는 다음을 실행하고 출력되는 로그인 링크를 여세요:

```bash
curl -fsSL https://openmachine.app/install.sh | sh
```

**2. 메모리를 켜세요.** Mac 앱에서 Settings → General을 열고 **Let AI tools remember what they learn**을 선택하세요. Linux에서는:

```bash
om memory setup
```

다른 머신과 공유하려면 **Sync with my other machines**도 선택하거나 `om memory sync on`을 실행하세요.

**3. 평소처럼 작업하세요.** 이제 에이전트는 이전 작업에서 배운 것으로 각 작업을 시작하고, 새로 배운 것을 간직합니다. 다른 머신에는 이름으로 접근합니다:

```bash
ssh gpu-01.om
```

`om memory view`는 에이전트가 간직한 모든 것을 보여 줍니다. 나머지는 [문서](https://openmachine.app/docs)에서 다룹니다.

## 작업은 내 머신에 남습니다

각 약속은 이 저장소의 코드로 지켜지므로, 직접 확인할 수 있습니다.

| 약속 | 코드 |
| --- | --- |
| **열어야 할 포트가 없습니다.** 머신끼리 비공개로, 종단 간 암호화되어 연결됩니다. | [`connector/`](connector) |
| **메모리는 로컬에 남습니다.** 머신 사이에서 직접 동기화됩니다. 저희는 절대 보지 않습니다. | [`daemon/internal/memory/`](daemon/internal/memory), [`daemon/internal/sharing/memory.go`](daemon/internal/sharing/memory.go) |
| **저희 클라우드에서는 아무것도 실행되지 않습니다.** 모든 명령은 내 머신에서 실행됩니다. | [`access/`](access), [`daemon/ssh.go`](daemon/ssh.go) |
| **오픈 소스.** 이 저장소의 코드가 내 머신에서 실행되며 Apache 2.0으로 공개되어 있습니다. | [`LICENSE`](LICENSE) |

## 한도는 내가 정합니다

머신에 접근하는 에이전트는 그 머신에 설정한 접근 권한을 받습니다: **Read only**, **Workspace**(선택한 폴더에서만 변경), 또는 **Full access**. 어떤 수준에서든, 절대 일어나지 않길 바라는 일은 규칙이 막습니다:

- **명령:** 디스크 삭제나 Git 기록 재작성 같은 위험한 명령을 차단합니다. 에이전트는 이유와 대신 할 일을 안내받습니다.
- **파일:** 에이전트가 `.env`, `~/.ssh` 같은 비밀 정보를 읽거나 바꾸지 못하게 하거나, 파일을 읽을 수는 있지만 바꾸지는 못하게 합니다.

모든 계정은 기본 규칙으로 시작하며, Console의 [Machines → Rules](https://console.openmachine.app/machines?view=rules)에서 바꿀 수 있습니다. 각 머신은 기록한 내용에 서명해 [Logs](https://openmachine.app/docs/features/logs)로 보냅니다.
[규칙의 작동 방식](https://openmachine.app/docs/features/rules) ·
[규칙이 보장하지 않는 것](SECURITY.md)

## 이 저장소에 있는 것

| 구성 요소 | 소스 | 하는 일 |
| --- | --- | --- |
| `om` | [`cmd/om`](cmd/om), [`daemon/`](daemon), [`headless/`](headless) | 각 머신에서 실행되는 프로그램. 프라이빗 네트워크에 참여하고, OM SSH를 제공하고, 메모리와 스킬을 보관하고, 규칙을 대조하고 로그를 기록합니다. Linux에서는 스스로 설치하고 업데이트도 합니다. [docs/om.md](docs/om.md) 참고. |
| 기기 ID | [`device/`](device) | 이 머신의 키, 로그인과 로그아웃, 접근 권한, 그리고 실행하는 번들. [docs/device.md](docs/device.md) 참고. |
| Core | [`access/`](access) | 선택한 접근 권한으로 각 세션을 시작합니다. |
| 네트워크 라이브러리 | [`connector/`](connector) | 기기 하나를 프라이빗 네트워크에 참여시킵니다. 독립된 Go 모듈입니다. |

## 기여하기

변경 사항을 보내려면 [CONTRIBUTING.md](CONTRIBUTING.md)를 보세요. 질문은 [Discord](https://discord.gg/TAxEWV7fgZ)에서 하세요.

OpenMachine에 기여하는 모든 분께 감사드립니다.

<a href="https://github.com/OpenMachineLabs/openmachine/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=OpenMachineLabs/openmachine&amp;max=1000&amp;columns=12" alt="OpenMachine 기여자" />
</a>

## 라이선스

Copyright 2026 Open Machine Technologies, Inc. [Apache-2.0](LICENSE)에 따라 사용할 수 있습니다.

이 문서는 영어 [README](README.md)를 번역한 것이며, 내용이 다르면 영어 원문이 우선합니다.
