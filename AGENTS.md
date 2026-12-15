# AGENTS.md

Context for coding agents working in this repo. Installation steps for humans
are in `README.md`.

## Target environments

The same checkout is used on different kinds of machines:

- macOS (Apple Silicon, Homebrew at `/opt/homebrew`)
- Linux desktop (e.g. Ubuntu with a GUI)
- headless Linux servers (e.g. Debian, often over SSH)

Minimum supported versions, and what they ship by default:

| OS | bash | zsh | git | ls |
| --- | --- | --- | --- | --- |
| macOS 27 | 3.2 (`/bin/bash`) | 5.9 | Apple Git (Xcode CLT) | BSD |
| Ubuntu 24.04 | 5.2 | 5.9 | 2.43 | GNU |
| Debian 13 | 5.2 | 5.9 | 2.47 | GNU |

So shared shell code must run on bash 3.2 (no associative arrays, `mapfile`,
`${var,,}` or `[[ -v ]]`), and `gitconfig` may only use options git 2.43
understands.

Assume as little as possible about the machine:

- **Shell can be zsh or bash.** Some machines link and load `zshrc`, others
  only `bashrc`/`bash_profile`. Both entry points must work on their own.
- **Homebrew is optional.** It may be missing entirely, or be Linuxbrew at
  `/home/linuxbrew/.linuxbrew`. Never call `brew` unguarded.
- **Tools are optional.** Guard anything that depends on a tool, directory or
  GUI (`[ -d ... ]`, `command -v ... >/dev/null`), and skip it silently when
  it's missing. A fresh Debian box with only bash and git must start a clean
  shell with no errors.
- **No secrets.** This repo is public. Machine-specific or secret settings
  (tokens, work credentials, paths that only exist on one machine) live
  outside of it, in `${XDG_CONFIG_HOME:-~/.config}/shell/local`, which
  `shell/exports` sources (if it exists) right before the PATH dedupe.

## How the shell config loads

```
zsh:   ~/.zshrc -> ~/.shell/exports                     (shared with bash)
                 -> oh-my-zsh + zsh/custom.zsh-theme
                 -> ~/.shell/aliases                    (shared with bash)

bash:  ~/.bash_profile -> ~/.bashrc
                 -> ~/.shell/exports, ~/.shell/aliases  (shared with zsh)
                 -> ~/.bash/prompt                      (bash only)

~/.shell/exports -> ~/.shell/exports.d/nvm              (after Homebrew)
                 -> ~/.config/shell/local               (optional, not in this repo)
                 -> ~/.shell/exports.d/path-dedupe      (last)
```

Everything sourced from `shell/` (`exports` for the environment and `PATH`,
the files in `exports.d/` it sources, `aliases` for aliases and small
functions) runs in **both** shells, so it must stay valid in bash 3.2 and
zsh: no zsh-only syntax (`typeset -U`, `${(u)...}`, glob qualifiers) and no
bash-only features without a guard. Shell-specific code goes in `zshrc` and
`zsh/`, or `bashrc` and `bash/`.

`shell/exports.d/` holds larger self-contained chunks of `exports`, each
sourced explicitly from `exports` at the point where it has to run. They run
in the user's shell, so they must clean up their helper functions and
variables (`unset -f`, `unset`).

In zsh, oh-my-zsh runs `compinit`, so `fpath` has to be complete before
`zshrc` sources it. That's why `zshrc` sources `exports` (and with it
`brew shellenv`) before oh-my-zsh, and `aliases` after it, so the shared
aliases win over oh-my-zsh's.

## Layout

| Path | Purpose |
| --- | --- |
| `Makefile` | `make link` symlinks every entry in `LINKS` to `~/.<name>`, moving a real file or directory there to `~/.<name>.bak` |
| `zshrc`, `zsh/` | zsh entry point, theme; `zsh/ohmyzsh` and `zsh/completions` are submodules |
| `bashrc`, `bash_profile`, `bash/` | bash entry points, prompt |
| `shell/` | sourced by both shells: `exports`, `aliases` |
| `shell/exports.d/` | parts of `exports` kept in their own file: `nvm` (default Node on `PATH`, nvm loaded on first use), `path-dedupe` (drops repeated `PATH`/`INFOPATH` entries) |
| `shell/scripts/` | shell scripts, on `PATH` as `~/.shell/scripts` (e.g. `printtools` lists installed tool versions) |
| `src/go/cmd/<name>` | Go helpers (`make -C src`, test with `make -C src test`, lint with `make -C src/go lint`); shared code in `src/go/internal/` |
| `bin/` | build output for the Go helpers, git-ignored, on `PATH` as `~/.bin` |
| `gitconfig`, `gitignore-global`, `gitattributes-global` | global git config |
| `ignore` | global ignore file for ripgrep (`~/.ignore`) |
| `ripgreprc` | default ripgrep flags (`~/.ripgreprc`, read through `RIPGREP_CONFIG_PATH`) |
| `tmux.conf` | tmux config |
| `ssh-config-example` | reference copy, not linked |

New dotfiles that should land in `~` must be added to `LINKS` in `Makefile`.

## Checking changes

Start each shell from a minimal environment so nothing leaks in from the
current session, and make sure it exits without errors:

    env -i HOME="$HOME" TERM=xterm-256color PATH=/usr/bin:/bin zsh -i -c exit
    env -i HOME="$HOME" TERM=xterm-256color PATH=/usr/bin:/bin bash -l -i -c exit

To test a machine without Homebrew or extra tools, try the bash setup in a
plain Debian container:

    docker run --rm -it -v "$PWD":/root/dotfiles -w /root/dotfiles debian \
      bash -c 'apt-get update -qq && apt-get install -y -qq make git >/dev/null &&
               make link && bash -l -i -c exit'
