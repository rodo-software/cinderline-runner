#!/bin/sh
set -eu

BASE="${CINDERLINE_DOWNLOAD_URL:-https://github.com/rodo-software/cinderline-runner/releases/latest/download}"

case "$(uname -s)" in
Linux)  OS=linux  ;;
Darwin) OS=darwin ;;
*)
	echo "Unsupported OS: $(uname -s); expected Linux or Darwin" >&2
	exit 1
	;;
esac

case "$(uname -m)" in
x86_64|amd64)  ARCH=amd64 ;;
arm64|aarch64) ARCH=arm64 ;;
*)
	echo "Unsupported architecture: $(uname -m); expected x86_64, amd64, arm64 or aarch64" >&2
	exit 1
	;;
esac

FILE="cinderline_${OS}_${ARCH}.tar.gz"

# Not named TMPDIR: that is exported on macOS, and the binary finds the socket of
# a daemon from before CLR-523 under it.
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

# Gives up on a download that stalls for a minute, not on a slow one.
download() {
	curl -fsSL --connect-timeout 30 --speed-limit 1000 --speed-time 60 -o "$WORK/$1" "$BASE/$1"
}
download "$FILE"
download checksums.txt

EXPECTED=$(awk '$2 == "'"$FILE"'" { print $1 }' "$WORK/checksums.txt")

if [ -z "$EXPECTED" ]; then
	echo "checksum: no checksum found for $FILE in checksums.txt; refusing to install" >&2
	exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
	ACTUAL=$(sha256sum "$WORK/$FILE" | awk '{print $1}')
else
	ACTUAL=$(shasum -a 256 "$WORK/$FILE" | awk '{print $1}')
fi

if [ "$ACTUAL" != "$EXPECTED" ]; then
	echo "checksum mismatch for $FILE: refusing to install" >&2
	exit 1
fi

# cinderline update sets the folder: the one of the binary it replaces.
DIR="${CINDERLINE_INSTALL_DIR:-$HOME/.local/bin}"

tar -xzf "$WORK/$FILE" -C "$WORK"
mkdir -p "$DIR"
cp "$WORK/cinderline" "$DIR/.cinderline.tmp"
chmod 755 "$DIR/.cinderline.tmp"
mv "$DIR/.cinderline.tmp" "$DIR/cinderline"

echo "Installed cinderline to $DIR/cinderline"

# An update leaves the PATH as it is.
[ -n "${CINDERLINE_INSTALL_DIR:-}" ] && exit 0

LINE='export PATH="$HOME/.local/bin:$PATH"'
KNOWN=1 # a new terminal knows the cinderline command

case ":${PATH:-}:" in
*:"$HOME/.local/bin":*) ;;
*)
	case "${SHELL:-}" in
	*/zsh) PROFILE="$HOME/.zshrc" ;;
	*/bash)
		PROFILE="$HOME/.bashrc"
		# Terminal.app starts login shells, which read ~/.bash_profile, not ~/.bashrc.
		[ "$OS" = darwin ] && PROFILE="$HOME/.bash_profile"
		;;
	*/fish|*/csh|*/tcsh|*/nu|*/elvish|*/xonsh|*/pwsh) PROFILE= ;;
	*) PROFILE="$HOME/.profile" ;;
	esac
	[ -n "${CINDERLINE_NO_MODIFY_PATH:-}" ] && PROFILE=

	if [ -n "$PROFILE" ] && grep -qsxF "$LINE" "$PROFILE"; then
		echo "$PROFILE already adds $HOME/.local/bin to your PATH; open a new terminal or run: . \"$PROFILE\""
	elif [ -n "$PROFILE" ] && { printf '\n# Added by the cinderline installer\n%s\n' "$LINE" >>"$PROFILE"; } 2>/dev/null; then
		echo "Added $HOME/.local/bin to your PATH in $PROFILE; open a new terminal or run: . \"$PROFILE\""
	else
		echo "Warning: $HOME/.local/bin is not in your PATH."
		echo "Add this line to your ~/.profile, ~/.bashrc or ~/.zshrc:"
		echo
		echo "  $LINE"
		KNOWN=
	fi
	;;
esac

# On macOS the line also starts the runner and opens its page, by the binary's
# full path, since this shell's PATH lacks it (decision 2026-11-30-mac-install-opens-page).
if [ "$OS" = darwin ]; then
	echo
	if "$DIR/cinderline" service install; then
		NEXT="cinderline web"
		n=0
		until "$DIR/cinderline" status >/dev/null 2>&1; do
			n=$((n + 1))
			if [ "$n" -gt 10 ]; then break; fi
			sleep 1
		done
		if [ "$n" -le 10 ] && "$DIR/cinderline" web; then NEXT=; fi
	else
		NEXT="cinderline service install, then: cinderline web"
	fi
	echo
	echo "Installed cinderline to $DIR/cinderline"
	if [ -z "$NEXT" ]; then
		echo "Its web page opened in your browser."
	else
		echo "Its web page did not open; in a new terminal, type: $NEXT"
	fi
	if [ -n "$KNOWN" ]; then echo "A new terminal knows the cinderline command."; fi
fi
echo
echo "To check the build provenance: gh attestation verify $FILE --repo rodo-software/cinderline-runner"
echo "(Download the archive first with: curl -fsSL -o \"$FILE\" \"$BASE/$FILE\")"
