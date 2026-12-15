# avakarev's dotfiles and other configuration files

Works on macOS 27+, Ubuntu 24.04+ and Debian 13+ (desktop or headless), with
either zsh or bash as the login shell. Homebrew is used when present but isn't
required.

## Installation

Download components included as git submodules:

    make init

Make sym-links to home directory. Existing files that aren't symlinks, such
as the distro's default `~/.bashrc`, are moved to `~/.<name>.bak` first:

    make link

Set default shell to zsh (optional, bash works too):

    chsh -s $(which zsh)

Build the Go helpers into `bin/` (linked as `~/.bin`, which is on `PATH`):

    make -C src

Put machine-specific settings and secrets (aliases, exports, tokens) in
`~/.config/shell/local`, outside this repo. Both shells source it from
`~/.shell/exports` if it exists:

    mkdir -p ~/.config/shell && touch ~/.config/shell/local && chmod 600 ~/.config/shell/local

Show which of the tools these dotfiles use are installed, and their versions
(`~/.shell/scripts` is on `PATH` once linked):

    printtools
