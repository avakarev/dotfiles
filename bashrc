# Load
#   ~/.shell/exports  environment vars like EDITOR, PATH (shared with zsh)
#   ~/.shell/aliases  command aliases (shared with zsh)
#   ~/.bash/prompt    bash command prompt
#   ~/.bash/colors    custom coloring in terminal
for file in .shell/exports .shell/aliases .bash/prompt .bash/colors; do
    file="$HOME/$file"
    if [ -e "$file" ]; then
        source "$file"
    fi
done

# History, interactive shells only. This ~/.bashrc replaces the distro's,
# which sets some of these; zsh gets the same from oh-my-zsh.
#   histappend    always add to ~/.bash_history on exit. Without it, a shell
#                 that ran more than HISTSIZE commands rewrites the file
#                 with its own list, dropping what other shells added.
#   ignoreboth    skip commands starting with a space, and repeats in a row
#   HISTSIZE      commands kept in memory, HISTFILESIZE in the file; both
#                 are 500 by default, and the file is cut to it on exit
case $- in
*i*)
    shopt -s histappend
    HISTCONTROL=ignoreboth
    HISTSIZE=50000
    HISTFILESIZE=50000
    ;;
esac

# Programmable completion from the bash-completion package, interactive shells
# only. Runs after exports so $HOMEBREW_PREFIX is known.
#   Debian/Ubuntu: apt install bash-completion
#   Homebrew:      brew install bash-completion@2
# The profile.d wrappers skip themselves when completion is already loaded
# (e.g. by /etc/profile in Debian login shells) or bash is older than 4.2.
# macOS /bin/bash 3.2 can only use the 1.x formula: brew install bash-completion
case $- in
*i*)
    for file in \
        /etc/profile.d/bash_completion.sh \
        "${HOMEBREW_PREFIX:-/nonexistent}/etc/profile.d/bash_completion.sh"
    do
        if [ -r "$file" ]; then
            source "$file"
        fi
    done
    file="${HOMEBREW_PREFIX:-/nonexistent}/etc/bash_completion"
    if [ -z "$BASH_COMPLETION_VERSINFO" ] && [ -r "$file" ]; then
        source "$file"
    fi
    ;;
esac
unset file
