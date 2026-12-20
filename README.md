# rex-daytona

Persistent cloud Linux dev boxes over plain ssh, for coding agents like Claude Code and Codex. Powered by [Daytona](https://www.daytona.com); each box also shows up in [Rex](https://www.superlogical.com/rex). Website: [rbox-dev.pages.dev](https://rbox-dev.pages.dev).

<p align="center">
  <img src="assets/demo.gif" width="760" alt="Terminal demo: rbox new work drops into a shell on the new box; then rbox pause work, rbox ls, and rbox work wakes it and reconnects" />
</p>

`rbox new` starts a Linux box and drops you into a shell. Leave an agent working there while your laptop sleeps. Pause the box to stop compute charges (about $0.40/mo paused); connecting again wakes it with your processes intact. Each box is a normal ssh host (`ssh work.rbox`), and if you use Rex, it is a Rex host too.

## Install

Requires macOS or Linux and a [Daytona](https://www.daytona.com) v2 API key (`DAYTONA_API_KEY`). Rex is optional.

```sh
curl -fsSL https://raw.githubusercontent.com/wilbeibi/rex-daytona/main/install.sh | sh
export DAYTONA_API_KEY=...   # or put DAYTONA_API_KEY=... in ~/.config/env.conf
rbox new
```

The script downloads a prebuilt binary, verifies its checksum, installs it to `~/.local/bin/rex-daytona`, and links `~/.local/bin/rbox` to it. If another program already owns `rbox`, the script leaves it alone; use `rex-daytona` in its place. The first `rbox new` adds one `Include` line to `~/.ssh/config`.

<details>
<summary>Or build from source</summary>

Requires Go 1.27.5+.

```sh
git clone https://github.com/wilbeibi/rex-daytona && cd rex-daytona
make install                 # builds ~/.local/bin/rex-daytona and links rbox to it
```

</details>

## Usage

```sh
rbox                      # go to your box; with none, offers to create one
rbox new [name]           # create a box and go to it (named like brisk-otter if omitted)
rbox work                 # go to work, waking it if paused
rbox work make test       # run a command there; exits with its status
rbox ls [name]            # list boxes, or show one in detail
rbox share work 3000      # print an expiring URL for port 3000 (--public for no login)
rbox pause work           # freeze RAM & disk, stop compute billing
rbox fork work [new]      # copy disk + live memory into a new box and go to it
rbox rm work              # delete permanently (asks first; --yes for scripts)
```

In Rex and ssh, the box `work` is the host `work.rbox`: open it in Rex or run `ssh work.rbox`, and a paused box wakes on connect. `rbox new`, `rbox`, and `rbox fork` open a shell only at a terminal; with `--json` or in a script they print the result instead. For new boxes with Claude Code, Codex, Node 22, `uv`, `git`, `ripgrep`, `tmux`, and Rex preinstalled, run `rbox template build` once; later `rbox new` runs use it automatically.

Run `rbox <command> --help` for flags.

## Defaults & cost

A running box costs from about **$0.07/hr**. Daytona bills the guaranteed 0.5 core (1 vCPU) and 1 GiB RAM as a minimum, plus what the box uses above that. A default box can use up to 16 cores and 32 GiB, about $2.13/hr at full load; `rbox ls NAME` shows the limits of yours. A paused box costs about **$0.40/mo** (2 GiB RAM + 8 GiB files). Figures use on-demand [list prices](https://daytona.com/pricing) at 2026-12-19.

| Setting | Default | Note |
|---|---|---|
| Size | 0.5-16 cores, 1-32 GiB RAM | Guaranteed minimum and limit. `--cpu` and `--memory` raise the minimum (1 core is 2 vCPUs). `--cpu-max 2 --memory-max 4` caps a box at about $0.27/hr. |
| Region | `earth` | Cheapest ([1.0x](https://daytona.com/docs/regions)); pass `--region us` (1.15x) to stay in the US. |
| Lifetime | `24h` (`--timeout`) | Pauses 24h after the last wake; the next connection wakes it. |
| Idle | Off (`--idle`) | Leaves background agents running (opt in with `--idle 15m`). |
| Storage | ~$0.08/GiB-mo | First 5 GiB free; `rm --yes` stops sandbox billing (a built template image stays billed). |

## Security

Protect `DAYTONA_API_KEY` — it reaches every sandbox in your project. `rex-daytona` stores 15m SSH-only tokens (`~/.ssh/rex-daytona.d/*.auth`, `0600`) and only modifies boxes and Rex hosts it created (`managed-by=rex-daytona`, `ssh://*.rbox`).

<details>
<summary>How it works & benchmarks</summary>

### Self-renewing SSH

The first `rbox new` adds one `Include` line to `~/.ssh/config`, and each box gets a per-host entry in `~/.ssh/rex-daytona.d/` that refreshes your 15-minute SSH token before each connection. Open sessions stay alive after a token expires; if renewal ever fails, SSH reports `run-rbox-<name>.invalid` (run `rbox <name>` to see why and rewrite the entry).

### Measured latency & pause (2026-12-19, `us-east-iad-2`)

| Check | Running | Paused (wakes on connect) |
|---|---:|---:|
| `ssh <host> true` | 1.8 s | 2.9 s |
| `rex -S <host> ls` | 2.2 s | 2.9 s |

A process holding 200 MB of RAM survived a 30-second pause with the same PID and resumed where it stopped. In a separate US test with `--region earth`, the box landed in Frankfurt (~2.4 s SSH).

</details>

<details>
<summary>Rex command-palette picker (experimental)</summary>

Adds a `Boxes...` picker (`cmd+shift+d`) via [lua/rex_daytona.lua](lua/rex_daytona.lua). Paste into your coding agent:

```text
Wire lua/rex_daytona.lua from github.com/wilbeibi/rex-daytona into ~/.config/rex/init.lua with bin set to ~/.local/bin/rex-daytona and key set to "cmd+shift+d".
```

Opens and lists sandboxes; opening a sandbox from the picker is not yet tested end-to-end in the Rex app.

</details>

## License

MIT. See [LICENSE](LICENSE). Unofficial project, not affiliated with Superlogical or Daytona.
