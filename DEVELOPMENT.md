# Developing terraform-provider-stowage

For contributors: building, testing, the acceptance tests, the release procedure and the
repository's map. Using the provider is [README.md](README.md) and the generated reference in
[docs/](docs/index.md); the rules and commit gates are [CLAUDE.md](CLAUDE.md).

## Build

Docker is the only requirement.

| Command | |
|---|---|
| `make check` | GATE: gofmt, go vet, staticcheck, govulncheck, the hooks' test, go test -race (Dockerfile target checks), then make docs-check |
| `make docs-check` | docs/ regenerated in Docker (target docs-check: the pinned tofu, its checksum checked, and tfplugindocs) into a copy: any difference from docs/ fails |
| `make build` | ./bin/terraform-provider-stowage, only after green checks |
| `make install-local` | the build in OpenTofu's implied local mirror (PLUGIN_DIR, default ~/.terraform.d/plugins): see docs/guides/install-without-registry.md |
| `make test` | fast loop, never the gate |
| `make docs` | docs/ by tfplugindocs from OpenTofu's schema of the built provider (test/schema.sh; the pinned tofu, downloaded once) |
| `make tidy` | go.mod / go.sum |
| `make fmt` | gofmt -w |
| `make shell` | toolchain container |
| `make hooks` | commit identity + .githooks |
| `make hooks-test` | the hooks' test (test/hooks.sh) on this machine; make check runs it too |
| `make stack-sync` | `internal/installer/testdata/machine/*.json` compared byte for byte with a Stowage checkout (`STOWAGE_DIR`, default `../stowage`; test/stack-sync.sh); prints PASS |
| `make release-check` | goreleaser check + a snapshot release (zips, manifest, checksums; unsigned) in dist/, each binary audited (its symbol table kept, `govulncheck -mode binary` refusing a known vulnerable function it links), in Docker |
| `make acc-k8s` | the Kubernetes target through tofu on a kind cluster, against a real Stowage, in a container; prints PASS |
| `make acc-vm` | the VM target and `stowage_vm_seed` on a real TrueNAS VM (`STOWAGE_VM_ENV=<file>`), in the same container; prints PASS |
| `make acc-vm-names` | the names of the variables STOWAGE_VM_ENV gives that container (never a value); runs nothing |
| `make acc-libvirt` | `examples/guides/libvirt-vm`'s domain against libvirtd and QEMU in a container (`test/libvirtd`), in the runner; prints PASS |
| `make examples-test` | `tofu validate` and `tofu test` (every run at `command = plan`, mocked providers) of each root of `examples/guides/` (a cloud's `image/` root too) and `examples/quickstart/` (`test/examples.sh`: a copy of each root, this build from a filesystem mirror as norvexlabs/stowage 0.3.0, the other providers from the registry at their pins; network access); prints PASS |

**`make acc-docker`** (`STOWAGE_REPO=<a Stowage checkout ≥ 0.48.0, its ./bin/stowage built>`, default `~/stowage`)
runs `test/acc-docker.sh`, the Docker target's acceptance test against a real installer through
OpenTofu: a registry (zot) and a Docker host — sshd beside Docker-in-Docker, its host key pinned
by `known_hosts_line` — share one network namespace; Stowage's `examples/minimal` (its
`SESSION_SECRET` given `replace: true`) is shipped there as 1.0.0, 2.0.0 (an input added) and
3.0.0 (a rollback barrier); OpenTofu (1.13.9, its archive's
checksum checked, kept in `~/.cache/terraform-provider-stowage-tools`) loads the provider built
from this tree (`dev_overrides`). It walks a create (inputs, a secret input, ports, the pull
account), a refresh planning nothing, a re-run, `secret_rotations` (a first number recorded,
`SESSION_SECRET` replaced on the host by a bump, a key that does not rotate refused at plan), an
upgrade adding an input, a rollback (a plan
error without `allow_rollback`), an upgrade across the barrier, a refused upgrade after a re-run
(the re-run's state saved, the reason and the fix shown), a refused rollback, an import and its
first apply, `backup` declared (to a WebDAV server, rclone pinned, sharing the host's network;
the settings read back, removed on the host and shown by the next plan, set again by the apply),
a machine made again (a backup and the `secrets export` taken on the host, the install destroyed
with its data, then one apply giving `secrets_wo`, `backup` and `restore`, the age identity
write-only, its data back and a plan after it planning nothing), and a destroy refused by
`deletion_protection`, then one with `delete_data`; it prints `PASS`. `stowage ship` builds the example's images with a buildx builder of its own
(`docker-container` driver, capped at 4 GiB, `BUILDX_BUILDER`). Everything it starts is named
`acc-docker-<pid>` and removed at its exit; its work
directory is under `~/.cache` (`ACC_LOGS=<dir>` keeps the logs). Needs Docker, curl, jq, python3,
ssh, ssh-keygen and network access (age, pinned by its checksum, is downloaded once into
`~/.cache/terraform-provider-stowage-tools`).

`make acc-k8s` (`test/acc-k8s.sh`) builds the provider and the acceptance runner
(`test/acc.Dockerfile`: OpenTofu of `test/tofu.sh`'s pin, the Docker CLI, ssh, xorriso, oras,
zstd, jq and the harness's tools, pinned, and a passwd entry for the caller's uid and gid with
`HOME` as its home, built in from `id -u`/`id -g`: OpenSSH refuses a uid it cannot name), then runs
the provider through `tofu` (`dev_overrides` in a CLI configuration of its own) in that runner,
capped at 4 GiB, driving the host's Docker through its socket, with Stowage's test harness:
`STOWAGE_REPO` (default `~/stowage`) holds a built `bin/stowage` and its `test/lib.sh` (zot, a kind
cluster `acc-k8s-<pid>` pulling from it, pinned kind, helm and kubectl). The runner mounts
`~/.cache` (the work directory), `~/.docker` (the registry logins, buildx's state), this tree and
Stowage's at their own paths, as the containers the suite starts are given host paths. It ships `examples/minimal`, a secret input added to its copy
and its `SESSION_SECRET` given `replace: true`,
as 1.0.0, 2.0.0 and 3.0.0, and walks create (the secret input in the release's Secret, in no file
of the root), a plan with no change, `secret_rotations` of that secret refused at plan (it does
not rotate on Kubernetes), a changed input, the upgrades to 2.0.0 and 3.0.0, a plan with
no change, 1.0.0's installer refused by the installer (state kept), the rollback to 2.0.0 (refused
first without `allow_rollback`), the state forgotten and the release imported
(`<namespace>/<release>`) with its first apply and a plan with no change, a destroy
refused by `deletion_protection` (the release kept) and destroy, checking the cluster at each step
and that no run leaves its private directory. tofu runs with a `docker` on its `PATH` that fails:
the provider reads the installer from the registry and runs it natively. It needs Docker, network access and a linux/amd64
host; `PROVIDER_BIN` runs another provider binary.

`make acc-vm` (`STOWAGE_VM_ENV=<file>`, the file Stowage's VM suites read, given at run time and
never written in the tree; `STOWAGE_REPO`, a Stowage checkout ≥ 0.35.0 with `bin/stowage` built)
runs `test/acc-vm.sh` in the same runner, capped at 4 GiB, with the host's network (TrueNAS reaches
the suite's mirror on this host's address). `test/acc-vm-run.sh` resolves the env file on the
host (it may source other files the runner does not see) and passes the variables it sets or
changes by name alone (`docker run -e NAME`, each value taken from its environment: never on a
command line, in a file or printed); `make acc-vm-names` prints those names and runs nothing. The
directory of the SSH key it names (`DEV_VM_SSH_KEY`, its `.pub` beside it) is mounted read-only
at its own path; in the runner, `STOWAGE_VM_ENV_RESOLVED=1` tells `test/acc-vm.sh` to take the
environment as it is. It ships `examples/minimal` with its kairos shape and a secret input, carries
it to a TLS mirror that asks for a sign-in, and applies `examples/guides/truenas-vm` (a copy, its
variables in `terraform.tfvars.json`, the VM's registry login and the provider's mirror login
added), tofu's `PATH` holding a `docker` that fails: the seed (the installer read from the registry
for this machine, `ctl_path`; its disk written by `disk_dir`, its ISO by xorriso), `truenas/truenas`
making the VM with Stowage's `vm truenas` steps, the first install over SSH under the one-time key
with its registry login and secret input, the VM's own key and the one-time key's retirement, a
plan with no change, a re-run, an upgrade and its reboot, the rollback (refused first without
`allow_rollback`), the install forgotten and imported (`<host>/<short>-stow`) with its first apply
under the VM's own key and a plan with no change, a destroy of the install refused by
`deletion_protection`, and the destroy (the stop step first); it prints `PASS`. The host
needs Docker, network access to TrueNAS and a linux/amd64 machine; every other tool is the
runner's.

