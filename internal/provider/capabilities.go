package provider

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/norvexlabs/terraform-provider-stowage/internal/installer"
)

// openPath is backup.open, whose refusals name it.
var openPath = path.Root("backup").AtName("open")

// openIn says whether backup, the configuration's block, gives open: false while it is not known
// yet, as it may be null (OpenTofu plans again at apply, with it known).
func openIn(backup types.Object) bool {
	if !known(backup) {
		return false
	}
	v, ok := backup.Attributes()["open"]
	return ok && known(v)
}

// refuseOpen refuses backup.open of a release (desc) whose installer does not name the capability
// backup-open; then, when given, says what was or was not done. False when it names it.
func refuseOpen(diags *diag.Diagnostics, desc *installer.Describe, then string) bool {
	if slices.Contains(desc.Capabilities, installer.CapBackupOpen) {
		return false
	}
	diags.AddAttributeError(openPath, "backup.open needs a newer release",
		fmt.Sprintf("%s %s was built by Stowage %s, whose installer does not name the capability %s: backup.open needs a release built by Stowage %s or later. Take open out of backup, or move to such a release first.%s",
			desc.Name, desc.Release.Version, cmp.Or(desc.StowageVersion, "(unrecorded)"), installer.CapBackupOpen, installer.BackupOpenMinStowage, then))
	return true
}

// openUnread is the warning of a plan that could not tell whether the installer that sets
// backup.open names its capability: then says what the apply does.
func openUnread(diags *diag.Diagnostics, why, then string) {
	diags.AddAttributeWarning(openPath, "Whether the release takes backup.open is not checked yet",
		fmt.Sprintf("%s. backup.open needs a release built by Stowage %s or later, whose installer names the capability %s: %s", why, installer.BackupOpenMinStowage, installer.CapBackupOpen, then))
}

const (
	// openCreateThen is what a create does of an open its plan did not check.
	openCreateThen = "the create reads it before it installs, and refuses open there, nothing installed, when it is not named."
	// nothingInstalled ends a create's refusal.
	nothingInstalled = " Nothing was installed."
	// openUpdateThen is the same of an update.
	openUpdateThen = "an older installer refuses the backup settings at apply, after any change of the release, and the install keeps the settings it had. Apply without open first to be sure of the release. When the plan replaces the resource, its create checks open before it installs instead."
)

// replacedToo ends the refusal of attr that rests on the release changing in place: OpenTofu plans a
// replacement it was asked for (-replace, replace_triggered_by) as an update first, which the
// provider cannot tell from one, and stops at that update's error.
func replacedToo(attr string) string {
	return fmt.Sprintf(" When this plan replaces the resource (-replace, replace_triggered_by), nothing is upgraded, but OpenTofu plans it as this update first: take %s out for that apply, and give it back after.", attr)
}

// planBound is ctx ended at the bound of a plan's reads for its capabilities (PlanTimeout).
func (d *Data) planBound(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, cmp.Or(d.PlanTimeout, planDryRunTimeout))
}

// planOpenCreate refuses, at a create's plan, a backup.open the release does not take: on Docker
// the installer is read on this machine, as the host may not exist yet; a VM's is its OS's, which
// no create's plan reaches, so the apply checks it before it installs.
func (r *installResource) planOpenCreate(ctx context.Context, plan, cfg *installModel, diags *diag.Diagnostics) {
	if r.data == nil || diags.HasError() || !openIn(cfg.Backup) {
		return
	}
	if plan.VM != nil {
		openUnread(diags, "The installer is the VM's own, which a create's plan does not reach (stowage_vm_seed's capabilities tells it once seeded)", openCreateThen)
		return
	}
	ctx, cancel := r.data.planBound(ctx)
	defer cancel()
	desc, err := r.releaseDescribe(ctx, plan, nil)
	if err != nil {
		openUnread(diags, "The installer was not read: "+err.Error(), openCreateThen)
		return
	}
	refuseOpen(diags, desc, "")
}

