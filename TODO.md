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
6. **The VM's host key pinned on P-384 by default (Stowage 0.64.0).**
   - In Stowage 0.64.0 the seed's one-time host key is P-384 and `vm seed --json` gives it. The VM
     serves `/etc/ssh/ssh_host_ecdsa384_key`, and `host-key --json` reports `public_key_p384`,
     `known_hosts_line_p384` and `fingerprint_p384` (since Stowage 0.56.0). A VM that holds a P-256
     host key stops serving it once its P-384 key exists, so every pin has to move first.
   - Today `HostKey` and `RetireHostKey` (`internal/installer/vm.go:665-677`, `:770`) read the
     ed25519 key alone. The `known_hosts` parser already takes `ecdsa-sha2-nistp384`
     (`internal/target/ssh.go:50-52`).
   - **Agility:** Stowage 0.64.0 reports `host_keys`, a list of `{type, public_key,
     known_hosts_line, fingerprint}`, in place of the per-algorithm fields. The provider pins the
     first type of one preference list (`ecdsa-sha2-nistp384` today) that the VM reports, so a new
     key type is one list entry, not a new attribute.
   - **How:** pin the P-384 entry by default whenever the VM reports it, the seed's pin
     included, and nothing else: a VM that reports none (made before Stowage 0.56) is
     refused, naming the upgrade that adds the key. This ships
     in the provider release that follows Stowage 0.64.0; the module then raises its floors.
   - **Test:** a new VM is pinned to P-384 and re-read after a reboot. A VM pinned to ed25519
     moves to P-384 once it reports the key. A VM with no `public_key_p384` is refused, named.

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

## Could

1. **A crossing to another schema baseline** (`reset-db --new-baseline`, on every shape; on the VM
   with the inputs the release adds, Stowage 0.45.0): today an install resource's `version` across
   a baseline is refused, as `upgrade` refuses it. A data-wiping move is rarely an in-place update
   in OpenTofu — a replacement, or a run outside it, is the canonical way — so it stays the
   operator's verb unless asked for: an opt-in argument (`allow_wipe_to_cross = true`) would let
   the update run `reset-db --new-baseline --yes`, its plan naming the volumes it deletes.
