# avakarev's dotfiles and other configuration files

Works on macOS 27+, Ubuntu 24.04+ and Debian 13+ (desktop or headless), with
either zsh or bash as the login shell. Homebrew is used when present but isn't
required.

## Installation

Download components included as git submodules:

    make init

Make sym-links to home directory:

    make link

Set default shell to zsh (optional, bash works too):

    chsh -s $(which zsh)

Build the Go helpers into `bin/` (linked as `~/.bin`, which is on `PATH`):

    make -C src

Show which of the tools these dotfiles use are installed, and their versions
(`~/.bash/scripts` is on `PATH` once linked):

    printtools
