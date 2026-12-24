#!/bin/sh
# Prints the licences of what the packages contain: the fonts, the
# interface's libraries and the Go modules of both systems' builds.
#   desktop/notices.sh   after npm ci in web/
set -eu
cd "$(dirname "$0")"
notice() { # name, files...
	printf '\n%s\n%s\n\n' "================ $1" "$(shift; cat "$@")"
}
echo "Striem contains the following software and fonts, under their own licences."
notice "Inter (font)" ../web/licenses/Inter-OFL.txt
notice "Iosevka (font)" ../web/licenses/Iosevka-OFL.txt
notice "Go" "$(go env GOROOT)/LICENSE"
(cd ../web && npm ls --omit=dev --all --parseable) | tail -n +2 | sort -u | while read -r dir; do
	notice "${dir##*node_modules/}" "$dir"/LICEN[SC]E*
done
for os in linux windows; do
	CGO_ENABLED=0 GOOS=$os go list -deps -tags production -f '{{with .Module}}{{if and .Version (not .Replace)}}{{.Path}} {{.Dir}}{{end}}{{end}}' .
done | sort -u | while read -r module dir; do
	files=$(find "$dir" -maxdepth 1 -iname 'licen[sc]e*' -o -maxdepth 1 -iname 'notice*' | sort)
	[ -n "$files" ] || { echo "no licence: $module" >&2; exit 1; }
	# Paths in the module cache have no spaces.
	# shellcheck disable=SC2086
	notice "$module" $files
done
