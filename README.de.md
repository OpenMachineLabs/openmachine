<div align="center">

<picture><source media="(prefers-color-scheme: dark)" srcset="assets/openmachine-mark-dark.svg" /><img src="assets/openmachine-mark-light.svg" height="40" alt="" /></picture>

# OpenMachine

### Jede Aufgabe macht deine KI klüger

OpenMachine ist ein gemeinsames Gedächtnis für alle deine KI-Agenten.<br />
Vollständig lokal. Gebaut für Code und ML.

<a href="https://openmachine.app/download"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-download-dark.svg" /><img src="assets/button-download-light.svg" height="36" alt="Download OpenMachine" /></picture></a>
<a href="https://console.openmachine.app"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-console-dark.svg" /><img src="assets/button-console-light.svg" height="36" alt="Open the Console" /></picture></a>

<a href="https://github.com/OpenMachineLabs/openmachine/releases/latest"><img src="https://img.shields.io/github/v/release/OpenMachineLabs/openmachine?style=flat-square&amp;color=141414&amp;label=release" alt="Latest release"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-43A047?style=flat-square" alt="Apache-2.0 License"></a>
<a href="https://discord.gg/TAxEWV7fgZ"><img src="https://img.shields.io/badge/Discord-Join-5865F2?style=flat-square&amp;logo=discord&amp;logoColor=white" alt="Join Discord"></a>
<a href="https://x.com/OpenMachineAI"><img src="https://img.shields.io/badge/X-Follow-181717?style=flat-square&amp;logo=x&amp;logoColor=white" alt="Follow on X"></a>

