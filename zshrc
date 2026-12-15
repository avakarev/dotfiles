# zmodload zsh/zprof # uncomment to profile loading time

# Check the default zshrc template at ~/.zsh/ohmyzsh/templates/zshrc.zsh-template

# No repeated entries in the completion search path, which `brew shellenv`
# and a FPATH inherited from the parent shell would otherwise add.
typeset -U fpath

# Exports (shared with bash) come first, so oh-my-zsh and its compinit see
# the whole environment and PATH: Homebrew, nvm, ~/.config/shell/local.
if [ -e "$HOME/.shell/exports" ]; then
  source "$HOME/.shell/exports"
fi

# Completion search path. oh-my-zsh runs compinit, so fpath must be complete
# before it's sourced. Homebrew's site-functions are already there, added by
# `brew shellenv` in exports. oh-my-zsh rebuilds its dump
# ($ZSH_CACHE_DIR/.zcompdump-*) when fpath changes.
if [[ -d $HOME/.zsh/completions/src ]]; then
  fpath=($HOME/.zsh/completions/src $fpath)
fi

# Path to your oh-my-zsh installation
export ZSH=$HOME/.zsh/ohmyzsh

# Disable automatic upgrades: oh-my-zsh is a submodule, updated with
# `git submodule update --remote zsh/ohmyzsh` (`git sp` updates all of them)
zstyle ':omz:update' mode disabled

# No oh-my-zsh plugins (they're in ~/.zsh/ohmyzsh/plugins/). Its nvm plugin
# would also clash with ~/.shell/exports.d/nvm, which sets nvm up for both
# shells.
plugins=()

# oh-my-zsh is missing until `make init` fetches the submodules. Without it
# zsh still gets completion, but keeps its default prompt.
if [[ -r $ZSH/oh-my-zsh.sh ]]; then
  source "$ZSH/oh-my-zsh.sh"

  # My custom theme. It needs oh-my-zsh ($FG, git_prompt_info), so it's only
  # loaded with it. Skipped where TERM=dumb (MacVim's :shell, Emacs and its
  # TRAMP), which can't show its colors and expect a plain prompt.
  if [[ $TERM != dumb && -r $HOME/.zsh/custom.zsh-theme ]]; then
    source "$HOME/.zsh/custom.zsh-theme"
  fi
else
  autoload -Uz compinit && compinit
fi

# Add aliases (shared with bash). After oh-my-zsh, so they win over its own.
if [ -e "$HOME/.shell/aliases" ]; then
  source "$HOME/.shell/aliases"
fi

# zprof # uncomment to profile loading time
