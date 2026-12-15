<div align="center">

<picture><source media="(prefers-color-scheme: dark)" srcset="assets/openmachine-mark-dark.svg" /><img src="assets/openmachine-mark-light.svg" height="40" alt="" /></picture>

# OpenMachine

### Cada trabajo hace más inteligente a tu IA

OpenMachine es una sola memoria para todos tus agentes de IA.<br />
Totalmente local. Hecho para código y ML.

<a href="https://openmachine.app/download"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-download-dark.svg" /><img src="assets/button-download-light.svg" height="36" alt="Download OpenMachine" /></picture></a>
<a href="https://console.openmachine.app"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-console-dark.svg" /><img src="assets/button-console-light.svg" height="36" alt="Open the Console" /></picture></a>

<a href="https://github.com/OpenMachineLabs/openmachine/releases/latest"><img src="https://img.shields.io/github/v/release/OpenMachineLabs/openmachine?style=flat-square&amp;color=141414&amp;label=release" alt="Latest release"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-43A047?style=flat-square" alt="Apache-2.0 License"></a>
<a href="https://discord.gg/TAxEWV7fgZ"><img src="https://img.shields.io/badge/Discord-Join-5865F2?style=flat-square&amp;logo=discord&amp;logoColor=white" alt="Join Discord"></a>
<a href="https://x.com/OpenMachineAI"><img src="https://img.shields.io/badge/X-Follow-181717?style=flat-square&amp;logo=x&amp;logoColor=white" alt="Follow on X"></a>

[English](README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · Español · [Português (Brasil)](README.pt-BR.md) · [Deutsch](README.de.md) · [Français](README.fr.md)

</div>

<br />

<p align="center">
  <img src="assets/readme-hero.webp" width="1000" alt="Claude Code ajusta vision-v5 en gpu-01 y gpu-02, partiendo de lo que guarda om memory; lo que aprende aparece en om memory view." />
</p>

<p align="center">Funciona con Claude Code, Codex, Gemini CLI, GitHub Copilot, OpenCode y <a href="https://openmachine.app/docs/features/memory#the-agents">9 más</a>.</p>

## Cómo funciona

| | Qué hace |
| --- | --- |
| **[Máquinas](https://openmachine.app/docs/features/machines)** | Todas tus máquinas, una red privada. Tus agentes llegan a cada una por su nombre. |
| **[Memoria](https://openmachine.app/docs/features/memory)** | Cada trabajo se recuerda. Lo que cualquier agente aprende en cualquier máquina, todos tus agentes pueden usarlo. |
| **[Skills](https://openmachine.app/docs/features/skills)** | Lo que funciona se convierte en una skill. Añádela una vez y cada máquina que elijas la recibe. |
| **[Equipo](https://openmachine.app/docs/features/teams)** | Trae a tu equipo. Comparte máquinas, skills y memoria, y elige quién recibe qué. |

Mira cada una en acción en [openmachine.app](https://openmachine.app/#machines).

Cómo se compara con la memoria propia de Claude Code, claude-mem, Mem0 y otros: [comparativa](https://openmachine.app/docs/compare/memory-for-coding-agents).

## Inicio rápido

**1. Añade tus máquinas.** En un Mac con Apple silicon, [descarga la app](https://openmachine.app/download/mac) e inicia sesión. En Linux, ejecuta esto y abre el enlace de inicio de sesión que imprime:

```bash
curl -fsSL https://openmachine.app/install.sh | sh
```

**2. Activa la memoria.** En la app de Mac, abre Settings → General y selecciona **Let AI tools remember what they learn**. En Linux:

```bash
om memory setup
```

Para compartirla con tus otras máquinas, selecciona también **Sync with my other machines**, o ejecuta `om memory sync on`.

**3. Trabaja como siempre.** Ahora tus agentes empiezan cada tarea a partir de lo que aprendieron los trabajos anteriores, y guardan lo que aprenden. Llegan a tus otras máquinas por su nombre:

```bash
ssh gpu-01.om
```

`om memory view` muestra todo lo que han guardado. La [documentación](https://openmachine.app/docs) cubre el resto.

## Tu trabajo se queda en tus máquinas

Cada promesa la cumple código de este repositorio, así que puedes comprobarla.

| Promesa | El código |
| --- | --- |
| **Sin puertos que abrir.** Tus máquinas se conectan entre sí de forma privada, con cifrado de extremo a extremo. | [`connector/`](connector) |
| **La memoria se queda en local.** Se sincroniza directamente entre tus máquinas. Nunca la vemos. | [`daemon/internal/memory/`](daemon/internal/memory), [`daemon/internal/sharing/memory.go`](daemon/internal/sharing/memory.go) |
| **Nada se ejecuta en nuestra nube.** Cada comando se ejecuta en tu propia máquina. | [`access/`](access), [`daemon/ssh.go`](daemon/ssh.go) |
| **Código abierto.** El código de este repositorio se ejecuta en tus máquinas y es abierto bajo Apache 2.0. | [`LICENSE`](LICENSE) |

## Tú pones los límites

Los agentes que llegan a una máquina obtienen el acceso que le asignaste: **Read only**, **Workspace** (cambios solo en las carpetas que elijas) o **Full access**. En cualquier nivel, las reglas impiden lo que nunca quieres que se haga:

- **Comandos:** bloquea los arriesgados, como borrar un disco o reescribir el historial de Git. Al agente se le dice por qué y qué hacer en su lugar.
- **Archivos:** impide que los agentes lean o cambien secretos como `.env` y `~/.ssh`, o déjales leer un archivo pero no cambiarlo.

Cada cuenta empieza con reglas integradas; cámbialas en la Console, en [Machines → Rules](https://console.openmachine.app/machines?view=rules). Cada máquina firma lo que registra y lo envía a [Logs](https://openmachine.app/docs/features/logs).
[Cómo funcionan las reglas](https://openmachine.app/docs/features/rules) ·
[Lo que no garantizan](SECURITY.md)

## Qué hay en este repositorio

| Parte | Código fuente | Qué hace |
| --- | --- | --- |
| `om` | [`cmd/om`](cmd/om), [`daemon/`](daemon), [`headless/`](headless) | El programa de cada máquina. Se une a la red privada, sirve OM SSH, guarda memoria y skills, aplica reglas y registra logs; en Linux, además se instala y se actualiza a sí mismo. Consulta [docs/om.md](docs/om.md). |
| Identidad del dispositivo | [`device/`](device) | La clave de esta máquina, el inicio y cierre de sesión, su permiso y el paquete que ejecuta. Consulta [docs/device.md](docs/device.md). |
| Core | [`access/`](access) | Inicia cada sesión con el acceso que elegiste. |
| Biblioteca de red | [`connector/`](connector) | Une un dispositivo a la red privada; un módulo de Go propio. |

## Contribuir

Para enviar un cambio, consulta [CONTRIBUTING.md](CONTRIBUTING.md). Haz tus preguntas en [Discord](https://discord.gg/TAxEWV7fgZ).

Gracias a todas las personas que contribuyen a OpenMachine.

<a href="https://github.com/OpenMachineLabs/openmachine/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=OpenMachineLabs/openmachine&amp;max=1000&amp;columns=12" alt="Personas que contribuyen a OpenMachine" />
</a>

## Licencia

Copyright 2026 Open Machine Technologies, Inc. Con licencia [Apache-2.0](LICENSE).

Esta página está traducida del [README](README.md) en inglés; si difieren, prevalece el inglés.