[English](README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · Deutsch · [Français](README.fr.md)

</div>

<br />

<p align="center">
  <img src="assets/readme-hero.webp" width="1000" alt="Claude Code feintunt vision-v5 auf gpu-01 und gpu-02 und beginnt mit dem, was om memory enthält; was es lernt, erscheint in om memory view." />
</p>

<p align="center">Funktioniert mit Claude Code, Codex, Gemini CLI, GitHub Copilot, OpenCode und <a href="https://openmachine.app/docs/features/memory#the-agents">9 weiteren</a>.</p>

## So funktioniert es

| | Was es tut |
| --- | --- |
| **[Rechner](https://openmachine.app/docs/features/machines)** | Alle deine Rechner, ein privates Netzwerk. Deine Agenten erreichen jeden davon über seinen Namen. |
| **[Gedächtnis](https://openmachine.app/docs/features/memory)** | Jede Aufgabe bleibt in Erinnerung. Was irgendein Agent auf irgendeinem Rechner lernt, können alle deine Agenten nutzen. |
| **[Skills](https://openmachine.app/docs/features/skills)** | Was funktioniert, wird zum Skill. Einmal hinzufügen, und jeder Rechner, den du wählst, bekommt ihn. |
| **[Team](https://openmachine.app/docs/features/teams)** | Hol dein Team dazu. Teile Rechner, Skills und Gedächtnis, und lege fest, wer was bekommt. |

Sieh dir jedes davon auf [openmachine.app](https://openmachine.app/#machines) in Aktion an.

Wie es sich mit dem eigenen Gedächtnis von Claude Code, claude-mem, Mem0 und anderen vergleicht: [Vergleich](https://openmachine.app/docs/compare/memory-for-coding-agents).

## Schnellstart

**1. Füge deine Rechner hinzu.** Auf einem Mac mit Apple Silicon [lädst du die App herunter](https://openmachine.app/download/mac) und meldest dich an. Unter Linux führst du dies aus und öffnest den Anmeldelink, den es ausgibt:

```bash
curl -fsSL https://openmachine.app/install.sh | sh
```

**2. Schalte das Gedächtnis ein.** Öffne in der Mac-App Settings → General und wähle **Let AI tools remember what they learn**. Unter Linux:

```bash
om memory setup
```

Um es mit deinen anderen Rechnern zu teilen, wähle auch **Sync with my other machines** oder führe `om memory sync on` aus.

**3. Arbeite wie gewohnt.** Deine Agenten beginnen jetzt jede Aufgabe mit dem, was frühere Aufgaben gelernt haben, und behalten, was sie lernen. Sie erreichen deine anderen Rechner über deren Namen:

```bash
ssh gpu-01.om
```

`om memory view` zeigt alles, was sie behalten haben. Den Rest erklärt die [Dokumentation](https://openmachine.app/docs).

## Deine Arbeit bleibt auf deinen Rechnern

Jedes Versprechen wird durch Code in diesem Repository eingehalten, du kannst es also prüfen.

| Versprechen | Der Code |
| --- | --- |
| **Keine Portfreigaben nötig.** Deine Rechner erreichen einander privat, Ende-zu-Ende-verschlüsselt. | [`connector/`](connector) |
| **Das Gedächtnis bleibt lokal.** Es wird direkt zwischen deinen Rechnern synchronisiert. Wir sehen es nie. | [`daemon/internal/memory/`](daemon/internal/memory), [`daemon/internal/sharing/memory.go`](daemon/internal/sharing/memory.go) |
| **Nichts läuft in unserer Cloud.** Jeder Befehl läuft auf deinem eigenen Rechner. | [`access/`](access), [`daemon/ssh.go`](daemon/ssh.go) |
| **Open Source.** Der Code in diesem Repository läuft auf deinen Rechnern und ist unter Apache 2.0 offen. | [`LICENSE`](LICENSE) |

## Du setzt die Grenzen

Agenten, die einen Rechner erreichen, bekommen den Zugriff, den du für ihn festgelegt hast: **Read only**, **Workspace** (Änderungen nur in den Ordnern, die du wählst) oder **Full access**. Auf jeder Stufe stoppen Regeln, was niemals geschehen soll:

- **Befehle:** Blockiere riskante, etwa das Löschen einer Festplatte oder das Umschreiben der Git-Historie. Der Agent erfährt, warum, und was er stattdessen tun soll.
- **Dateien:** Hindere Agenten daran, Geheimnisse wie `.env` und `~/.ssh` zu lesen oder zu ändern, oder lass sie eine Datei lesen, aber nicht ändern.

Jedes Konto startet mit eingebauten Regeln; ändere sie in der Console unter [Machines → Rules](https://console.openmachine.app/machines?view=rules). Jeder Rechner signiert, was er aufzeichnet, und sendet es an [Logs](https://openmachine.app/docs/features/logs).
[Wie Regeln funktionieren](https://openmachine.app/docs/features/rules) ·
[Was sie nicht garantieren](SECURITY.md)

## Was in diesem Repository steckt

| Teil | Quellcode | Aufgabe |
| --- | --- | --- |
| `om` | [`cmd/om`](cmd/om), [`daemon/`](daemon), [`headless/`](headless) | Das Programm auf jedem Rechner. Tritt dem privaten Netzwerk bei, stellt OM SSH bereit, verwahrt Gedächtnis und Skills, prüft Regeln und zeichnet Logs auf; unter Linux installiert und aktualisiert es sich auch selbst. Siehe [docs/om.md](docs/om.md). |
| Geräteidentität | [`device/`](device) | Der Schlüssel dieses Rechners, An- und Abmeldung, seine Berechtigung und das Bundle, das er ausführt. Siehe [docs/device.md](docs/device.md). |
| Core | [`access/`](access) | Startet jede Sitzung mit dem Zugriff, den du gewählt hast. |
| Netzwerkbibliothek | [`connector/`](connector) | Verbindet ein Gerät mit dem privaten Netzwerk; ein eigenes Go-Modul. |

## Mitwirken

Wie du eine Änderung einreichst, steht in [CONTRIBUTING.md](CONTRIBUTING.md). Fragen stellst du auf [Discord](https://discord.gg/TAxEWV7fgZ).

Danke an alle, die zu OpenMachine beitragen.

<a href="https://github.com/OpenMachineLabs/openmachine/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=OpenMachineLabs/openmachine&amp;max=1000&amp;columns=12" alt="Mitwirkende an OpenMachine" />
</a>

## Lizenz

Copyright 2026 Open Machine Technologies, Inc. Lizenziert unter [Apache-2.0](LICENSE).

Diese Seite ist aus dem englischen [README](README.md) übersetzt; wo sie abweichen, gilt die englische Fassung.
