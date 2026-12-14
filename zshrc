# zmodload zsh/zprof # uncoment to profile loading time

# Check the default zshrc template at ~/.zsh/ohmyzsh/templates/zshrc.zsh-template

# Completion search path. oh-my-zsh runs compinit, so fpath must be complete
# before it's sourced. Homebrew's site-functions are added here because
# `brew shellenv` (in ~/.bash/exports) only runs after oh-my-zsh.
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

# Load plugins from ~/.zsh/ohmyzsh/plugins/
# plugins=(
  # aws
  # command-not-found
  # docker
  # docker-compose
  # helm
  # kubectl
  # kubectx
  # nvm
# )

source $ZSH/oh-my-zsh.sh

# My custom theme
if [ "$TERM" != "dumb" ]; then # not a MacVim
  source "$HOME/.zsh/avakarev.zsh-theme"
fi

# Apply exports
if [ -e $HOME/.bash/exports ]; then
  source $HOME/.bash/exports
fi

# Add aliases
if [ -e $HOME/.bash/aliases ]; then
  source $HOME/.bash/aliases
fi

# Disable autocorrect where zsh does suggest bullshit
if [ -f $HOME/.zsh/zsh_nocorrect ]; then
  while read -r COMMAND; do
    alias $COMMAND="nocorrect $COMMAND"
  done < $HOME/.zsh/zsh_nocorrect
fi

# zprof # uncoment to profile loading time
