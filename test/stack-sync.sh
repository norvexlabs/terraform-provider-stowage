#!/bin/sh
# The parts this repository shares with Stowage, compared byte for byte with a Stowage checkout
# (STOWAGE_DIR, default ../stowage): README.md's stack block (between <!-- stack:begin and
# <!-- stack:end -->), docs/img/stack.svg, and the machine objects internal/installer's tests read
# (internal/installer/testdata/machine/*.json, each Stowage's internal/install/testdata/machine
# file of that name), every Stowage machine file copied but those the provider never decodes
# (unread, below). Prints PASS, or each difference and the copy that fixes it.
set -eu
cd "$(dirname "$0")/.."
stowage=${STOWAGE_DIR:-../stowage}
if [ ! -f "$stowage/README.md" ] || [ ! -d "$stowage/internal/install/testdata/machine" ]; then
	echo "stack-sync: $stowage is not a Stowage checkout: set STOWAGE_DIR to one" >&2
	exit 1
fi
stowage=$(cd "$stowage" && pwd)
here=$(pwd)
fail=0
block() { sed -n '/^<!-- stack:begin/,/^<!-- stack:end -->$/p' "$1"; }
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
block README.md >"$tmp/ours"
block "$stowage/README.md" >"$tmp/theirs"
if [ ! -s "$tmp/theirs" ]; then
	echo "stack-sync: $stowage/README.md has no stack block" >&2
	fail=1
elif ! cmp -s "$tmp/ours" "$tmp/theirs"; then
	echo "stack-sync: README.md's stack block differs from $stowage/README.md's: copy that block here" >&2
	diff -u "$tmp/theirs" "$tmp/ours" >&2 || true
	fail=1
fi
same() {
	if ! cmp -s "$1" "$2"; then
		echo "stack-sync: $1 differs from $2 (or is missing): cp '$2' '$here/$1'" >&2
		fail=1
	fi
}
same docs/img/stack.svg "$stowage/docs/img/stack.svg"
for f in internal/installer/testdata/machine/*.json; do
	same "$f" "$stowage/internal/install/testdata/machine/$(basename "$f")"
done
# Stowage's machine objects the provider does not decode: a new one is copied and named in
# internal/installer/machine_test.go, or listed here.
unread="backup-list backup-status fetch health resolve schema vm-ps vm-seed-disk-only"
for f in "$stowage"/internal/install/testdata/machine/*.json; do
	n=$(basename "$f" .json)
	case " $unread " in *" $n "*) continue ;; esac
	if [ ! -f "internal/installer/testdata/machine/$n.json" ]; then
		echo "stack-sync: Stowage's machine object $n is not copied: cp '$f' '$here/internal/installer/testdata/machine/' and name its type in internal/installer/machine_test.go, or add $n to unread in test/stack-sync.sh if the provider never decodes it" >&2
		fail=1
	fi
done
for n in $unread; do
	if [ -f "internal/installer/testdata/machine/$n.json" ]; then
		echo "stack-sync: $n is copied and listed unread in test/stack-sync.sh: take it out of the list if the provider decodes it, else remove the copy" >&2
		fail=1
	fi
	if [ ! -f "$stowage/internal/install/testdata/machine/$n.json" ]; then
		echo "stack-sync: $n is listed unread in test/stack-sync.sh, and Stowage has no such machine object: take it out of the list" >&2
		fail=1
	fi
done
[ "$fail" = 0 ] || exit 1
echo PASS
