# Load
#   ~/.bash/exports  apply some environment vars: like EDITOR, PATH and so
#   ~/.bash/aliases  apply command aliases
#   ~/.bash/prompt   customize bash command prompt
#   ~/.bash/colors   add custom coloring in terminal
for file in exports aliases prompt colors; do
    file="$HOME/.bash/$file"
    if [ -e "$file" ]; then
        source "$file"
    fi
done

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
