<div align="center">

<picture><source media="(prefers-color-scheme: dark)" srcset="assets/openmachine-mark-dark.svg" /><img src="assets/openmachine-mark-light.svg" height="40" alt="" /></picture>

# OpenMachine

### Chaque tâche rend votre IA plus intelligente

OpenMachine est une mémoire unique pour tous vos agents IA.<br />
Entièrement local. Conçu pour le code et le ML.

<a href="https://openmachine.app/download"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-download-dark.svg" /><img src="assets/button-download-light.svg" height="36" alt="Download OpenMachine" /></picture></a>
<a href="https://console.openmachine.app"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-console-dark.svg" /><img src="assets/button-console-light.svg" height="36" alt="Open the Console" /></picture></a>

<a href="https://github.com/OpenMachineLabs/openmachine/releases/latest"><img src="https://img.shields.io/github/v/release/OpenMachineLabs/openmachine?style=flat-square&amp;color=141414&amp;label=release" alt="Latest release"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-43A047?style=flat-square" alt="Apache-2.0 License"></a>
<a href="https://discord.gg/TAxEWV7fgZ"><img src="https://img.shields.io/badge/Discord-Join-5865F2?style=flat-square&amp;logo=discord&amp;logoColor=white" alt="Join Discord"></a>
<a href="https://x.com/OpenMachineAI"><img src="https://img.shields.io/badge/X-Follow-181717?style=flat-square&amp;logo=x&amp;logoColor=white" alt="Follow on X"></a>

[English](README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Deutsch](README.de.md) · Français

</div>

<br />

<p align="center">
  <img src="assets/readme-hero.webp" width="1000" alt="Claude Code affine vision-v5 sur gpu-01 et gpu-02 en partant de ce que contient om memory ; ce qu'il apprend apparaît dans om memory view." />
</p>

<p align="center">Fonctionne avec Claude Code, Codex, Gemini CLI, GitHub Copilot, OpenCode et <a href="https://openmachine.app/docs/features/memory#the-agents">9 autres</a>.</p>

## Comment ça marche

| | Ce que ça fait |
| --- | --- |
| **[Machines](https://openmachine.app/docs/features/machines)** | Toutes vos machines, un seul réseau privé. Vos agents joignent chacune par son nom. |
| **[Mémoire](https://openmachine.app/docs/features/memory)** | Chaque tâche est retenue. Ce que n'importe quel agent apprend sur n'importe quelle machine, tous vos agents peuvent s'en servir. |
| **[Skills](https://openmachine.app/docs/features/skills)** | Ce qui marche devient un skill. Ajoutez-le une fois, et chaque machine que vous choisissez le reçoit. |
| **[Équipe](https://openmachine.app/docs/features/teams)** | Faites venir votre équipe. Partagez machines, skills et mémoire, et choisissez qui obtient quoi. |

Voyez chacun à l'œuvre sur [openmachine.app](https://openmachine.app/#machines).

Comment il se compare à la mémoire propre de Claude Code, à claude-mem, à Mem0 et à d'autres : [comparatif](https://openmachine.app/docs/compare/memory-for-coding-agents).

## Démarrage rapide

**1. Ajoutez vos machines.** Sur un Mac avec puce Apple, [téléchargez l'app](https://openmachine.app/download/mac) et connectez-vous. Sous Linux, lancez ceci et ouvrez le lien de connexion qu'il affiche :

```bash
curl -fsSL https://openmachine.app/install.sh | sh
```

**2. Activez la mémoire.** Dans l'app Mac, ouvrez Settings → General et cochez **Let AI tools remember what they learn**. Sous Linux :

```bash
om memory setup
```

Pour la partager avec vos autres machines, cochez aussi **Sync with my other machines**, ou lancez `om memory sync on`.

**3. Travaillez comme d'habitude.** Vos agents commencent désormais chaque tâche à partir de ce que les tâches précédentes ont appris, et gardent ce qu'ils apprennent. Ils joignent vos autres machines par leur nom :

```bash
ssh gpu-01.om
```

`om memory view` affiche tout ce qu'ils ont gardé. La [documentation](https://openmachine.app/docs) couvre le reste.

## Votre travail reste sur vos machines

Chaque promesse est tenue par du code de ce dépôt : vous pouvez donc la vérifier.

| Promesse | Le code |
| --- | --- |
| **Aucun port à ouvrir.** Vos machines se joignent en privé, avec un chiffrement de bout en bout. | [`connector/`](connector) |
| **La mémoire reste locale.** Elle se synchronise directement entre vos machines. Nous ne la voyons jamais. | [`daemon/internal/memory/`](daemon/internal/memory), [`daemon/internal/sharing/memory.go`](daemon/internal/sharing/memory.go) |
| **Rien ne tourne dans notre cloud.** Chaque commande s'exécute sur votre propre machine. | [`access/`](access), [`daemon/ssh.go`](daemon/ssh.go) |
| **Open source.** Le code de ce dépôt tourne sur vos machines et est ouvert sous Apache 2.0. | [`LICENSE`](LICENSE) |

## Vous fixez les limites

Les agents qui joignent une machine obtiennent l'accès que vous lui avez défini : **Read only**, **Workspace** (modifications seulement dans les dossiers que vous choisissez) ou **Full access**. À chaque niveau, des règles empêchent ce que vous ne voulez jamais voir faire :

- **Commandes :** bloquez les commandes risquées, comme effacer un disque ou réécrire l'historique Git. L'agent apprend pourquoi, et quoi faire à la place.
- **Fichiers :** empêchez les agents de lire ou de modifier des secrets comme `.env` et `~/.ssh`, ou laissez-les lire un fichier sans le modifier.

Chaque compte démarre avec des règles intégrées ; modifiez-les dans la Console, sous [Machines → Rules](https://console.openmachine.app/machines?view=rules). Chaque machine signe ce qu'elle enregistre et l'envoie aux [Logs](https://openmachine.app/docs/features/logs).
[Fonctionnement des règles](https://openmachine.app/docs/features/rules) ·
[Ce qu'elles ne garantissent pas](SECURITY.md)

## Contenu de ce dépôt

| Partie | Source | Rôle |
| --- | --- | --- |
| `om` | [`cmd/om`](cmd/om), [`daemon/`](daemon), [`headless/`](headless) | Le programme sur chaque machine. Rejoint le réseau privé, sert OM SSH, garde la mémoire et les skills, applique les règles et enregistre les logs ; sous Linux, s'installe et se met aussi à jour lui-même. Voir [docs/om.md](docs/om.md). |
| Identité de l'appareil | [`device/`](device) | La clé de cette machine, la connexion et la déconnexion, son autorisation et le bundle qu'elle exécute. Voir [docs/device.md](docs/device.md). |
| Core | [`access/`](access) | Démarre chaque session avec l'accès que vous avez choisi. |
| Bibliothèque réseau | [`connector/`](connector) | Relie un appareil au réseau privé ; un module Go à part entière. |

## Contribuer

Pour proposer une modification, consultez [CONTRIBUTING.md](CONTRIBUTING.md). Posez vos questions sur [Discord](https://discord.gg/TAxEWV7fgZ).

Merci à toutes celles et ceux qui contribuent à OpenMachine.

<a href="https://github.com/OpenMachineLabs/openmachine/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=OpenMachineLabs/openmachine&amp;max=1000&amp;columns=12" alt="Contributeurs et contributrices d'OpenMachine" />
</a>

## Licence

Copyright 2026 Open Machine Technologies, Inc. Sous licence [Apache-2.0](LICENSE).

Cette page est traduite du [README](README.md) anglais ; en cas de différence, la version anglaise prévaut.
