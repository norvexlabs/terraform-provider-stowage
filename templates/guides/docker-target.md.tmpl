---
page_title: "The Docker target - stowage"
subcategory: "Guides"
description: |-
  What each operation of stowage_docker_install runs on a Docker host, and how SSH reaches it.
---

# The Docker target

Every remote command is one `sh -c` script with its values as positional arguments, quoted for
the remote shell; nothing secret is ever an argument. Each sets `STOWAGE_PINNED=1` for the program
it runs: the bootstrap script runs the release the provider pinned by digest, whatever its
channel's latest release (from Stowage 0.73.0, a script run without it refuses, exit 1, when its
channel has a later release). On the machine running OpenTofu (no `host`)
the installer runs with OpenTofu's environment but for the variables named as an input the
installer declares (those it reads before an answers file), each left out of the program's
environment before it starts — but those the run
needs itself, the Kubernetes target's list below; an input of one of those names while the
environment sets it is refused, a key of `given_wo`'s `inputs` included (`<KEY> comes from the
environment`). The scripts' own variables are named `__stowage_*`, so an exported variable of
another name reaches the installer unchanged. Over ssh no environment is carried.

- **Create**: with the provider's `public_keys`, the installer is first checked on the machine
  running OpenTofu ([trust](trust.md)): every platform's image of its index signed by one of them,
  and its release carrying keys of its own, read from the registry with no layer stored; one that
  is not is an error before the target fetches anything (`Checking the installer's signature`).
  Without them, the digest alone is trusted (a plan warning says so). Then
  `docker run --rm <installer> > <work_dir>/<name>.sh` (written through a temporary
  file, so a failed fetch leaves no half script), the bootstrap script's `describe --json` (its
  `format` checked, its `name` compared, its shapes must include `docker` when it lists any, its
  `short_name` recorded); with `work_dir` left out, the home resolved (`$HOME`, or `cd` there and `pwd -L`, as the `work_dir` row says; a
  failure is an error before anything runs); then its `status --json --dir ./<name>`: a refusal
  whose object says `absent` (no install in the directory) is a fresh install, any other refusal
  an error; an install of another project is an error;
  an install of the project already
  there (a create that failed or timed out after the install began, or an install a destroy
  kept with its data) is a warning (`An install is already there`), and the install below runs
  without `--secrets`, without `--kit` and `--kit-code-file` once an install exists (with them
  while nothing is installed yet: a first install left unfinished, which the re-run finishes,
  and which the installer's re-run takes `--kit` for; the warning names the kit only when
  `kit_wo` is given), and without those of `--address`,
  `--registry` and `--registry-ca` that `describe` lists in `first_install_only`, which the
  installer's re-run refuses: the install
  keeps the ones it recorded, which must be the configuration's — an `address` given, the
  provider's `registry` or `registry_ca` (by digest) other than the ones its `status --json`
  reports is an error before anything runs (`The install there was made otherwise`, naming each);
  another release's install there is the installer's to refuse
  (its re-run runs the release it carries alone, exit 3). Then
  `sh <name>.sh --no-input --json --dir ./<name> [--set K=V]… [--tls] [--domains] [--ports]
  [--address] [--registry] [--acme-ca URL]`, with `--answers`, `--given`, `--secrets`,
  `--registry-ca`, `--acme-ca-root` (`acme_ca_root`), `--registry-login-file`
  (`registry_login_wo`) and `--kit` with `--kit-code-file` (`kit_wo`, `kit_code_wo`) files sent on
  standard input as a tar into a private (0700) temporary directory removed afterwards;
  then `status --json`, read again every 10 seconds while it reports `installing` (the first
  install not finished) until it no longer does, within the create timeout. A failed or refused
  create, an `install_failed` and a timeout save no state: applying again runs the installer
  again on the install left, which finishes it (the installer refuses a run while another holds
  the install; a destroy cannot clean what state does not hold).
