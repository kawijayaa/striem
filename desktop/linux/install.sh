#!/bin/sh
# Installs a built striem-desktop for the current user, with its menu entry
# and file types: linux/install.sh <striem-desktop>
# linux/install.sh --remove takes them away again.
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
	install -Dm644 "$from/../../web/public/icon.svg" "$icon"
	# The menu may not search ~/.local/bin.
	mkdir -p "$(dirname "$entry")"
	sed "s|^Exec=striem-desktop|Exec=\"$bin/striem-desktop\"|" "$from/$id.desktop" > "$entry"
	;;
esac
mkdir -p "$data/mime/packages" "$data/applications"
update-mime-database "$data/mime"
update-desktop-database "$data/applications"
