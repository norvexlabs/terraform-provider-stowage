<p align="center">
  <img src="docs/img/logo.svg" alt="Stowage" width="300">
</p>

<p align="center">
  <b>The OpenTofu provider for Stowage: declare a product's install beside the VM, cloud or
  cluster it runs on, in one OpenTofu root.</b>
</p>

<p align="center">
  <a href="LICENSE"><img alt="Licence: Apache 2.0" src="https://img.shields.io/badge/licence-Apache%202.0-7571F9"></a>
  <a href="CHANGELOG.md"><img alt="Status: pre-1.0" src="https://img.shields.io/badge/status-pre--1.0-F780E2"></a>
  <img alt="OpenTofu ≥ 1.11" src="https://img.shields.io/badge/OpenTofu-%E2%89%A5%201.11-02BF87">
  <a href="https://github.com/norvexlabs/stowage"><img alt="Stowage ≥ 0.35.0" src="https://img.shields.io/badge/Stowage-%E2%89%A5%200.35.0-02BF87"></a>
</p>

# terraform-provider-stowage

The OpenTofu provider for [Stowage](https://github.com/norvexlabs/stowage): it declares a Stowage
product's install beside the VM, cloud or cluster it runs on, in one OpenTofu root. It reads only
the installer's machine interface (`describe --json`, `status --json`, the verbs' `--json` result
and exit status): it decides nothing the installer does not decide, orders no version and keeps no
copy of a rule.

## The stack, end to end

<p align="center"><a href="https://github.com/norvexlabs/stowage"><img src="docs/img/stack-1.svg" alt="1. Stowage, package and run: builds a product once, signs it and publishes it; its installer runs it on Docker, Kubernetes or a VM, and keeps caring for it" width="180"></a><a href="https://github.com/norvexlabs/terraform-provider-stowage"><img src="docs/img/stack-2.svg" alt="2. OpenTofu provider, declare it (you are here): makes an install part of your infrastructure code, beside the machine or cluster it runs on" width="180"></a><a href="https://github.com/norvexlabs/terraform-stowage-vm"><img src="docs/img/stack-3.svg" alt="3. VM module, one machine: turns a product into one ready VM on a cloud, written once for every product and every cloud" width="180"></a><a href="https://github.com/norvexlabs/stowage-deploy"><img src="docs/img/stack-4.svg" alt="4. stowage-deploy, whole stacks: deploys several products together from one command, then backs them up, upgrades and restores them" width="148"></a><br><sub>Each box links to its project. Use only what you need: each project works alone, on top of the ones before it.</sub></p>

**The OpenTofu provider is the declaring layer.** It makes a Stowage product's install an
OpenTofu resource (`stowage_docker_install`, `stowage_kubernetes_install`, `stowage_vm_install`)
beside the VM, cloud or cluster it runs on. It fetches the release's installer, checks its
signature, runs `<short>-stow` on the target (locally, or over SSH with the host key pinned) and
reads its `--json`: it decides nothing the installer does not. It is used alone in any OpenTofu
root, or through terraform-stowage-vm's modules.

