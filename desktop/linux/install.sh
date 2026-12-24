#!/bin/sh
# Installs a built striem-desktop for the current user, with its menu entry
# and file types: linux/install.sh <striem-desktop>
# linux/install.sh --remove takes them away again. The AppImage does the same
# with itself when started with --install or --remove.
set -eu
id=io.github.kawijayaa.Striem
from=$(cd "$(dirname "$0")" && pwd)
data=${XDG_DATA_HOME:-$HOME/.local/share}
bin=$HOME/.local/bin
entry=$data/applications/$id.desktop
types=$data/mime/packages/$id.xml
icon=$data/icons/hicolor/scalable/apps/$id.svg

case ${1:-} in
--remove) rm -f "$bin/striem-desktop" "$entry" "$types" "$icon" ;;
'') echo "usage: $0 <striem-desktop> | --remove" >&2; exit 2 ;;
*)
	install -Dm755 "$1" "$bin/striem-desktop"
	install -Dm644 "$from/$id.xml" "$types"
	svg=$from/$id.svg
	[ -f "$svg" ] || svg=$from/../../web/public/icon.svg
	install -Dm644 "$svg" "$icon"
	# The menu may not search ~/.local/bin.
	mkdir -p "$(dirname "$entry")"
	sed "s|^Exec=striem-desktop|Exec=\"$bin/striem-desktop\"|" "$from/$id.desktop" > "$entry"
	;;
esac
mkdir -p "$data/mime/packages" "$data/applications"
# Without these tools the menu still finds the entry, though maybe later.
if command -v update-mime-database >/dev/null; then update-mime-database "$data/mime"; fi
if command -v update-desktop-database >/dev/null; then update-desktop-database "$data/applications"; fi
