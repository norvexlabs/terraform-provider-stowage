package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
)

// powerOff says the VM is meant to be off (power = "off", known): nothing reaches it.
func powerOff(v *vmModel) bool {
	return v != nil && known(v.Power) && v.Power.ValueString() == "off"
}

// applied names what in plan the VM would have to apply, against state: remoteChange's, and the
// steps an update runs after it — SSH's sources given, backup settings or their rclone config
// given (backupChanged), a secret's number changed or added. Taking one of those out runs nothing
// on the VM, and is not named.
func applied(plan, state *installModel) []string {
	changed := remoteChange(plan, state)
	if !plan.VM.SSHAllow.IsNull() && !plan.VM.SSHAllow.Equal(state.VM.SSHAllow) {
		changed = append(changed, "ssh_allow")
	}
	if backupChanged(plan, state) {
		if !plan.Backup.Equal(state.Backup) {
			changed = append(changed, "backup")
		} else {
			changed = append(changed, "backup_rclone_config_wo_version")
		}
	}
	if !plan.SecretRotations.IsNull() && (!known(plan.SecretRotations) ||
		len(rotationsDue(plan.SecretRotations, state.SecretRotations))+len(rotationsAdded(plan.SecretRotations, state.SecretRotations)) > 0) {
		changed = append(changed, "secret_rotations")
	}
	slices.Sort(changed)
	return changed
}

// planPower is the plan's part of the VM's power, for a plan where it is or was off, or changes
// (an unknown power may change it): nothing in it may need the VM, and nothing an earlier apply
// left due on it may wait (a power off, or one that may be). Its apply then changes nothing on the
// target (updateTarget's first case: no remote change, nothing pending), so it records the plan
// without reaching the VM; OpenTofu plans again at apply with power known, and this runs again.
// It returns whether the plan reaches the VM no further (no dry run, nothing planned unknown).
func planPower(ctx context.Context, p privateData, plan, state *installModel, backupDue bool, diags *diag.Diagnostics) bool {
	wasOff, unknown := powerOff(state.VM), plan.VM.Power.IsUnknown()
	changes := unknown || powerOff(plan.VM) != wasOff
	if !wasOff && !changes {
		return false
	}
	at := path.Root("vm").AtName("power")
	if imported(state) {
		if unknown {
			return false // the apply's plan, power known, decides
		}
		diags.AddAttributeError(at, "An imported install's first apply reads the VM",
			"Apply the import with power = \"on\" while the VM runs, then change its power.")
		return true
	}
	other := applied(plan, state)
	switch {
	case len(other) > 0 && unknown:
		diags.AddAttributeError(at, "A power change goes alone",
			fmt.Sprintf("power is not known until the apply, so this plan may change it, and it changes what the VM applies (%s): %s", strings.Join(other, ", "), unknownFix(wasOff)))
	case len(other) > 0 && wasOff && !changes:
		diags.AddAttributeError(at, "The VM is powered off",
			fmt.Sprintf("Nothing reaches the VM while state holds power = \"off\", and this plan changes what it applies (%s): set power = \"on\" and apply that alone, then apply the change.", strings.Join(other, ", ")))
	case len(other) > 0 && wasOff:
		diags.AddAttributeError(at, "A power change goes alone",
			fmt.Sprintf("This plan powers the VM on and changes what it applies (%s): power it on alone first, then apply the change.", strings.Join(other, ", ")))
	case len(other) > 0:
		diags.AddAttributeError(at, "A power change goes alone",
			fmt.Sprintf("This plan powers the VM off and changes what it applies (%s): apply the change first while the VM runs, then power it off.", strings.Join(other, ", ")))
	case !wasOff:
		var due []string
		if len(pendingRoles(ctx, p)) > 0 {
			due = append(due, "NICs to attach")
		}
		if !plan.VM.SSHAllow.IsNull() && sshAllowPending(ctx, p) {
			due = append(due, "SSH's sources")
		}
		if backupDue {
			due = append(due, "the backup settings or a restore")
		}
		if len(due) > 0 {
			may := "with power = \"on\" (or left out), then power it off"
			if unknown {
				may = "with power known (it is not until the apply, and may be off)"
			}
			diags.AddAttributeError(at, "A step is pending on the VM",
				fmt.Sprintf("An earlier apply could not finish %s, which the next apply runs on the VM: apply again while it runs, %s.", strings.Join(due, ", "), may))
		}
	}
	return true
}

// refuseOffCreate refuses a create given power = "off": the install reads the VM over SSH. A plan
// refuses it when power is known; one where it is not (a root's own power, unknown until the
// apply) is refused by the apply, saving no state.
func refuseOffCreate(diags *diag.Diagnostics) {
	diags.AddAttributeError(path.Root("vm").AtName("power"), "The install is made on a running VM",
		"A create installs over SSH: give power = \"on\" (or leave it out) until the install exists.")
}

// unknownFix is the way out of a refusal of a plan whose power is not known: power the VM on
// alone first when state holds it off, else apply the change with power known.
func unknownFix(wasOff bool) string {
	if wasOff {
		return "the VM is off: set power = \"on\" and apply that alone, then apply the change."
	}
	return "apply that with power known first, while the VM runs."
}
