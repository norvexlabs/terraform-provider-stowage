#!/bin/sh
# The parts this repository shares with Stowage, compared byte for byte with a Stowage checkout
# (STOWAGE_DIR, default ../stowage): the machine objects internal/installer's tests read
# (internal/installer/testdata/machine/*.json, each Stowage's internal/install/testdata/machine
# file of that name), every Stowage machine file copied but those the provider never decodes
# (unread, below); and what it trusts of a release workflow (the identity, the certificate policy, the
# Sigstore root and the tests' own Sigstore), but for the package and module names. Prints PASS, or each difference and the copy that fixes it.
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
unread="backup-list backup-remove backup-status capabilities fetch health resolve resolve-after schema vm-lan vm-ps vm-seed-disk-only vm-uplinks vm-vsphere-power"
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
# The trust of a workflow: Stowage's files, the module's path and fetch's package name apart.
port() {
	sed -e 's#github.com/norvexlabs/stowage/internal/#github.com/norvexlabs/terraform-provider-stowage/internal/#' \
		-e "s/^package sigverify\$/package $1/" "$2"
}
ported() {
	if ! port "$1" "$stowage/$3" | cmp -s - "$2"; then
		echo "stack-sync: $2 differs from Stowage's $3 (or is missing): sh test/stack-sync.sh --copy" >&2
		fail=1
	fi
}
if [ "${1-}" = --copy ]; then
	port identity "$stowage/internal/identity/identity.go" >internal/identity/identity.go
	port fetch "$stowage/internal/sigverify/policy.go" >internal/fetch/policy.go
	port fetch "$stowage/internal/sigverify/root.go" >internal/fetch/root.go
	port sigstoretest "$stowage/internal/testutil/sigstoretest/sigstore.go" >internal/sigstoretest/sigstore.go
	cp "$stowage/internal/sigverify/sigstore/root.json" internal/fetch/sigstore/root.json
fi
ported identity internal/identity/identity.go internal/identity/identity.go
ported fetch internal/fetch/policy.go internal/sigverify/policy.go
ported fetch internal/fetch/root.go internal/sigverify/root.go
ported sigstoretest internal/sigstoretest/sigstore.go internal/testutil/sigstoretest/sigstore.go
same internal/fetch/sigstore/root.json "$stowage/internal/sigverify/sigstore/root.json"
[ "$fail" = 0 ] || exit 1
echo PASS