// planCapabilities refuses, at an update's plan, what the installer that would run it does not
// name: backup.open when the update sets the backup settings, and allow_metered when it upgrades a
// VM. It reaches the target only for a plan that needs one of them, and a target or a release it
// cannot read is a warning: the apply is refused then.
func (r *installResource) planCapabilities(ctx context.Context, req resource.ModifyPlanRequest, plan, state *installModel, config types.Object, diags *diag.Diagnostics) {
	if r.data == nil || diags.HasError() {
		return
	}
	pending := getBackupPending(ctx, req.Private)
	open := openIn(config) && backupDue(plan, state, pending)
	ctx, cancel := r.data.planBound(ctx)
	defer cancel()
	switch {
	case plan.VM != nil && state.VM != nil:
		r.planVMCapabilities(ctx, plan, state, open, pending.Restore, diags)
	case plan.Docker != nil && state.Docker != nil && open:
		// A restore left pending sets the settings before the release changes (restoreFirst).
		read, then := func() (*installer.Describe, error) { return r.releaseDescribe(ctx, plan, state) }, ""
		same := plan.Installer.Equal(state.Installer) && !imported(state)
		if pending.Restore && !same {
			then = replacedToo("open")
		}
		if pending.Restore || same {
			read = func() (*installer.Describe, error) { return r.keptDescribe(ctx, plan, state) }
		}
		desc, err := read()
		if err != nil {
			openUnread(diags, "The installer was not read: "+err.Error(), openUpdateThen)
			return
		}
		refuseOpen(diags, desc, then)
	}
}

// planVMCapabilities is planCapabilities on a VM: its OS's installer runs the upgrade, and the
// backup settings too unless the release changes before them (restoring: they are set first).
func (r *installResource) planVMCapabilities(ctx context.Context, plan, state *installModel, open, restoring bool, diags *diag.Diagnostics) {
	moves := !plan.VM.Version.Equal(state.VM.Version) || imported(state)
	metered := moves && known(plan.VM.Version) && plan.VM.AllowMetered.ValueBool()
	if !open && !metered {
		return
	}
	at := path.Root("vm").AtName("allow_metered")
	unread := func(err error) {
		if open {
			openUnread(diags, "The VM's installer was not read: "+err.Error(), openUpdateThen)
		}
		if metered {
			diags.AddAttributeWarning(at, "Whether the VM takes allow_metered is not checked yet",
				fmt.Sprintf("The VM was not read: %v. If the plan upgrades it, allow_metered needs an OS built by Stowage %s or later, whose installer names the capability %s: the upgrade is refused at apply by an OS that does not know --metered, the VM's release unchanged.",
					err, installer.MeteredMinStowage, installer.CapUpgradeMetered))
		}
	}
	vm := *plan.VM
	for _, v := range []interface{ IsUnknown() bool }{vm.Host, vm.Port, vm.User, vm.PrivateKeyFile, vm.KnownHostsLine, vm.ShortName} {
		if v.IsUnknown() {
			unread(errors.New("its connection is not known yet"))
			return
		}
	}
	vm.HostKeyLine, vm.SeedBootID = state.VM.HostKeyLine, state.VM.SeedBootID
	conn := *plan
	conn.VM = &vm
	v, err := r.vm(&conn)
	if err != nil {
		unread(err)
		return
	}
	desc, err := v.Describe(ctx)
	if err != nil {
		unread(err)
		return
	}
	metered = metered && !slices.Contains(desc.Capabilities, installer.CapUpgradeMetered)
	step := stay
	if (open || metered) && moves && known(plan.VM.Version) {
		st, err := v.Status(ctx)
		if err != nil {
			unread(err)
			return
		}
		if st.Installed == nil {
			return // no install to change: the apply says so
		}
		var said diag.Diagnostics
		if step = vmStep(plan, state, st, &said); said.HasError() {
			return // a rollback the apply refuses
		}
	}
	if metered && step == upgrade {
		diags.AddAttributeError(at, "allow_metered needs a newer OS",
			fmt.Sprintf("The VM runs %s %s, built by Stowage %s, whose installer does not name the capability %s: allow_metered needs an OS built by Stowage %s or later. Take allow_metered out for this upgrade. "+
				"An OS built before Stowage 0.74.0 refuses no upgrade for its uplink; a later one that does not name it refuses one while the uplink in use is metered: upgrade it over another uplink, or on the VM (`sudo %s-stow upgrade --version %s --metered`), then refresh.%s",
				desc.Name, desc.Release.Version, cmp.Or(desc.StowageVersion, "(unrecorded)"), installer.CapUpgradeMetered, installer.MeteredMinStowage, v.Short, plan.VM.Version.ValueString(), replacedToo("allow_metered")))
	}
	switch {
	case !open:
	case restoring && moves:
		refuseOpen(diags, desc, replacedToo("open"))
	case restoring || step == stay && known(plan.VM.Version):
		refuseOpen(diags, desc, "")
	case step != rollback && slices.Contains(desc.Capabilities, installer.CapBackupOpen):
		// An upgrade goes to a later release only, which names it too.
	default:
		openUnread(diags, "The backup settings are set once the VM runs its new release, whose installer no plan reads", openUpdateThen)
	}
}

