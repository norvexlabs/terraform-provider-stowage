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
6. **An optional P-384 pin of the VM's host key, beside ed25519.**
   - Stowage adds a P-384 host key to the VM (`/etc/ssh/ssh_host_ecdsa384_key`) beside its
     ed25519 one, which stays: the one-time seed key stays ed25519, and `host-key --json` keeps
     `public_key` (ed25519) and adds `public_key_p384`, `known_hosts_line_p384` and
     `fingerprint_p384` (Stowage 0.56.0). Nothing the provider does today changes or
     is refused, so neither side has to ship first; an older VM reports no `public_key_p384`.
   - Today `HostKey` and `RetireHostKey` (`internal/installer/vm.go:665-677`, `:770`) read the
     ed25519 key alone; the `known_hosts` parser already takes `ecdsa-sha2-nistp384`
     (`internal/target/ssh.go:50-52`).
   - **How:** an opt-in attribute (a CNSA-only operator's) that pins `public_key_p384` once the VM
     reports it, ed25519 the default; a VM reporting none keeps the ed25519 pin, said.
   - **Test:** a VM pinned to P-384 is re-read after a reboot; one on ed25519 is unchanged; an
     older VM with no `public_key_p384` keeps ed25519.
7. **`ctl_path` on the machine that plans.** `stowage_vm_seed.ctl_path` (the local `<short>-stow`)
   is unknown in the plan that creates the seed, known from state after. A root running `vm kit
   take` needs that binary on the operator's machine; another operator's machine planning is
   unverified (the recorded path rewritten, or the first machine's cache still named).
   - **How:** guarantee, documented, that a refresh fetches the installer into this machine's
     cache and sets `ctl_path` to it, `-refresh=false` included; or a data source evaluated at
     every plan.
   - **Test:** a state written on one machine (another cache dir), planned on a second: `ctl_path`
     names the second's cache and the binary is there.

8. **`stowage_version` on `stowage_vm_seed`**: Stowage 0.57.0 adds `stowage_version` to `vm seed
   --json` (the Stowage that built the OS the seed's VM runs once installed). Expose it as a
   computed attribute so a root gates a verb by version (`ssh_allow` needs an OS built by 0.50.0
   or later) instead of an operator-set input. An older Stowage's seed has none: null, said in the
   docs. **Test:** a seed carrying it sets the attribute; one without leaves it null.

## Should

1. **Published modules per platform**: `terraform-<target>-stowage-vm`, one repository per platform
   (the OpenTofu registry's naming), extracted from `examples/guides/<platform>-vm` once each is
   proven, each submitted through the registry's form.
2. **TrueNAS without the stopgap**: once `truenas/truenas` writes a file to the host, converts an
   image into a zvol and stops a VM before deleting its devices, the TrueNAS root drops Stowage's
   `vm truenas` steps (they are Stowage's TODO too).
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
