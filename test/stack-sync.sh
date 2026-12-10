#!/bin/sh
# The parts this repository shares with Stowage, compared byte for byte with a Stowage checkout
# (STOWAGE_DIR, default ../stowage): the machine objects internal/installer's tests read
# (internal/installer/testdata/machine/*.json, each Stowage's internal/install/testdata/machine
# file of that name), every Stowage machine file copied but those the provider never decodes
# (unread, below). Prints PASS, or each difference and the copy that fixes it.
set -eu
cd "$(dirname "$0")/.."
stowage=${STOWAGE_DIR:-../stowage}
if [ ! -d "$stowage/internal/install/testdata/machine" ]; then
	echo "stack-sync: $stowage is not a Stowage checkout: set STOWAGE_DIR to one" >&2
	exit 1
fi
stowage=$(cd "$stowage" && pwd)
here=$(pwd)
fail=0
same() {
	if ! cmp -s "$1" "$2"; then
		echo "stack-sync: $1 differs from $2 (or is missing): cp '$2' '$here/$1'" >&2
		fail=1
	fi
}
for f in internal/installer/testdata/machine/*.json; do
	same "$f" "$stowage/internal/install/testdata/machine/$(basename "$f")"
done
# Stowage's machine objects the provider does not decode: a new one is copied and named in
# internal/installer/machine_test.go, or listed here.
unread="backup-list backup-status capabilities fetch health resolve resolve-after schema vm-ps vm-seed-disk-only vm-vsphere-power"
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
