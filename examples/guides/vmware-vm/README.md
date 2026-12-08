# VMware vSphere: a Kairos VM of a Stowage release

A complete OpenTofu root: `stowage_vm_seed` makes the VM's first-boot material once, vmware/vsphere 2.18.0 makes
the VM from it, as its OVA declares it (guest type, SATA disk), and `stowage_vm_install` waits for its first boot, gives it what goes over SSH
(secret inputs, a registry login, a kit), retires the one-time host key and keeps the install
(upgrades, rollbacks, re-runs). Copy it into a root of your own.

**Preview**: not applied on VMware vSphere yet (`tofu validate` and `tofu test` at `command = plan` pass under mocked providers). An example stays a preview until it has been applied on its platform.

Needs: `VSPHERE_SERVER`, `VSPHERE_USER` and `VSPHERE_PASSWORD` (and `VSPHERE_ALLOW_UNVERIFIED_SSL`) in the
environment; `xorriso` and `jq` on this machine. The VM runs VMware tools (open-vm-tools): vSphere
shuts it down cleanly and shows its address, but this root does not wait for it: `vm_address`
gives the address SSH reaches (a DHCP server's name for it), else the static one.

The VM's power is `stowage_vm_power` (`power`, default `on`; `stowage_vm_install`'s `power` follows
it): `vmware/vsphere`'s `vsphere_virtual_machine` cannot power a VM off, so an installer on this
machine does (`vm vsphere power`, reading the same `VSPHERE_*` variables). That installer must be of
a release built by Stowage 0.61.0 or later — any such release's: the seed's `ctl_path` by default,
else `power_ctl_path` (the seed is made once and keeps its first release's installer: a VM seeded
from an older release needs a newer release's `stowage_vm_seed` `ctl_path` there, or a path of your
own). The seed's `ctl_path` needs the provider's cache (the user's cache directory: `XDG_CACHE_HOME`
or `HOME`); without one the plan is refused unless `power_ctl_path` is given (a path, never empty).
`off` gives the guest `shutdown_timeout` (5m) to shut down, and forces the VM off when it is still
on then (with a warning); the create and update timeouts (10m) must stay at least 1m longer. A
change of `power` alone is an update in place of both resources. The first apply gives `on`: the
install is made on a running VM.

A change to the VM while `power` is `off` boots it: `vsphere_virtual_machine`'s update powers a VM
on once it has changed it (any change of its configuration or devices: size, disk, NICs, a new seed
ISO on its CD-ROM). `stowage_vm_power` is made again then (`replace_triggered_by` the VM), after the
VM's change, in the same apply: its create powers the VM off again (its guest's shutdown, once
VMware Tools are up). Prefer changing the VM while it is on. A power plan changes no VM, so it makes
nothing again.

The disk is `os_gib` plus `app_gib`, never under the OVA's own capacity (`image_gib`, 64 GiB or
more), which vSphere does not shrink. The VM's host and datastore are ignored after its
deployment (DRS and Storage DRS move it), and so is the seed ISO's local path (the file on the
datastore is named by its digest; a new seed uploads a new ISO before the old one goes).

A VM made with this example before provider 0.10.0 has its disk on a SCSI controller and the
`otherGuest64` guest type: this one plans to change both, which vSphere does not do to a running
VM's disk in place. Make such a VM again (`tofu apply -replace=vsphere_virtual_machine.vm`, after
a backup), or keep its earlier `disk` block and `guest_id`.

```bash
tofu init
tofu apply -var installer=<prefix>/<name>-installer@sha256:<64 hex> -var name=… -var hostname=…
tofu test        # the plan tests, under mocked providers
```

The VM is sized from the release (`stowage_vm_seed`'s `size`): `cpus`, `memory_mib` and `app_gib`
left out are its recommended values; under its least the plan is refused, under its recommended a
check warns. A destroy runs `deletion_protection = false` first (an apply), then `tofu destroy`:
the install is forgotten (with a warning when the registry holds no disk set to make the VM
again), then the VM goes.

## Adopting a VM made by Stowage 0.39.0 or earlier

`vm create --create opentofu` kept its own state; this release of Stowage reads it no more. Either
destroy the VM with Stowage 0.39.0's `vm destroy` before moving on, or adopt it into this root with
`import` blocks, one per resource:

| Resource | Import ID |
|---|---|
| `vsphere_virtual_machine.vm` | the VM's inventory path, `/<datacenter>/vm/[<folder>/]<name>` |
| `vsphere_file.seed` | not importable: its first apply uploads the seed ISO again |
| `stowage_vm_install.vm` | `<vm_address>/<short_name>-stow` |

`stowage_vm_install`'s first apply after its import takes the configuration's settings over (give
`vm_known_hosts_line` the VM's own key: `cat ~/.local/state/<name>/vms/<host>/known_hosts`), then a
plan shows no change. 
