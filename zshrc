# zmodload zsh/zprof # uncomment to profile loading time

# Check the default zshrc template at ~/.zsh/ohmyzsh/templates/zshrc.zsh-template

# Completion search path. oh-my-zsh runs compinit, so fpath must be complete
# before it's sourced. Homebrew's site-functions are added here because
# `brew shellenv` (in ~/.shell/exports) only runs after oh-my-zsh.
# oh-my-zsh rebuilds its dump ($ZSH_CACHE_DIR/.zcompdump-*) when fpath changes.
typeset -U fpath
for dir in \
  /opt/homebrew/share/zsh/site-functions \
  /home/linuxbrew/.linuxbrew/share/zsh/site-functions \
  $HOME/.zsh/completions/src
do
  [[ -d $dir ]] && fpath=($dir $fpath)
done
unset dir

# Path to your oh-my-zsh installation
export ZSH=$HOME/.zsh/ohmyzsh

# Disable automatic upgrades: oh-my-zsh is a submodule, updated with
# `git submodule update --remote zsh/ohmyzsh` (`git sp` updates all of them)
zstyle ':omz:update' mode disabled

# No oh-my-zsh plugins (they're in ~/.zsh/ohmyzsh/plugins/). Its nvm plugin
# would also clash with ~/.shell/exports.d/nvm, which sets nvm up for both
# shells.
plugins=()

source "$ZSH/oh-my-zsh.sh"

# My custom theme. Skipped where TERM=dumb (MacVim's :shell, Emacs and its
# TRAMP), which can't show its colors and expect a plain prompt.
if [ "$TERM" != "dumb" ]; then
  source "$HOME/.zsh/custom.zsh-theme"
fi

# Apply exports (shared with bash)
if [ -e "$HOME/.shell/exports" ]; then
  source "$HOME/.shell/exports"
fi

# Add aliases (shared with bash)
if [ -e "$HOME/.shell/aliases" ]; then
  source "$HOME/.shell/aliases"
fi

# zprof # uncomment to profile loading time
