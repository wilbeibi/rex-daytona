# rex-daytona

Cloud Linux boxes for [Rex](https://www.superlogical.com/rex), powered by [Daytona](https://www.daytona.com).

<p align="center">
  <img src="assets/demo.gif" width="760" alt="Terminal demo creating a cloud box named work, pausing it, listing it, and waking it on reconnect" />
</p>

Start a Linux dev box on [Daytona](https://www.daytona.com) and add it to Rex with one command. Pause it to stop compute charges, then resume it from Rex with your processes intact.

## Install

Requires macOS or Linux and a [Daytona](https://www.daytona.com) v2 API key (`DAYTONA_API_KEY`).

```sh
curl -fsSL https://raw.githubusercontent.com/wilbeibi/rex-daytona/main/install.sh | sh
export DAYTONA_API_KEY=...   # or put DAYTONA_API_KEY=... in ~/.config/env.conf
rex-daytona init-ssh         # adds one Include line to ~/.ssh/config
```

The script downloads a prebuilt binary, verifies its checksum, and installs it to `~/.local/bin/rex-daytona`.

<details>
<summary>Or build from source</summary>

Requires Go 1.27.5+.

```sh
git clone https://github.com/wilbeibi/rex-daytona && cd rex-daytona
make install                 # builds and installs to ~/.local/bin/rex-daytona
```

</details>

## Usage

```sh
rex-daytona up work              # create, wake, or reconnect -> Rex host "daytona-work"
rex-daytona pause work           # freeze RAM & disk, stop compute billing
rex-daytona ls                   # list boxes and states
rex-daytona fork work experiment # clone disk + live memory into a new box
rex-daytona preview work 3000    # share port 3000 with an expiring URL (--public for no auth)
rex-daytona rm work --yes        # delete permanently (omit --yes for dry run)
```

Open `daytona-work` in Rex (or `ssh daytona-work`). For new boxes with Claude Code, Codex, Node 22, `uv`, `git`, `ripgrep`, `tmux`, and Rex preinstalled, run `rex-daytona template build` once — future `up` runs use it automatically.

Run `rex-daytona <command> --help` for flags.

## Defaults & cost

About **$0.08/hr** running (1 vCPU, 2 GiB RAM) and **$0.40/mo** paused (2 GiB RAM + 8 GiB files) at 2026-12-19 [list prices](https://daytona.com/pricing).

| Setting | Default | Note |
|---|---|---|
| Size | 1 vCPU, 2 GiB (`--cpu`, `--memory`) | For a bigger box: `rex-daytona up big --cpu 4 --memory 8`. The running rate scales with both. |
| Region | `earth` | Cheapest ([1.0x](https://daytona.com/docs/regions)); pass `--region us` (1.15x) to stay in the US. |
| Lifetime | `24h` (`--timeout`) | Pauses 24h after the last wake; the next connection wakes it. |
| Idle | Off (`--idle`) | Leaves background agents running (opt in with `--idle 15m`). |
| Storage | ~$0.08/GiB-mo | First 5 GiB free; `rm --yes` stops sandbox billing (a built template image stays billed). |

## Security

Protect `DAYTONA_API_KEY` — it reaches every sandbox in your project. `rex-daytona` stores 15m SSH-only tokens (`~/.ssh/rex-daytona.d/*.auth`, `0600`) and only modifies boxes and Rex hosts it created (`managed-by=rex-daytona`, `ssh://daytona-*`).

<details>
<summary>How it works & benchmarks</summary>

### Self-renewing SSH

`rex-daytona init-ssh` adds one `Include` line to `~/.ssh/config`, and `up` writes a per-host entry in `~/.ssh/rex-daytona.d/` that refreshes your 15-minute SSH token before each connection. Open sessions stay alive after a token expires; if renewal ever fails, SSH reports `run-rex-daytona-up-<name>.invalid` (run `rex-daytona up <name>` to see why).

### Measured latency & pause (2026-12-19, `us-east-iad-2`)

| Check | Running | Paused (wakes on connect) |
|---|---:|---:|
| `ssh <host> true` | 1.8 s | 2.9 s |
| `rex -S <host> ls` | 2.2 s | 2.9 s |

A process holding 200 MB of RAM survived a 30-second pause with the same PID and resumed where it stopped. In a separate US test with `--region earth`, the box landed in Frankfurt (~2.4 s SSH).

</details>

<details>
<summary>Rex command-palette picker (experimental)</summary>

Adds a `Daytona Sandboxes...` picker (`cmd+shift+d`) via [lua/rex_daytona.lua](lua/rex_daytona.lua). Paste into your coding agent:

```text
Wire lua/rex_daytona.lua from github.com/wilbeibi/rex-daytona into ~/.config/rex/init.lua with bin set to ~/.local/bin/rex-daytona and key set to "cmd+shift+d".
```

Opens and lists sandboxes; opening a sandbox from the picker is not yet tested end-to-end in the Rex app.

</details>

## License

MIT. See [LICENSE](LICENSE). Unofficial project, not affiliated with Superlogical or Daytona.
