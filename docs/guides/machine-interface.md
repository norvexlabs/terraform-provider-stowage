---
page_title: "The machine interface, as read - stowage"
subcategory: "Guides"
description: |-
  How the provider reads a Stowage installer: its JSON documents, exit status and formats.
---

# The machine interface, as read

The interface is Stowage's, and [its machine interface page](https://github.com/norvexlabs/stowage/blob/main/docs/machine-interface.md) defines it: every document's
fields, the formats, the exit status. This page says how the provider reads it: what each answer
does to a plan, an apply and the state, and the Stowage release each field it reads needs.

- A verb (install and re-run, `upgrade`, `rollback`, `uninstall`) runs with `--json`: its
  standard output is one object, `{format, result, release, refused}`; its text goes to standard
  error. Every verb runs after a `describe --json` of the installer it runs (the fetched one, or
  the kept one), so an installer without the machine interface is stopped there: a `describe`
  exiting 1 (cobra's unknown command, as such an installer answers) says that an installer made
  by Stowage before 0.34.0 has none; another exit says nothing of the installer's age. A released
  installer cannot be changed after the fact, so the hint is all the provider can say: it never
  takes such an installer for one it reads.
- The installer's exit status:
  - **0** with the object, `result` `done` or `nothing`, no `refused`: success. State is then what
    `status --json` reads (`nothing` — the install already runs that release — changes nothing).
  - **3** with the object, `result` `nothing` and `refused.reason` set: refused before anything
    changed. The diagnostic's summary is `refused.reason`; its detail is `refused.fix` (advice for
    you: the provider shows it and never runs it), then `<step> was refused by the installer
    (<verb>, exit 3) before anything changed on the target`. That step saves no state (a refused
    upgrade after a re-run keeps the re-run's state, as a failed one does).
  - any other exit: failed, whatever standard output holds (a failure prints no object), with
    the end of its error output (4 KiB). Exit 255 is noted as possibly ssh's own failure.
  - A read (`status --json`, `vm seed --json`) refused prints `{format, refused}` alone on
    standard output with exit 3; `refused.absent` (`true`) says no install is there (no install in
    the directory, no helm release in the namespace), which the provider takes for "none": a
    create installs, a read removes the resource, a delete is done. Any other refusal of a read is
    an error.
  - Exit 0 or 3 without exactly that object — none, text, data before or after it, a `result`
    other than `done`/`nothing`, a refusal with exit 0, exit 3 without a refusal or with `result`
    `done`, a `release` without `version` — is a failure naming the breach (`the installer breaks
    the machine interface`), never a refusal or a success.
- On a VM, the event journal (`<short>-stow events --after N --json`, one entry per line, each
  with its `kind`) is read after an upgrade's or a rollback's reboot for the health gate's
  `boot.judged` verdicts; a line that is not an entry, or a run that fails, is an error the wait
  tries again.
- **Unknown fields are tolerated** (an installer adds fields without moving `format`); a known
  field of the wrong type, data after the object, a missing `name` or `version`, and a
  `describe` `short_name` that is not one path element (`[a-z0-9][a-z0-9._-]*`) are errors.
- **An unknown `format` is refused**: missing from `describe`, `status --json` or a verb's result
  (an installer older than Stowage 0.34.0), newer than 1 (upgrade the provider), or any other.
- **Stowage 0.35.0 or later**: `status --json` listing every input key an install records, the
  settings its first install recorded (`registry`, `short_name`, `address`, `registry_ca`), the
  refusals' `absent`, `describe`'s `routes`, `k8s --image-pull-login`, and `vm seed`'s
  `meta_data`, sizes, `disk_file`, `--await-secrets` and `--tls byo`, and the VM's `<short>-stow
  host-key --json` are read as Stowage 0.35.0
  gives them. An installer of Stowage 0.34.0 speaks format 1 without them: its `describe` lists no
  `routes`, which is refused (`no routes: the installer predates the machine interface this
  provider reads`), before any verb; an install whose kept installer is one is refused at its
  update or destroy, naming the hand upgrade that moves it on (its kept `<short>-stow upgrade
  --version V`; on Kubernetes the release's own `k8s upgrade --version V`, on a VM `sudo
  <short>-stow upgrade --version V`), after which the provider drives it.
- **Stowage 0.46.0 or later**: `describe --json` `secrets` (each generated secret's key and its
  `rotate` way per shape: `passes`, `replace` or `none`) is what `secret_rotations` is checked
  against; a `describe` without it (`null`) takes no `secret_rotations`. `secrets rotate` has no
  `--json`: its exit status alone is read (0 done, 3 refused, its reason the last line of standard
  error; any other a failure, its standard error's tail in the diagnostic).
- **Stowage 0.40.0 or later**: `status --json --values` (a refresh reads it) adds `pull_login`
  and `pull_login_error` (whether the install holds its own registry login), and in the ACME modes
  `acme_ca` and `acme_ca_root` (`sha256:<hex>`) with `acme_ca_root_error`; `vm seed --json` adds
  `size`, `firewall` and `await_given`, and a VM's status `reset_failed`; the installer image is
  an index of one entry per platform, which `stowage_vm_seed` and the Kubernetes runs read for
  the machine's own. An installer before 0.40.0 tells none of them: the values are not read back,
  `size` and `firewall` are null, and its one linux/amd64 image is taken on linux/amd64 alone.
- **Stowage 0.58.0 or later**: `vm seed --json` adds `capabilities`, which `stowage_vm_seed`
  gives as it is (null before: an installer that gives no `capabilities` key tells nothing).
- **Stowage 0.77.0 or later**: `describe --json` `capabilities` names `backup-open` (`backup config`
  takes `--open` and `--close`), which `backup.open` needs, and `upgrade-metered` (a VM's `upgrade`
  takes `--metered`), which `allow_metered` needs: a plan refuses them of an installer that does not
  name them, one built by 0.74.0 to 0.76.1, which has the flags, included.
- **Stowage 0.53.0 or later**: `vm seed --json` on `--platform metal-ipxe` (with `--device`,
  `--base-url` and `--network boot`) adds `netboot` (`base_url`, `script_name`, `boot_script`,
  `config_url`, `user_data_name`, `kernel_name`, `initrd_name`, `rootfs_name`, with a CA
  `ca_name` and `ca_pem`, with `--disk-dir` `files`) and gives no `disk_file`. A `netboot` whose
  `base_url` is not https, with a name or `boot_script` missing, `ca_name` without `ca_pem` (or
  the reverse), or a file not by an absolute path breaks the machine interface. An earlier
  installer knows neither the platform nor `--base-url`, and refuses them.
- A decrypted `secrets_wo`'s `export: true` is read at plan, as Stowage's machine interface
  defines it ("A secrets file's export mark"): with `restore` on a create, a file without it is
  refused (a new install's secrets make a plain install, which awaits no restore); on a VM an
  earlier apply installed and `status --json` says was not made again (no `made_again`, no
  `restore_awaited`), a file without it is refused (the installer refuses `--secrets` on an
  install that exists). Only that key is read: the rest of the file is the installer's to judge.
- The verbs without `--json` the provider runs on a VM (`registry-login FILE`, `network attach`,
  `reboot`) are read by their exit alone: 0 done, 3 refused (the diagnostic's summary the last
  line of their standard error), any other failed.
- An imported VM's first apply reads `sudo -n <short>-stow network --json` (its `roles`: each
  role, the MAC of the NIC named so, its addresses, its `override`'s `mode` and `address`; any
  exit but 0 is "not read").
- `status --json`'s `installed.installer` (the installer image by the digest the release's signed
  manifest gives) is where an upgrade reads the keys of the release installed: that installer's
  payload ([trust](trust.md)); when its registry cannot give it, on Docker, the payload of the
  installer the install keeps (`<dir>/<short>-stow`), whose appended payload's `keys/` the provider
  reads as Stowage's [publisher page](https://github.com/norvexlabs/stowage/blob/main/docs/publisher.md)
  lays it out ("To verify an image").

The provider's tests check each document it reads against Stowage's own files of them (every field
set, as the installer prints it): a key the provider reads is one Stowage prints, with the type it
reads.