// keptDescribe is the describe of the installer the Docker install keeps, on its target.
func (r *installResource) keptDescribe(ctx context.Context, plan, state *installModel) (*installer.Describe, error) {
	c := plan.Docker
	for _, v := range []interface{ IsUnknown() bool }{c.Host, c.Port, c.User, c.PrivateKeyFile, c.KnownHostsLine, c.WorkDir} {
		if v.IsUnknown() {
			return nil, errors.New("the target's connection is not known yet")
		}
	}
	d, err := r.docker(plan, state.ShortName.ValueString())
	if err != nil {
		return nil, err
	}
	desc, err := d.KeptDescribe(ctx)
	if err == nil && desc == nil {
		err = fmt.Errorf("%s/%s holds no install", d.WorkDir, d.Name)
	}
	return desc, err
}

// releaseDescribe is the describe of the installer plan names, fetched and run on this machine:
// checked against the provider's public_keys and, over an install (state), the keys of the release
// installed, as the apply checks it. Without either to check it over an install, it is not run.
func (r *installResource) releaseDescribe(ctx context.Context, plan, state *installModel) (*installer.Describe, error) {
	if !known(plan.Installer) || !r.data.SettingsKnown {
		return nil, errors.New("installer, or a setting of the provider its fetch reads, is not known yet")
	}
	ref := plan.Installer.ValueString()
	name, _, err := parseInstaller(ref)
	if err != nil {
		return nil, err
	}
	want := Want{Ref: ref, Configured: []string{ref}}
	if state != nil {
		var keys map[string][]byte
		err := errors.New("state names no installer whose keys the new one is checked against")
		was := state.Installer.ValueString()
		if was != "" {
			keys, err = r.data.source().Keys(ctx, r.data, Want{Ref: was, Configured: []string{ref, was}})
		}
		switch {
		case err == nil:
			want.Installed = installedTrust(was, keys)
		case len(r.data.PublicKeys) == 0:
			return nil, fmt.Errorf("the keys of the release installed were not read: %w", err)
		}
	}
	return r.describeHere(ctx, name, want)
}

// describeHere fetches want's installer into a private directory of this machine, removed after,
// and reads its describe.
func (r *installResource) describeHere(ctx context.Context, name string, want Want) (*installer.Describe, error) {
	work, err := r.data.runDir("stowage-plan-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	run, err := r.data.NewRunner(Connection{})
	if err != nil {
		return nil, err
	}
	prog, err := r.data.source().Program(ctx, r.data, want, work)
	if err != nil {
		return nil, err
	}
	if err := wrapper(work, name, prog.Path); err != nil {
		return nil, err
	}
	desc, err := installer.Docker{Runner: busyRunner{Runner: run, dir: work}, WorkDir: work, Name: name}.Describe(ctx)
	if err != nil {
		return nil, err
	}
	if desc.Name != name {
		return nil, fmt.Errorf("%s describes the project %q, not %q", want.Ref, desc.Name, name)
	}
	return desc, nil
}
