# TODO

Pending work, prioritised MoSCoW. The bar is a **production-ready beta**: DESIGN § 13 of Stowage
(`docs/DESIGN.md`, "OpenTofu provider") on the three shapes, each proven by its acceptance test,
installable and verifiable by a user. A finding (a bug, a wrong behaviour, a security hole, a
review's leftover, a weak test) is never written here: it is fixed in the slice that finds it. A
finished item is deleted, not ticked.

## Must — the beta

1. **The OpenTofu registry** (by hand, the maintainer, as the org): submit
   `norvexlabs/terraform-provider-stowage` and the release key to the OpenTofu registry, so `tofu
   init` finds `norvexlabs/stowage` without a local mirror; then README's and the install guide's
   "not in a registry yet" go. 0.1.0 is released on GitHub, signed; the registry has no
   `norvexlabs/stowage` yet.
2. **The acceptance walks against Stowage 0.40.0's release** (the maintainer, once 0.40.0 is
   published): `make acc-docker`, `acc-k8s` and `acc-vm` against the released Stowage (each passed
   against its unreleased 0.40.0 tree), and `make acc-libvirt` (written, not run yet).
3. **The platform examples applied for real** (each needs an account or a host, outside this
   repository): Proxmox VE, VMware vSphere, AWS, Azure, Google Cloud and Scaleway (`examples/guides/
   <platform>-vm`), the Docker root on EC2 (`docker-aws`) and the Kubernetes root (`kubernetes-kind`):
   each stays a preview until then. libvirt: on a KVM host with AppArmor enforcing, with several
   vCPUs, and a failed start's domain; the install over SSH (`acc-libvirt` stops at the domain,
   QEMU without KVM being too slow to answer).
4. **The darwin installers on a Mac**: `stowage_vm_seed` and the Kubernetes runs from macOS (the
   darwin entries of the installer index; Stowage proves them by structure alone until one runs on
   a Mac).
5. **A NIC added after the seed, proven on TrueNAS**: `extra_nics` → `truenas_vm_power` restart →
   `interfaces` (`network attach`, the reboot followed), needs a release naming a secondary role
   (`host.interfaces`); the acceptance project declares none.

## Should

1. **Published modules per platform**: `terraform-<target>-stowage-vm`, one repository per platform
   (the OpenTofu registry's naming), extracted from `examples/guides/<platform>-vm` once each is
   proven, each submitted through the registry's form.
2. **TrueNAS without the stopgap**: once `truenas/truenas` writes a file to the host and converts
   an image into a zvol, the TrueNAS root drops Stowage's `vm truenas import-image|seed` steps
   (they are Stowage's TODO too); once it stops a VM before deleting its devices, the root drops
   `stowage_truenas_vm_stop`, and the provider deprecates it.
3. **Bare metal booted from the network on i3D.net** (blocked: an i3D.net account): a guide root
   `examples/guides/i3d-metal`, `stowage_vm_seed` with `platform = "metal-ipxe"`, its `netboot`
   files served at `base_url`, and the server made by `i3dnet/i3dnet` with `os.ipxe_script_url`
   set to `<base_url>/<script_name>`; written and applied once the account exists.
4. **The app's reach of the backup settings** (Stowage 0.74.0): `backup.open` (`backup config
   --open`, `--close`; `open` in `backup config --json`), beside `locked`. From 0.74.0 an unlocked
   install leaves the app the schedule and the profile alone: `locked`'s description says so.
5. **A machine made again without `unrecorded`** (Stowage 0.74.0): a backup carries a seal, which an
   install made from the old one's `secrets export` (one holding `STOWAGE_BACKUP_KEY`) proves it by,
   so `restore` needs no `unrecorded = true`. The argument stays, for an older release's backup or
   export; its description, the two target guides ("its backups' digests went with it") and the
   restore by hand's command (`restoreByHand`, always `--unrecorded` when made again) say so.

## Could

1. **A crossing to another schema baseline** (`reset-db --new-baseline`, on every shape; on the VM
   with the inputs the release adds, Stowage 0.45.0): today an install resource's `version` across
   a baseline is refused, as `upgrade` refuses it. A data-wiping move is rarely an in-place update
   in OpenTofu — a replacement, or a run outside it, is the canonical way — so it stays the
   operator's verb unless asked for: an opt-in argument (`allow_wipe_to_cross = true`) would let
   the update run `reset-db --new-baseline --yes`, its plan naming the volumes it deletes.
2. **An upgrade on a metered uplink** (Stowage 0.74.0, a release with `host.uplinks`): the VM refuses
   it (exit 3, its message naming `--metered`), which an apply reports as any refusal. An opt-in
   argument (`allow_metered = true`) would pass `--metered`; until then the operator upgrades over
   SSH, or applies again once another uplink is in use.
3. **A VM with a LAN** (Stowage 0.74.0, a release with a `kind: bridge` role): `vm seed --json` names
   the bridge a NIC is a port of (`interfaces[].bridge`). `stowage_vm_seed` would expose it beside
   `attach`, so `terraform-stowage-vm`'s modules can refuse a port on another NIC's network (the VM
   leases addresses there): today what `extra_nics` says is attached as given.
