<div align="center">

<picture><source media="(prefers-color-scheme: dark)" srcset="assets/openmachine-mark-dark.svg" /><img src="assets/openmachine-mark-light.svg" height="40" alt="" /></picture>

# OpenMachine

### すべての仕事が、あなたの AI を賢くする

OpenMachine は、あなたのすべての AI エージェントが共有する 1 つのメモリです。<br />
完全にローカル。コードと ML のために作られています。

<a href="https://openmachine.app/download"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-download-dark.svg" /><img src="assets/button-download-light.svg" height="36" alt="Download OpenMachine" /></picture></a>
<a href="https://console.openmachine.app"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/button-console-dark.svg" /><img src="assets/button-console-light.svg" height="36" alt="Open the Console" /></picture></a>

<a href="https://github.com/OpenMachineLabs/openmachine/releases/latest"><img src="https://img.shields.io/github/v/release/OpenMachineLabs/openmachine?style=flat-square&amp;color=141414&amp;label=release" alt="Latest release"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-43A047?style=flat-square" alt="Apache-2.0 License"></a>
<a href="https://discord.gg/TAxEWV7fgZ"><img src="https://img.shields.io/badge/Discord-Join-5865F2?style=flat-square&amp;logo=discord&amp;logoColor=white" alt="Join Discord"></a>
<a href="https://x.com/OpenMachineAI"><img src="https://img.shields.io/badge/X-Follow-181717?style=flat-square&amp;logo=x&amp;logoColor=white" alt="Follow on X"></a>

[English](README.md) · [简体中文](README.zh-CN.md) · 日本語 · [한국어](README.ko.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Deutsch](README.de.md) · [Français](README.fr.md)

</div>

<br />

<p align="center">
  <img src="assets/readme-hero.webp" width="1000" alt="Claude Code が om memory にある内容から始めて、gpu-01 と gpu-02 で vision-v5 をファインチューニングする。学んだことは om memory view に表示される。" />
</p>

<p align="center">Claude Code、Codex、Gemini CLI、GitHub Copilot、OpenCode と<a href="https://openmachine.app/docs/features/memory#the-agents">ほか 9 種</a>に対応。</p>

## 仕組み

| | できること |
| --- | --- |
| **[マシン](https://openmachine.app/docs/features/machines)** | すべてのマシンを 1 つのプライベートネットワークに。エージェントは各マシンに名前でアクセスします。 |
| **[メモリ](https://openmachine.app/docs/features/memory)** | すべての仕事が記憶されます。どのエージェントがどのマシンで学んだことも、すべてのエージェントが使えます。 |
| **[スキル](https://openmachine.app/docs/features/skills)** | うまくいったやり方はスキルになります。一度追加すれば、選んだすべてのマシンに届きます。 |
| **[チーム](https://openmachine.app/docs/features/teams)** | チームを招きましょう。マシン、スキル、メモリを共有し、誰に何を渡すかを選べます。 |

それぞれの動きは [openmachine.app](https://openmachine.app/#machines) で見られます。

Claude Code 自身のメモリ、claude-mem、Mem0 などとの比較：[比較](https://openmachine.app/docs/compare/memory-for-coding-agents)。

## クイックスタート

**1. マシンを追加する。** Apple シリコン搭載の Mac では、[アプリをダウンロード](https://openmachine.app/download/mac)してサインインします。Linux では、次のコマンドを実行し、表示されるサインインリンクを開きます：

```bash
curl -fsSL https://openmachine.app/install.sh | sh
```

**2. メモリをオンにする。** Mac アプリで Settings → General を開き、**Let AI tools remember what they learn** を選択します。Linux では：

```bash
om memory setup
```

ほかのマシンと共有するには、**Sync with my other machines** も選択するか、`om memory sync on` を実行します。

**3. いつもどおり作業する。** エージェントは、これまでの仕事で学んだことから各タスクを始め、新たに学んだことを残します。ほかのマシンには名前でアクセスします：

```bash
ssh gpu-01.om
```

`om memory view` で、エージェントが残したすべてを確認できます。そのほかは[ドキュメント](https://openmachine.app/docs)で説明しています。

## あなたの作業は、あなたのマシンに残る

それぞれの約束は、このリポジトリのコードで守られています。だから、ご自身で確かめられます。

| 約束 | コード |
| --- | --- |
| **ポート開放は不要。** マシン同士はプライベートに、エンドツーエンドで暗号化されてつながります。 | [`connector/`](connector) |
| **メモリはローカルに。** マシン間で直接同期されます。私たちが見ることはありません。 | [`daemon/internal/memory/`](daemon/internal/memory), [`daemon/internal/sharing/memory.go`](daemon/internal/sharing/memory.go) |
| **私たちのクラウドでは何も実行しません。** すべてのコマンドはあなた自身のマシンで実行されます。 | [`access/`](access), [`daemon/ssh.go`](daemon/ssh.go) |
| **オープンソース。** このリポジトリのコードがあなたのマシンで動き、Apache 2.0 で公開されています。 | [`LICENSE`](LICENSE) |

## 制限はあなたが決める

マシンにアクセスするエージェントには、そのマシンに設定したアクセス権が与えられます：**Read only**、**Workspace**（選んだフォルダ内でのみ変更できる）、または **Full access**。どのレベルでも、決してさせたくないことはルールが止めます：

- **コマンド：** ディスクの消去や Git 履歴の書き換えなど、危険なコマンドをブロックします。エージェントには理由と、代わりにすべきことが伝えられます。
- **ファイル：** `.env` や `~/.ssh` などの秘密情報をエージェントが読んだり変更したりできないようにします。読み取りだけを許して変更は禁じることもできます。

どのアカウントにも最初から組み込みのルールがあり、Console の [Machines → Rules](https://console.openmachine.app/machines?view=rules) で変更できます。各マシンは記録した内容に署名し、[Logs](https://openmachine.app/docs/features/logs) に送ります。
[ルールの仕組み](https://openmachine.app/docs/features/rules) ·
[ルールが保証しないこと](SECURITY.md)

## このリポジトリの中身

| 構成要素 | ソース | 役割 |
| --- | --- | --- |
| `om` | [`cmd/om`](cmd/om), [`daemon/`](daemon), [`headless/`](headless) | 各マシンで動くプログラム。プライベートネットワークに参加し、OM SSH を提供し、メモリとスキルを保持し、ルールを照合してログを記録します。Linux では自身のインストールと更新も行います。[docs/om.md](docs/om.md) を参照。 |
| デバイス ID | [`device/`](device) | このマシンの鍵、サインインとサインアウト、アクセス権、そして実行するバンドル。[docs/device.md](docs/device.md) を参照。 |
| Core | [`access/`](access) | 各セッションを、あなたが選んだアクセス権で開始します。 |
| ネットワークライブラリ | [`connector/`](connector) | 1 台のデバイスをプライベートネットワークに参加させます。独立した Go モジュールです。 |

## コントリビュート

変更を送るには [CONTRIBUTING.md](CONTRIBUTING.md) を参照してください。質問は [Discord](https://discord.gg/TAxEWV7fgZ) でどうぞ。

OpenMachine に貢献してくださるすべての方に感謝します。

<a href="https://github.com/OpenMachineLabs/openmachine/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=OpenMachineLabs/openmachine&amp;max=1000&amp;columns=12" alt="OpenMachine のコントリビューター" />
</a>

## ライセンス

Copyright 2026 Open Machine Technologies, Inc. [Apache-2.0](LICENSE) の下でライセンスされています。

このページは英語の [README](README.md) を翻訳したものです。内容が異なる場合は英語版が優先されます。