**Status: beta** (released on GitHub, signed: [the releases](https://github.com/norvexlabs/terraform-provider-stowage/releases); not in a registry yet). The
schema and behaviour may still change before 1.0, each change named in [CHANGELOG.md](CHANGELOG.md).
What works: one resource type per shape — `stowage_docker_install`, `stowage_kubernetes_install`,
`stowage_vm_install`: create, read, update (inputs, then the release: upgrade or rollback), import
and delete, with an opt-in plan-time dry run on each (the VM's needs Stowage 0.38.0 on its OS) —,
`stowage_vm_seed`, the first-boot material of a Kairos VM a hypervisor's or cloud's resource makes,
`stowage_vm_power`, a vSphere VM's power (which `vmware/vsphere` cannot turn off),
`stowage_truenas_vm_stop`, a TrueNAS VM stopped before its devices are deleted (which
`truenas/truenas` cannot do), and a data
source per shape. A complete root per platform makes the VM itself, with the platform's
own provider ([the platform guides](docs/guides/platforms.md)). Each target is proven by its
acceptance test against a real installer (`make acc-docker`, `acc-k8s`, `acc-vm`: [DEVELOPMENT.md](DEVELOPMENT.md));
what waits for a proof is in [TODO.md](TODO.md). Not in a registry yet: [install it locally](#install).

- Provider address: `registry.opentofu.org/norvexlabs/stowage` (`norvexlabs/stowage`), plugin
  protocol 6.
- Needs **OpenTofu ≥ 1.11** (write-only attributes), and for a remote target the system `ssh`
  binary (OpenSSH; before 8.5 — older Windows builds' built-in, RHEL 8 — it runs without `KnownHostsCommand=none`,
  which such an ssh never runs anyway) on the machine running OpenTofu. The target needs
  a POSIX `sh`, `tar`, `mktemp` and Docker; a VM, those of its OS bundle and `sudo` without a
  password for its SSH user (the bundle's admin group).
- The Kubernetes target and `stowage_vm_seed` run the installer on the machine running OpenTofu,
  natively and with **no Docker**: the installer image's entry for that machine's platform
  (linux/amd64, linux/arm64, darwin/amd64 or darwin/arm64, from Stowage 0.40.0; before, linux/amd64
  alone), read from the registry and checked as [trust](docs/guides/trust.md) says (the provider's
  `public_keys`, the keys of the release installed). The Kubernetes target
  also needs `helm` ≥ 3.14 (the installer checks the version) and `kubectl` on `PATH`.
- `stowage_vm_power` needs no installer: the provider powers the VM through vCenter's API, from
  this machine, reading the vCenter and its account from the `VSPHERE_*` variables as
  `vmware/vsphere` does. `stowage_truenas_vm_stop` needs none either: the provider stops the VM
  through TrueNAS's API at the destroy, reading the host and its API key from `TRUENAS_ENDPOINT`
  and `TRUENAS_API_KEY` as `truenas/truenas` does (the certificate's check from
  `TRUENAS_CA_CERT` or `TRUENAS_INSECURE_SKIP_VERIFY`, this provider's own).
- Reads installers made by **Stowage 0.35.0 or later** (machine interface formats 1 and 2); a
  VM seeded by `stowage_vm_seed` needs a release built by **Stowage 0.64.0 or later** (format 2:
  the typed `host_keys`, its P-384 key pinned); the 0.40.0
  values (`pull_login`, `acme_ca_root`, the seed's `size` and `firewall`) from Stowage 0.40.0.
  Every program it runs on a target gets `STOWAGE_PINNED=1`, so a bootstrap script built by
  Stowage 0.73.0 or later runs the pinned release even when its channel has a later one.

## Install

The provider is not in a registry yet. Each [GitHub
release](https://github.com/norvexlabs/terraform-provider-stowage/releases) holds a signed zip per
platform: check it and copy it into OpenTofu's local mirror,
`~/.terraform.d/plugins/registry.opentofu.org/norvexlabs/stowage/` ([the
steps](docs/guides/install-without-registry.md#a-releases-zip-in-the-implied-local-mirror)). Or
build it from a checkout (Docker is the only requirement; linux/amd64), then copy it into
OpenTofu's local mirror, `~/.terraform.d/plugins`:

```bash
make install-local
```

A root then requires it as it will once published, and `tofu init` installs it from the mirror
(after a rebuild, `tofu init -upgrade`):

```hcl
terraform {
  required_providers {
    stowage = {
      source  = "norvexlabs/stowage"
      version = "~> 0.3"
    }
  }
}
```

For development, `dev_overrides` runs `bin/` as built, with no `tofu init` for it. Both, and
another machine's mirror: [installing without the registry](docs/guides/install-without-registry.md).

## Quick start

One root per target in [`examples/quickstart/`](examples/quickstart/), each `tofu init` and `tofu
validate` clean once the provider is installed locally:

- [**Docker**](examples/quickstart/docker/main.tf): a host reached over SSH, its key pinned by
  `known_hosts_line`; the installer runs there. A whole root, the host made too:
  [`examples/guides/docker-aws`](examples/guides/docker-aws/).
- [**Kubernetes**](examples/quickstart/kubernetes/main.tf): the provider's `kubernetes` block
  reaches the cluster (as the helm provider's); the installer runs on the machine running OpenTofu.
  A whole root, the cluster and its prerequisites made too: [`examples/guides/kubernetes-kind`](examples/guides/kubernetes-kind/).
- [**VM**](examples/quickstart/vm/main.tf): `stowage_vm_seed` makes the first-boot material once,
  your hypervisor's resource the VM, and `stowage_vm_install` installs and keeps it over SSH. A
  whole root per platform: [`examples/guides/<platform>-vm`](examples/guides/) (TrueNAS, Proxmox
  VE, libvirt, VMware, AWS, Azure, Google Cloud, Scaleway).

```hcl
provider "stowage" {}

resource "stowage_docker_install" "app" {
  installer        = "registry.example.com/app/app-installer@sha256:<64 hex>" # as `stowage ship` prints it
  inputs           = { ADMIN_EMAIL = "ops@example.com" }
  host             = "app.example.com"
  user             = "ops"
  known_hosts_line = "app.example.com ssh-ed25519 AAAA…"
  work_dir         = "/srv"
}
```

A change of `inputs` re-runs the release that runs; a new `installer` upgrades it (back to
`previous.installer` with `allow_rollback`, a rollback); a destroy is refused while
`deletion_protection` (the default) and keeps the data unless `delete_data`.

## Reference

Generated from the schema, the templates and the examples (`make docs`) into [docs/](docs/index.md):

| | |
|---|---|
| [Provider](docs/index.md) | the pull account, `registry`, `registry_ca`, `public_keys`, the `kubernetes` block |
| [`stowage_docker_install`](docs/resources/docker_install.md) | an install on a Docker host: every argument and attribute, the plan-time errors, its import ID |
| [`stowage_kubernetes_install`](docs/resources/kubernetes_install.md) | a helm release on a cluster |
| [`stowage_vm_install`](docs/resources/vm_install.md) | the install on a Kairos VM: its keys, `interfaces`, `platform`, SSH's sources (`ssh_allow`), an upgrade on a metered uplink (`allow_metered`), its `power` |
| [`stowage_vm_seed`](docs/resources/vm_seed.md) | a Kairos VM's first-boot material, generated once: `ctl_path`, `nics` (each NIC's MAC, network and LAN), `size`, `firewall`, `stowage_version` (the Stowage that built its OS), and `netboot` for bare metal booted from the network (`metal-ipxe`, `base_url`) |
| [`stowage_vm_power`](docs/resources/vm_power.md) | a vSphere VM's power, on or off, updated in place by the provider through vCenter's API (`VSPHERE_*` variables; no installer, any release): `power`, `power_state` |
| [`stowage_truenas_vm_stop`](docs/resources/truenas_vm_stop.md) | a TrueNAS VM stopped by the provider through TrueNAS's API when the resource is destroyed, before the VM's devices are deleted (`TRUENAS_*` variables; no installer, any release): `vm_id` |
| [`stowage_kit`](docs/resources/kit.md) and the [ephemeral `stowage_kit`](docs/ephemeral-resources/kit.md) | a handoff kit issued by an install (`kit create --json`), kept in the provider's process and handed to `kit_wo` in the same apply: never in a file of the root, state or plan |
| [`stowage_kit_take`](docs/resources/kit_take.md) | a kit taken by an install that exists (its re-run's `--kit`) |
| [`stowage_kit_check`](docs/resources/kit_check.md) | the issuer's `kit check`, tried until it answers: `proven` |
| Data sources: [Docker](docs/data-sources/docker_install.md), [Kubernetes](docs/data-sources/kubernetes_install.md), [VM](docs/data-sources/vm_install.md) | an install's status, read without managing it |
| Guides: [a VM per platform](docs/guides/platforms.md), [without the internet](docs/guides/offline.md), [trust](docs/guides/trust.md), [handoff kits](docs/guides/handoff-kits.md) | complete roots per platform, with import IDs; a root on premises; what an installer is checked against; a kit issued, taken, taken back and proven in one apply (`examples/guides/handoff-chain`) |

## How it works

The provider reads only the installer's machine interface — `describe --json`, `status --json`,
the verbs' `--json` result and exit status (0 done, 3 refused with a reason and a fix, any other
failed) — and decides nothing the installer does not decide: [the machine interface, as
read](docs/guides/machine-interface.md). Before anything is installed, the plan reads one key of
`secrets_wo`, `export: true`, which Stowage's machine interface makes the mark of a `secrets
export` (an install made again, which a restore follows) against a new install's secrets file (a
plain install). What runs where:

| | Docker | Kubernetes | VM |
|---|---|---|---|
| runs on | the host, over SSH (or this machine) | this machine, against the cluster | the VM, over SSH |
| installer | checked here ([trust](docs/guides/trust.md)), then fetched there by digest (`docker run --rm <installer>`) | read here from the registry, this machine's entry, checked ([trust](docs/guides/trust.md)), run natively | the VM's OS bundle's `<short>-stow`, whose `upgrade --version` checks a release itself |
| create | `sh <name>.sh --no-input --json` | `k8s install --json` | a `private_key_file` with a passphrase checked against the ssh agent (`ssh -G` here: refused, `ssh cannot use private_key_file`, when nothing could log in), its first boot, then `sudo -n <short>-stow install --json` |
| read | `<short>-stow status --json` | `k8s status --json` | `<short>-stow status --json` |
| inputs | the running release's re-run | `k8s upgrade --given` | `install` (re-run) |
| release | `upgrade` / `rollback` | `k8s upgrade` / `k8s rollback` | `upgrade --version V` (`--metered` with `allow_metered`), its reboot followed / `rollback` |
| secret rotated (`secret_rotations`, a number bumped) | `secrets rotate KEY`: one pass (`replace: true`) or three (`rotation: true`) | `k8s secrets rotate KEY`, three passes (`rotation: true`) | `secrets rotate KEY`, as on Docker |
| machine made again (`backup`, `restore`, after `secrets_wo`) | `backup config … --json`, read back by `backup config --json`; `restore OBJECT --yes` once, in the create | — | as on Docker, over SSH |
| SSH's sources (`ssh_allow`) | — | — | `ssh-allow set … --json`, then `ssh-allow confirm --json` over a new SSH connection; read back by `ssh-allow --json` |
| powered off (`power = "off"`) | — | — | nothing: the change recorded, no refresh or destroy plan reaches the VM (a warning says it was not checked); refused: a change it would apply while off, a power change (or a `power` not known yet) beside one, a power off (or a `power` not known yet) while a step is pending, `off` at a create or an import's first apply |
| delete | `uninstall [--data]` | `k8s uninstall [--data]` | forgets it (the VM is its own resource's) |

Secrets (`secret_inputs_wo`, `given_wo`, `secrets_wo`, `registry_login_wo`, `kit_code_wo`, `backup_rclone_config_wo`, `restore_identity_wo`) are write-only: on standard input, never on
a command line or in state. Every SSH connection accepts the pinned key alone, and logs in with the
resource's `private_key_file`, else the provider's, else `STOWAGE_PRIVATE_KEY_FILE`'s, the last two
never in state ([the SSH key](docs/index.md#the-ssh-key)). Each target in
full: [Docker](docs/guides/docker-target.md), [Kubernetes](docs/guides/kubernetes-target.md),
[VM](docs/guides/vm-target.md); a VM per platform: [guide](docs/guides/platforms.md); a lost machine made again in one
apply: [Docker](docs/guides/docker-target.md#a-machine-made-again), [VM](docs/guides/vm-target.md#a-machine-made-again).

## Building and testing

| Command | |
|---|---|
| `make check` | the gate: gofmt, vet, staticcheck, govulncheck, the hooks' test, go test -race, docs/ in step |
| `make build` | `./bin/terraform-provider-stowage`, after green checks |
| `make install-local` | the build in OpenTofu's local mirror |
| `make docs` | docs/ from OpenTofu's schema of the build (tfplugindocs) |
| `make acc-docker` | acceptance: Docker over SSH against a real installer (`STOWAGE_REPO=<Stowage checkout>`, default `~/stowage`) |
| `make acc-k8s` | acceptance: a kind cluster |
| `make acc-vm` | acceptance: a TrueNAS VM made by `examples/guides/truenas-vm` (`STOWAGE_VM_ENV=<file>`) |
| `make acc-libvirt` | acceptance: `examples/guides/libvirt-vm`'s domain against libvirtd under QEMU, in a container |
| `make examples-test` | `tofu validate` and `tofu test` (plan, mocked providers) of every example root |

Everything runs in Docker. The acceptance tests, the release procedure and the repository's map: [DEVELOPMENT.md](DEVELOPMENT.md).

## Licence

Apache-2.0. [CHANGELOG.md](CHANGELOG.md) · [TODO.md](TODO.md) · [Stowage](https://github.com/norvexlabs/stowage)
