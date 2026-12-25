#!/bin/sh
# Prints the licenses of everything that is compiled into programs: most of them must
# come with the binary. GOOS and GOARCH choose the target, as some dependencies differ.
#
#   packaging/licenses.sh <program>...
set -eu

go="${GO:-go}"
[ $# -gt 0 ] || { echo "usage: licenses.sh <program>..." >&2; exit 2; }
echo "The following software is in: $*. Their own license is in LICENSE."
for program in "$@"; do
	shift
	set -- "$@" "./cmd/$program"
done

print() {
	printf '\n================================================================================\n%s\n\n' "$1"
	cat "$2"
}

print "Go standard library: LICENSE" "$("$go" env GOROOT)/LICENSE"
# Not in the pipe, which would hide a failure.
modules="$("$go" list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' "$@")"
printf '%s\n' "$modules" | sed '/^$/d' |
	LC_ALL=C sort -u |
	while read -r path version dir; do
		found=false
		for file in "$dir"/LICEN[CS]E* "$dir"/COPYING* "$dir"/NOTICE*; do
			[ -f "$file" ] || continue
			case "$file" in */NOTICE*) ;; *) found=true ;; esac
			print "$path $version: ${file##*/}" "$file"
		done
		if ! $found; then
			echo "no license found for $path $version" >&2
			exit 1
		fi
	done