- **The kept installer** is `<work_dir>/<name>/<short_name>-stow` (`short_name` from `describe`),
  else, when that file is missing or not executable (a release that renamed its installer), the
  one `*-stow` executable there; none or two is an error. A `short_name` in state that is not one
  path element is an error naming the re-import. It runs with `--dir ./<name>` after its arguments
  (not `describe`), and with files on standard input as the install does.
- **Read**: the kept installer's `status --json --values` (the values read back: a login the
  install no longer holds — `pull_login` false — takes `registry_login_wo_version` out of state,
  and in the `acme` and `dns-cloudflare` modes `acme_ca` and `acme_ca_root`, its digest, are read,
  so the next plan gives what changed again; an installer before Stowage 0.38.0 is read without
  `--values`). A missing install directory removes the
  resource from state (the script exits 100 with `stowage-provider: no install directory` as
  the last line of stderr, after an SSH banner, and nothing on stdout; any other exit 100 is a
  failure), and so does the installer's refusal saying `absent`. What the first install recorded
  goes to state: `registry_ca_digest`, `short_name`, and `address` or `registry` where state's
  differ from the install's (above). A release other than the configured one
  (`installed.installer`) replaces `installer` in state, so the next plan shows the change back.
  When `status` lists the recorded input keys — every key the install records, whichever release
  declared it — a key of `inputs` with a non-empty value it does not list is removed from state, so
  the next plan gives it again. `inputs` absent (unknown to the installer) removes nothing. An imported
  remote state (no `known_hosts_line` yet) is not read: the configuration's connection reads it at
  the first apply.
  A read ssh fails (exit 255) is an error, and the install stays in state whatever ssh met:
  nothing a read sees tells a host gone for good from one down for a while. A read connects as
  state holds the connection; ssh's message picks the summary and the way on: its refusal of the
  login (`user@host: Permission denied (publickey,…)`, its authentication methods listed, none
  when the server offers none; after a key file it could not load, `Load key …`, too; or the
  server's disconnect, `Received disconnect from <host> port <port>:2: Too many authentication
  failures` past its MaxAuthTries or `…:14: No supported authentication methods available`, `from
  <host>: 2: …` before OpenSSH 7.3) — `ssh's login to the Docker host <host> was
  refused` (a fix outside the configuration — the agent's keys, ssh_config's IdentityFile
  entries, the keys the host accepts or its MaxAuthTries — or of the provider's `private_key_file`
  or `STOWAGE_PRIVATE_KEY_FILE`, which no state holds: plan again; a fix of `user` or `private_key_file`: `tofu apply -refresh=false`, which
  saves a change of the connection alone without running anything on the target, then plan; a key that needs a passphrase logs in only through an ssh agent holding it, `ssh-add <file>`, as ssh runs asking nothing — an apply's refused login says so too); `Host key verification failed` or a changed identification — `The Docker host <host>
  serves another host key` (the new key, checked on its console, in `known_hosts_line`, then
  `tofu apply -refresh=false` the same way); anything else, a program's own `Permission denied
  (os error 13)` included — `Cannot reach the Docker host <host> to read the install` (plan again once it
  answers). Each detail ends on the ways common to all: only once the host is known to be gone,
  `tofu state rm` (nothing runs on the target, the next apply installs again, and state's record
  of the install — its previous release, its inputs — is lost); one plan without the read, `tofu
  plan -refresh=false`.
- **Update**: a change of the provider's own settings alone (the connection,
  `deletion_protection`, `delete_data`, `allow_rollback`, `timeouts`) is saved without touching
  the target. Any other change, in this order:
  1. `status --json` and the kept installer's `describe --json` (the running release's inputs and
     routes), the kept installer found by the short name `status` reports. No install directory
     is an error; a kept installer of another project too. Then the configuration's `address`,
     the provider's `registry` and `registry_ca` are compared with what the install recorded, each
     left out meaning its default (`127.0.0.1`, the release's own registry by the kept
     installer's `describe`, no CA), as a create over an install does: another is an error before
     anything runs (`The install was made otherwise`) — an imported state's first apply, or a
     setting the plan could not tell.
  2. The release to reach: none when `installed.installer` is the desired `installer`; `rollback`
     when it is `previous.installer` (with `allow_rollback`); else the new installer is checked
     ([trust](trust.md)) against the keys of the release installed — those its installer
     carries, the image `status --json` records as `installed.installer` (else state's
     `installer`), read from the registry on the machine running OpenTofu (kept in the provider's
     cache by its digest, `keys.json`); when the registry cannot give them, those of the
     installer the install keeps on the target, `<dir>/<short>-stow`'s payload (`keys/`), read
     over the connection (`tail -c` of the file's trailer and payload; a warning, `The keys of the
     release installed were read on the target`). Neither readable, without the provider's
     `public_keys`, is an error naming both and the fixes (that registry reachable, the kept
     installer put back, or `public_keys` set), before anything is fetched or run on the target —
     the plan's dry run makes no plan directory either (`The keys of the release installed cannot
     be read`); with `public_keys`, a warning of the same summary, and the new installer is checked
     against `public_keys` alone — and the provider's `public_keys` when given: every
     platform's image of its index signed by one key of each, its release carrying keys; an
     installer that is not is an error before the target fetches it (`Checking the installer's
     signature`). A release installed that carries no key, read from either source, asks
     nothing, said in a warning (`The release installed carries no key`: the upgrade is checked by
     the provider's `public_keys` alone, or by its digest alone without them). When neither the
     install nor state names the installer installed, an upgrade is refused (`The keys of the
     release installed cannot be told`, naming the kept installer's `upgrade --version V`, which
     checks it): without `public_keys` before anything is fetched or run on the target (nothing
     would check the new installer, so not even the same release is taken over); with them, the
     new one is read under `public_keys` alone, the same release taken over. Then it is fetched
     (`<name>.sh` written again, as at create) and described — another project, or no `docker`
     shape, is an error — and when it carries the release installed (the same `version` and
     `revision`) there is nothing to upgrade — an error when the install records another digest of
     its installer (`installer is another digest of the release installed`, naming the one to set:
     Read would put it back at every refresh) — else its `upgrade` runs (the installer refuses an
     older release: exit 3, the diagnostic). What the read of the keys says otherwise (its
     warnings, and the refusal of keys that cannot be told) comes after that: the same release
     stays, or its other digest is refused, first.
  3. The **re-run** of the running release, when there is anything to give it: `<short>-stow
     --no-input --json [--set K=V]… [--tls] [--domains] [--ports] [--acme-ca URL|none]
     [--acme-ca-root none] --dir ./<name>`, the secret inputs as `--answers`, a changed
     `acme_ca_root` as `--acme-ca-root` and, when `registry_login_wo_version` changed,
     `registry_login_wo` as `--registry-login-file`, on standard input. It takes each input of `inputs` changed or added
     that the running release declares (every one without an upgrade), each input taken out that
     the running release declares (`--set KEY=`; with an upgrade, only one the new release still
     declares: the upgrade drops the others), the secret
     inputs the running release declares when `secret_inputs_wo_version` changed, the changed
     `tls`, the changed and added `domains`, and the changed and added `ports` but those of a route
     only the new release has. When a release change follows, state is saved here: the release still the old one,
     `inputs` and `ports` as the re-run applied them. A failed or refused re-run changes no state.
  4. The **upgrade**: `sh <name>.sh upgrade --no-input --json --dir ./<name> [--set K=V]…
     [--ports]`, given the inputs the running release does not declare (those the new release
     adds; the installer refuses any other), the secret inputs it does not declare (`--answers`,
     sent with every upgrade), and the ports of the routes the new release adds (its `describe`
     `routes` against the running release's). Or the
     **rollback**, which goes alone: a change of inputs, secret inputs, TLS mode, domains or ports
     with it is an error before anything runs (`a rollback goes alone`), and so is a rollback of an
     imported install never applied (`a rollback of an imported install`: apply first with the
     release it runs): `<short>-stow rollback --json --dir ./<name>`. A failure leaves step 3's state,
     so the next plan shows the release change alone.
  5. `status --json` fills the computed attributes; one that cannot be read keeps state's, with
     the error.
  6. The **rotations**, when `secret_rotations` adds a key or changes a number (alone, the steps before
     are skipped): the kept
     installer's `describe --json` (its `secrets`, the ways kept in the resource's private state
     for the next plans), every key added or changed checked against it (none rotated if one is
     refused), the added recorded, then for each changed key, in key order, `<short>-stow secrets
     rotate KEY --yes --no-input --dir ./<name>` (`replace`) or `… --stage`, `…` and `… --finish`
     (`passes`), its number saved once it rotated. Steps 1–5 run first and are saved: a rotation
     that fails leaves their state, its number not recorded. With nothing to rotate, `secret_rotations` set, an
     update after which the ways kept are not the running release's (it changed the release, or
     none were kept) reads its `describe` for those ways alone; a read that fails is a warning.
- **Import**: `tofu import stowage_docker_install.x '[<host>:]<work_dir>/<name>/<short>-stow'`, the
  installer the install keeps (`ls <work_dir>/<name>/*-stow`), `<work_dir>` an absolute, clean
  path, or left out (`<name>/<short>-stow`, or `./<name>/…`) for the SSH user's home (another
  relative one is refused); a host is what comes before the
  first colon when no slash does (an `@` is refused: the user comes from the configuration).
  State records the target, the directory and `short_name`, `deletion_protection = true`; the first apply, with the configuration's connection, reads the install's recorded values (`status --json --values`, Stowage 0.38.0 or later) and re-runs it with what differs alone: an input, `tls`, domain or port the configuration gives that the install records otherwise (a recorded value the configuration leaves out is kept, never emptied), and a secret input the install does not record (one it records is kept, not compared: bump `secret_inputs_wo_version` later to send it); a configuration that matches re-runs nothing. A TLS mode the install serves that the configuration leaves out (loopback mode), or the reverse, is refused (`the install serves a TLS mode` / `the install serves loopback mode`): moving between them is a new install. An installer before 0.38.0 refuses `--values`: status is read without it and every configured value is given to the re-run. With `plan_dry_run` the plan says which: `Taking over the install: its values match`, `… its values differ` (the keys, never a value) or `… its values are not known`; an import whose `work_dir` is the SSH user's home is read at apply alone (`… its values are not read at plan`). Beside a release change whose new installer the plan does not read (a re-run certain whatever it is), the report tells apart what the running release does not declare (`The running release does not declare …: the new release's upgrade gives what it declares, the re-run refuses the rest`): that release's upgrade gives it, or the re-run refuses it if the release does not change. The report names what the upgrade gives too. Beside a release change, a domain for a route the running release does not have is refused (`a domain added with a release change`), at plan with `plan_dry_run` as at apply, as for any state: the new release's route takes its domain from its domain input. The update above then runs as for any state, and the apply records the provider's
  `registry`. A rollback of an imported install is refused, at plan with `plan_dry_run` as at
  apply (`a rollback of an imported install`).
- **Delete**: refused while `deletion_protection`; else the kept installer's `describe --json`
  (an installer without the machine interface stops there, before `uninstall` is given `--json`),
  then `<short>-stow uninstall --yes --no-input --json [--data] --dir ./<name>`. An install
  directory already gone is success, and runs nothing; so is the installer's refusal saying
  `absent`.

## A machine made again

A lost host's install is made again in one apply from its `secrets export` and a backup:
`secrets_wo` (the decrypted export), `backup` (the settings its backups are written with) and
`restore` (the backup to load), with `restore_identity_wo`.

- **`backup`** declares the install's backup settings: `destination` with
  `backup_rclone_config_wo` (the rclone config, write-only), or `keep_local` (the backups kept on
  the host, which a tool reaching it over SSH pulls; Stowage 0.47.0 or later), with `recipients`,
  and `retention_days`, `schedule`, `profile`, `locked` and `open` (left out, the install's; `open` needs a release built by Stowage 0.77.0 or later, whose installer names the capability `backup-open`: another is refused at plan, `backup.open needs a newer release`. The plan of a create, or of a change of `installer`, reads the release's installer on this machine, the host not reached; any other plan that sets the settings reads the one the install keeps, on the host. One it cannot read is a warning, `Whether the release takes backup.open is not checked yet`: a create then checks it before it installs, and an update's `backup config` is refused by an installer that does not know the flag, the settings kept as they were. The plan waits at most 10 minutes for an installer or a host that does not answer, then warns so. With a restore an earlier create left pending, the installer the install runs now sets them, before a release change: a replacement asked for (`-replace`) is then refused by it too, so take `open` out for that apply). A create
  sets them after the install, and an update whenever they or `backup_rclone_config_wo_version`
  change, after the release's steps and before the rotations: `<short>-stow backup config … --json --dir ./<name>`, the flags given and the
  rclone config a file on standard input. A refresh reads them back (`backup config --json`): one
  changed on the target shows in the next plan, and an rclone config the install does not hold,
  or holds from the app socket (which it never runs), takes `backup_rclone_config_wo_version` out
  of state, so the next plan sends it again. Left out, the provider neither reads nor changes the
  settings; taken out, it stops managing them and changes nothing. Refused at validate: neither
  or both of `destination` and `keep_local` (both known only at apply: refused there, the step
  left pending), a `keep_local` below 1, `backup_rclone_config_wo`
  with `keep_local`, without `backup` or without its version (which sends it again), the version
  without it. The provider runs no backup: the install's schedule
  does, and an upgrade takes one first.
- **`restore`** loads `object` (its name in the destination, `backup list`) in the create, after
  the install and the settings: `<short>-stow restore OBJECT --yes [--unrecorded] --dir ./<name>`, the identity a file on standard input; the installer then
  runs the provision hook on the restored data. **A restore never loads over an install's own
  data**: it runs only while the install awaits its data — `status --json` `restore_awaited`
  (from Stowage 0.48.0 every install made by `--secrets` whose release runs backups or whose
  hook is given the export's provision values; before, only the latter) or `volumes_split` — read right before it; else it is dropped with a warning
  (`Not restored: the install does not await its data`). From Stowage 0.59.2 an install made by `--secrets` that awaits its data
  starts without waiting for its stack to be ready (a service whose readiness hangs on the data
  the backup holds no longer fails the create's install); the restore brings the stack up and
  waits for it, and fails when it does not become ready (an error, the restore kept pending and run again, as below, only while the install still awaits its data). An install already in the directory is run again without `secrets_wo` (its re-run), and restored only while it awaits its data. Refused at validate:
  `restore_identity_wo` without `restore`, an `object` that could read as a flag (a leading `-`)
  or holds a blank; at plan, a `restore` in a create without `secrets_wo` (`restore without
  secrets_wo`), with one that reads as a secrets file without `export: true` (`secrets_wo is no
  secrets export`: a new install's, or an export an installer built with Stowage 0.48.0 or earlier
  wrote: add the line `export: true` for an installer built with 0.49.0 or later), with an empty one, or without `restore_identity_wo`. The old install's records of
  its backups' digests went with it. From Stowage 0.74.0 a backup carries a seal, which proves it
  to an install made from an export that holds `STOWAGE_BACKUP_KEY`: `restore` then needs no
  `unrecorded`. A backup taken by an earlier release, or an export without that key, needs
  `unrecorded = true`, which loads the backup unchecked. The create's
  timeout (`timeouts.create`) bounds the install and the restore together: raise it for a large
  backup.
- **A step that fails** in the create is a warning, not an error (an error would taint the
  install, whose replacement is a destroy): the install is recorded, the steps left are kept in
  the resource's private state, and the next plan shows an update (`status` unknown; with the settings pending, the `backup` attributes the install fills — `retention_days`, `schedule`, `profile`, `locked`, `open` — unknown when the configuration leaves them out) that runs
  them again — the settings, then the restore — with the configuration's values then, so a wrong
  `object` or identity is fixed in between (`restore_identity_wo` missing then is refused at
  plan). The restore again passes the same check right before it: one cut short may have
  finished on the target, and is then dropped, never run over data since. **A pending restore
  runs before the rest of the update**: when the update also upgrades or rolls back, the restore
  runs right after the running release's re-run (the inputs it changes) and before that step,
  after the backup settings due (left pending, or changed by the plan: the restore reads the
  destination they give), as in the create; a rotation (`secret_rotations`) always
  after it; a restore that fails stops the update there, nothing after it run (the next plan shows
  the change again). The order holds with every Stowage version: `restore` refuses a backup not
  taken from the release the install runs, so it loads the old machine's backup into the release
  that took it, before the release changes. In an update, a step
  that fails is an error, still kept; settings it could not set keep state's, so the next plan
  shows the change again. A pending restore taken out of the configuration is dropped, nothing
  read. Once the restore succeeded it never runs again: a later change of `restore` is recorded
  with a warning (`restore is taken at create alone`), and nothing is restored.

## SSH

The system `ssh` runs with `BatchMode=yes`, `StrictHostKeyChecking=yes`, a private 0600
`known_hosts` file (in a 0700 temporary directory, removed after the run) holding the given key
(on a VM, the keys it may serve: see `seed_boot_id`) under `HostKeyAlias=stowage-target`, `GlobalKnownHostsFile=/dev/null`, `HashKnownHosts=no`, `KnownHostsCommand=none`,
`CheckHostIP=no`, `UpdateHostKeys=no`, `VerifyHostKeyDNS=no` (no SSHFP record trusted),
`ControlMaster=no` and `ControlPath=none` (no connection another ssh opened is reused),
`ConnectTimeout=30`, and with a key file `IdentitiesOnly=yes`. The user's `~/.ssh/config` still
applies to everything else (a `ProxyJump`, for one). Output is kept up to 16 MiB per stream. These
are the trust options Stowage's own ssh takes (its `vm` verbs over SSH).

Before the first run on a host, `ssh -G` reads these options without connecting (once per host in
an OpenTofu run). An ssh that does not know `KnownHostsCommand` (before OpenSSH 8.5: older Windows
builds' built-in ssh, RHEL 8) never runs a known-hosts
command, so the option is left out for it; any other option ssh refuses stops the apply there,
before a connection, with ssh's message and the fix: correct the `~/.ssh/config` or
`/etc/ssh/ssh_config` line it names, or use an ssh that reads these options. The private
`known_hosts` file's directory is in the system's temporary directory (`TMPDIR`; on Windows `TMP`
or `TEMP`); one whose path holds a `"`, `%`, `$` or `\`, which ssh reads as quoting or expands, is
refused.

A program on a remote target runs as the login shell parses its command line, each word quoted
for a POSIX shell (`sh`, `bash`, `dash`, `zsh`, `ksh`): a csh-family login shell is not one.
A run cut by its timeout kills the local `ssh` (or, on this machine, the program it started, the
`sh` running a script — the programs that script started go on), then waits at
most 10 seconds for its output to close; so does a program that exited while one it started holds
the output, which keeps its exit status — what that process writes meanwhile is part of the output,
which a `--json` reader then refuses as data after the object (an installer's verbs start none
that write to it). The output is never staged in a file, so a secret a verb prints (`vm seed`'s
host key) reaches no disk, and a verb whose machine reboots right after its result (the VM's
upgrade and rollback) has it read before. A cut run does not stop the program on a remote target,
by design: an install or upgrade stopped halfway would be left half done, while one cut there goes
on and the installer refuses another run until it ends (the next apply then says so).
The target's Docker daemon must trust a mirror's CA itself to fetch the installer image (its
`/etc/docker/certs.d`): the provider never changes a daemon's configuration, which every
container on the host shares.