An acceptance test, `TestAccDockerLocal`, installs a real installer on this machine's Docker
through OpenTofu: `TF_ACC=1 TF_ACC_TERRAFORM_PATH=<tofu> TF_ACC_PROVIDER_NAMESPACE=norvexlabs
TF_ACC_PROVIDER_HOST=registry.opentofu.org STOWAGE_ACC_INSTALLER=<ref@digest>
STOWAGE_ACC_WORK_DIR=<dir> go test ./internal/provider -run TestAcc`.

CI (`.github/workflows/ci.yml`) runs `make check`, `make build` and `make release-check`
(GoReleaser's `check` and a snapshot release into `dist/` — every zip, the manifest and the
checksums, unsigned and unpublished — in
GoReleaser v2.19.0's image with the Go of `GO_VERSION`) on every push to `main` and every pull
request.

## Release

A release is cut only when the maintainer decides to publish (0.1.0, 2026-11-12, is the last).
The OpenTofu registry indexes a release once its repository is submitted there, by hand; until
then a release's zips are installed as [the guide](docs/guides/install-without-registry.md) says.

For maintainers. Only a pushed `v*` tag releases (`.github/workflows/release.yml`); a push to
`main` never does.

**Once, on GitHub:** create the environment `release` (Settings → Environments) with a deployment
rule that admits tags `v*` only (no branch), and put the secrets `GPG_PRIVATE_KEY` (the release
key's armored private key) and `PASSPHRASE` (its passphrase) there — environment secrets, never
repository secrets, so a workflow run on a branch cannot read them.

1. A commit dates the top CHANGELOG.md entry: `## [x.y.z]` → `## [x.y.z] - YYYY-MM-DD`. The
   Makefile's `VERSION` is that entry's version.
2. `git tag vx.y.z` on that commit of `main`, pushed with `main`.
3. The **build** job (read-only token) refuses a tag that is not a version
   (`vX.Y.Z` or `vX.Y.Z-<pre-release>`), is not on `main`, does not name the top entry's version,
   or whose entry is undated; then runs `make check` and `make release-check`.
4. The **publish** job (environment `release`, `contents: write`) refuses a tag that no longer
   names the commit its run was started for (a tag moved to a fix: the newer run publishes), and
   a tag whose release is already published (a draft left by a failed run is replaced). It imports
   the release key from `GPG_PRIVATE_KEY` (refused unless it is the key below, and unless
   `keys/norvexlabs-gpg-public.asc` is its public half), and runs GoReleaser (`.goreleaser.yml`,
   GoReleaser v2.19.0, `GORELEASER_CURRENT_TAG` the pushed tag) with the Go of `GO_VERSION`.
   GoReleaser makes a draft release, its notes the tag's CHANGELOG.md entry, holding what the
   OpenTofu and Terraform registries read:
   - `terraform-provider-stowage_<version>_<os>_<arch>.zip`, each holding
     `terraform-provider-stowage_v<version>`, for freebsd and linux on amd64, 386, arm and arm64,
     windows on amd64, 386 and arm64, and darwin on amd64 and arm64 (13 zips);
   - `terraform-provider-stowage_<version>_manifest.json`, from `terraform-registry-manifest.json`
     (plugin protocol 6.0);
   - `terraform-provider-stowage_<version>_SHA256SUMS` over the zips and the manifest, and
     `terraform-provider-stowage_<version>_SHA256SUMS.sig`, its binary detached GPG signature by
     the release key, its passphrase from `PASSPHRASE`.

   The job then verifies the signature with `keys/norvexlabs-gpg-public.asc`, the manifest's and
   every zip's checksum, attests each zip's build provenance (a public repository's; checked as
   [SECURITY.md](SECURITY.md) says), checks again that the tag still names its commit, and publishes the draft.
   The release is made by `github-actions` with the workflow's `GITHUB_TOKEN`; nothing is
   published as a person.

The release key: fingerprint `686D3351040F9F4463D9D3AC0C705E9BAA4F4981`, RSA 4096, `Norvex Labs
<norvexlabs@gmail.com>`. Its public key is in this repository,
[`keys/norvexlabs-gpg-public.asc`](keys/norvexlabs-gpg-public.asc), and is the one the registries
are given. To check a release by hand (each step runs only once the one before succeeded, and
says why it fails: one key in the file, the release key; the signature by it alone, never your
keyring's keys; the checksums):

```bash
{ [ "$(gpg --show-keys --with-colons keys/norvexlabs-gpg-public.asc | awk -F: '$1=="pub"{n++} $1=="fpr"&&!f{f=$10} END{print n, f}')" = \
    "1 686D3351040F9F4463D9D3AC0C705E9BAA4F4981" ] || { echo "the key file is not the release key alone" >&2; false; }; } &&
gpg --dearmor <keys/norvexlabs-gpg-public.asc >release-key.gpg &&
gpgv --keyring ./release-key.gpg terraform-provider-stowage_<version>_SHA256SUMS.sig terraform-provider-stowage_<version>_SHA256SUMS &&
sha256sum --check --ignore-missing terraform-provider-stowage_<version>_SHA256SUMS &&
echo "verified" || echo "NOT VERIFIED: the step that failed said why, above" >&2
```

## Repository

| Path | |
|---|---|
| `main.go` | the plugin server |
| `internal/provider` | provider configuration; the install model (`install_*.go`, `vm_resource.go`, `k8s_resource.go`) and its three resource types, views of it (`split.go`); `stowage_vm_seed`; the data sources |
| `internal/fetch` | an installer image read from its registry for a platform, checked against the key sets a caller trusts (sigstore bundles) before its layer is streamed to a file, and the keys a release carries, with no Docker |
| `internal/installer` | the machine interface's documents, exit mapping, the targets' scripts |
| `internal/testutil` | the tests' shared helpers |
| `internal/target` | `Runner`: this machine, or the system `ssh` with a pinned host key |
| `internal/truenas` | TrueNAS's JSON-RPC API over a WebSocket, as `stowage_truenas_vm_stop` uses it: a connection from the `TRUENAS_*` variables, a job followed to its end, a VM stopped; `truenastest`, a fake TrueNAS for the tests |
| `internal/vsphere` | vCenter's REST API, as `stowage_vm_power` uses it: a session from the `VSPHERE_*` variables, a VM's power read, on and off (its guest's shutdown, then forced); `vspheretest`, a fake vCenter for the tests |
| `examples/` | provider and resource examples (read by tfplugindocs); `examples/guides/` a complete root per platform, the Docker and Kubernetes roots (`make examples-test`) |
| `.goreleaser.yml`, `terraform-registry-manifest.json` | the release's zips, checksums, signature and registry manifest |
| `.github/workflows/` | `ci.yml` (check and build), `release.yml` (a pushed tag's release) |
| `.githooks/` | the commit identity, push and private-words guards (`make hooks`) |
| `test/hooks.sh` | the hooks' test |
| `test/stack-sync.sh` | what this repository shares with Stowage, compared with a Stowage checkout (`make stack-sync`) |
| `internal/installer/testdata/machine/` | Stowage's machine objects as files, every field set (its `internal/install/testdata/machine`), each document the provider decodes checked against them |
| `test/acc-docker.sh`, `test/acc-k8s.sh`, `test/acc-vm.sh`, `test/acc-libvirt.sh` | the acceptance tests (`make acc-docker`, `acc-k8s`, `acc-vm`, `acc-libvirt`); `test/acc.Dockerfile` their runner, `test/acc-vm-run.sh` acc-vm's launcher, `test/libvirtd/` the libvirtd container acc-libvirt applies against |
| `test/examples.sh` | the example roots' `tofu validate` and `tofu test` (`make examples-test`) |
| `test/tofu.sh`, `test/schema.sh` | the pinned OpenTofu; the provider's schema by it (`make docs`) |
| `keys/` | the release key's public half |
| `docs/` | the reference documentation `make docs` generates; `docs/img/` the logo, mark, icons and the repository's social preview |

Licence: Apache-2.0.
