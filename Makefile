noop:
	@echo "Nothing to do, choose target to run"
.PHONY: noop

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
	shell \
	bin \
	tmux.conf

link: $(addprefix $(HOME)/.,$(LINKS))
.PHONY: link

# Links ~/.<name> to <name> in this checkout:
# - a link that's already right is left alone;
# - another symlink (e.g. to an old checkout) is replaced; -n keeps ln from
#   creating the new link inside the directory an old one points to;
# - a real file or directory (e.g. the distro's default ~/.bashrc) is moved
#   to ~/.<name>.bak first, or, if that exists too, nothing is touched and
#   make stops.
# FORCE makes make run this every time: it would otherwise compare the
# timestamps and skip a real file newer than the one in this checkout.
$(HOME)/.%: ./% FORCE
	@src="$(abspath $<)"; \
	if [ -L "$@" ] && [ "$$(readlink "$@")" = "$$src" ]; then \
		exit 0; \
	fi; \
	if [ -e "$@" ] && [ ! -L "$@" ]; then \
		if [ -e "$@.bak" ] || [ -L "$@.bak" ]; then \
			echo "$@ isn't a symlink and $@.bak exists; move one of them away and rerun" >&2; \
			exit 1; \
		fi; \
		mv "$@" "$@.bak" || exit 1; \
		echo "moved $@ to $@.bak"; \
	fi; \
	ln -sfn "$$src" "$@" && echo "linked $@ -> $$src"

FORCE:
.PHONY: FORCE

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
