# That's how to replace current shell with zsh
# chsh -s $(which zsh)

# Runs as an anonymous function, so the helper variables stay local to it
# and only the PROMPT/RPROMPT/ZSH_THEME_* settings are left behind.
() {
    # Prompt escapes are expanded by zsh itself, without starting a process:
    # %~ is the current dir with ~ for $HOME (and safe with "%" in dir names),
    # %D{...} the current date/time in strftime format, %m the short host name.
    local current_dir='%~'
    local git_info='$(git_prompt_info)'
    local datetime='%D{%d %b %H:%M:%S}'
    local prompt_char='○ $:>'

    # ~/.hostname overrides the host name shown in the prompt. It's read with
    # the `read` builtin; "%" is doubled so the prompt shows it literally.
    # read fails on a last line without a newline, but still sets the value.
    local host_name=
    [[ -r $HOME/.hostname ]] && read -r host_name <"$HOME/.hostname"
    if [[ -n $host_name ]]; then
        host_name=${host_name//\%/%%}
    else
        host_name='%m'
    fi

    # print all colors with `spectrum_ls`
    RPROMPT="${git_info}"
    PROMPT="%{$FG[244]%}╭─%{$FG[146]%}%n%{$reset_color%} %{$FG[238]%}at%{$reset_color%} %{$FG[110]%}${host_name}%{$reset_color%} %{$FG[238]%}in%{$reset_color%} %{$FG[244]%}[${current_dir}]%{$reset_color%} %{$FG[238]%}${datetime}%{$reset_color%}
%{$FG[244]%}╰─%{$FG[244]%}${prompt_char} %{$reset_color%}"
}

ZSH_THEME_GIT_PROMPT_PREFIX="%{$FG[238]%}on%{$reset_color%} %{$FG[244]%}"
ZSH_THEME_GIT_PROMPT_SUFFIX="%{$reset_color%}"
ZSH_THEME_GIT_PROMPT_DIRTY="%{$FG[202]%}✘✘✘"
ZSH_THEME_GIT_PROMPT_CLEAN="%{$FG[040]%}✔"
