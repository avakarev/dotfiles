noop:
	@echo "Nothing to do, choose target to run"

LINKS = \
	gitconfig \
	gitignore-global \
	gitattributes-global \
	ignore \
	ripgreprc \
	zshrc \
	zsh \
	bashrc \
	bash_profile \
	bash \
	bin \
	tmux.conf

link: $(addprefix $(HOME)/.,$(LINKS))
.PHONY: link

# -n replaces an existing symlink to a directory (e.g. one pointing to an old
# checkout) instead of creating the new link inside that directory. A real
# directory can't be replaced by ln, so stop and let the user move it.
$(HOME)/.%: ./%
	@if [ -d "$@" ] && [ ! -L "$@" ]; then \
		echo "$@ is a directory, not a symlink; move it away and rerun" >&2; \
		exit 1; \
	fi
	ln -sfn $(abspath $<) $@

# Removes only the symlinks that point into this checkout, so real files and
# links to somewhere else are left alone.
clean:
	@for name in $(LINKS); do \
		dest="$(HOME)/.$$name"; \
		if [ -L "$$dest" ] && [ "$$(readlink "$$dest")" = "$(CURDIR)/$$name" ]; then \
			rm -f "$$dest" && echo "removed $$dest"; \
		elif [ -e "$$dest" ] || [ -L "$$dest" ]; then \
			echo "skipped $$dest (not a link to this checkout)"; \
		fi; \
	done
.PHONY: clean

init:
	git submodule update --init --depth 1
.PHONY: init
