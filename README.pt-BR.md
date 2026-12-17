<div align="center">

<picture><source media="(prefers-color-scheme: dark)" srcset="assets/openmachine-mark-dark.svg" /><img src="assets/openmachine-mark-light.svg" height="40" alt="" /></picture>

# OpenMachine

### Cada trabalho deixa sua IA mais inteligente

OpenMachine é uma única memória para todos os seus agentes de IA.<br />
Totalmente local. Feito para código e ML.

<a href="https://openmachine.app/download"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-download-dark.svg" /><img src="assets/button-download-light.svg" height="36" alt="Download OpenMachine" /></picture></a>
<a href="https://console.openmachine.app"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-console-dark.svg" /><img src="assets/button-console-light.svg" height="36" alt="Open the Console" /></picture></a>

<a href="https://github.com/OpenMachineLabs/openmachine/releases/latest"><img src="https://img.shields.io/github/v/release/OpenMachineLabs/openmachine?style=flat-square&amp;color=141414&amp;label=release" alt="Latest release"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-43A047?style=flat-square" alt="Apache-2.0 License"></a>
<a href="https://discord.gg/SPz5v4Qf86"><img src="https://img.shields.io/badge/Discord-Join-5865F2?style=flat-square&amp;logo=discord&amp;logoColor=white" alt="Join Discord"></a>
<a href="https://x.com/OpenMachineAI"><img src="https://img.shields.io/badge/X-Follow-181717?style=flat-square&amp;logo=x&amp;logoColor=white" alt="Follow on X"></a>

[English](README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Español](README.es.md) · Português (Brasil) · [Deutsch](README.de.md) · [Français](README.fr.md)

</div>

<br />

<p align="center">
  <img src="assets/readme-hero.webp" width="1000" alt="Claude Code faz o fine-tuning do vision-v5 em gpu-01 e gpu-02, partindo do que o om memory guarda; o que ele aprende aparece no om memory view." />
</p>

<p align="center">Funciona com Claude Code, Codex, Gemini CLI, GitHub Copilot, OpenCode e <a href="https://openmachine.app/docs/features/memory#the-agents">mais 9</a>.</p>

## Como funciona

| | O que faz |
| --- | --- |
| **[Máquinas](https://openmachine.app/docs/features/machines)** | Todas as suas máquinas, uma rede privada. Seus agentes acessam cada uma pelo nome. |
| **[Memória](https://openmachine.app/docs/features/memory)** | Cada trabalho é lembrado. O que qualquer agente aprende em qualquer máquina, todos os seus agentes podem usar. |
| **[Skills](https://openmachine.app/docs/features/skills)** | O que funciona vira uma skill. Adicione uma vez, e cada máquina que você escolher a recebe. |
| **[Equipe](https://openmachine.app/docs/features/teams)** | Traga sua equipe. Compartilhe máquinas, skills e memória, e escolha quem recebe o quê. |

Veja cada um em ação em [openmachine.app](https://openmachine.app/#machines).

Como ele se compara à memória do próprio Claude Code, ao claude-mem, ao Mem0 e a outros: [comparação](https://openmachine.app/docs/compare/memory-for-coding-agents).

## Início rápido

**1. Adicione suas máquinas.** Em um Mac com Apple silicon, [baixe o app](https://openmachine.app/download/mac) e faça login. No Linux, execute isto e abra o link de login que ele mostra:

```bash
curl -fsSL https://openmachine.app/install.sh | sh
```

**2. Ative a memória.** No app para Mac, abra Settings → General e selecione **Let AI tools remember what they learn**. No Linux:

```bash
om memory setup
```

Para compartilhá-la com suas outras máquinas, selecione também **Sync with my other machines**, ou execute `om memory sync on`.

**3. Trabalhe como sempre.** Agora seus agentes começam cada tarefa pelo que os trabalhos anteriores aprenderam, e guardam o que aprendem. Eles acessam suas outras máquinas pelo nome:

```bash
ssh gpu-01.om
```

`om memory view` mostra tudo o que eles guardaram. A [documentação](https://openmachine.app/docs) cobre o resto.

## Seu trabalho fica nas suas máquinas

Cada promessa é cumprida por código deste repositório, então você pode conferir.

| Promessa | O código |
| --- | --- |
| **Nenhuma porta para abrir.** Suas máquinas se conectam entre si de forma privada, com criptografia de ponta a ponta. | [`connector/`](connector) |
| **A memória fica local.** Ela sincroniza direto entre suas máquinas. Nós nunca a vemos. | [`daemon/internal/memory/`](daemon/internal/memory), [`daemon/internal/sharing/memory.go`](daemon/internal/sharing/memory.go) |
| **Nada roda na nossa nuvem.** Cada comando roda na sua própria máquina. | [`access/`](access), [`daemon/ssh.go`](daemon/ssh.go) |
| **Código aberto.** O código deste repositório roda nas suas máquinas e é aberto sob Apache 2.0. | [`LICENSE`](LICENSE) |

## Você define os limites

Os agentes que acessam uma máquina recebem o acesso que você definiu para ela: **Read only**, **Workspace** (alterações só nas pastas que você escolher) ou **Full access**. Em qualquer nível, regras impedem o que você nunca quer que seja feito:

- **Comandos:** bloqueie os arriscados, como apagar um disco ou reescrever o histórico do Git. O agente fica sabendo o motivo e o que fazer no lugar.
- **Arquivos:** impeça agentes de ler ou alterar segredos como `.env` e `~/.ssh`, ou deixe que leiam um arquivo sem poder alterá-lo.

Toda conta começa com regras integradas; altere-as no Console, em [Machines → Rules](https://console.openmachine.app/machines?view=rules). Cada máquina assina o que registra e envia para [Logs](https://openmachine.app/docs/features/logs).
[Como as regras funcionam](https://openmachine.app/docs/features/rules) ·
[O que elas não garantem](SECURITY.md)

## O que há neste repositório

| Parte | Código-fonte | O que faz |
| --- | --- | --- |
| `om` | [`cmd/om`](cmd/om), [`daemon/`](daemon), [`headless/`](headless) | O programa em cada máquina. Entra na rede privada, serve OM SSH, guarda memória e skills, aplica regras e registra logs; no Linux, também se instala e se atualiza. Veja [docs/om.md](docs/om.md). |
| Identidade do dispositivo | [`device/`](device) | A chave desta máquina, o login e o logout, sua permissão e o pacote que ela executa. Veja [docs/device.md](docs/device.md). |
| Core | [`access/`](access) | Inicia cada sessão com o acesso que você escolheu. |
| Biblioteca de rede | [`connector/`](connector) | Conecta um dispositivo à rede privada; um módulo Go próprio. |

## Como contribuir

Para enviar uma alteração, veja [CONTRIBUTING.md](CONTRIBUTING.md). Tire dúvidas no [Discord](https://discord.gg/SPz5v4Qf86).

Obrigado a todas as pessoas que contribuem com o OpenMachine.

<a href="https://github.com/OpenMachineLabs/openmachine/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=OpenMachineLabs/openmachine&amp;max=1000&amp;columns=12" alt="Pessoas que contribuem com o OpenMachine" />
</a>

## Licença

Copyright 2026 Open Machine Technologies, Inc. Licenciado sob [Apache-2.0](LICENSE).

Esta página foi traduzida do [README](README.md) em inglês; se houver diferença, vale o texto em inglês.
