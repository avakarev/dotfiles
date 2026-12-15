# A login shell (macOS Terminal, ssh) reads this file instead of ~/.bashrc,
# so load ~/.bashrc, which has the whole setup.
if [ -r "$HOME/.bashrc" ]; then
    source "$HOME/.bashrc"
fi
