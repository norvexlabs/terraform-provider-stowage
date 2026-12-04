package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// powerConfig is vmConfig at version 1.1.0 with vm.power, and extra's top-level values.
func (h *harness) powerConfig(power string, extra map[string]tftypes.Value) tftypes.Value {
	vals := map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"power": str(power)})}
	for k, v := range extra {
		vals[k] = v
	}
	return h.vmConfig("1.1.0", vals)
}

// TestVMPowerOffReachesNothing: powered off, and back on, nothing runs on the VM — not the apply
// that records it, not a refresh while it is off, not a plan that changes the provider's own
// settings alone; once on, a refresh reads the VM again.
func TestVMPowerOffReachesNothing(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	f.reset()
	off := h.update(state, h.powerConfig("off", nil))
	if d := errorsOf(off.Diagnostics); d != "" || len(f.ops()) != 0 || vmAttr(t, h, off.NewState, "power") != "off" {
		t.Fatalf("power off: %s, ops %q", d, f.ops())
	}
	if vmAttr(t, h, off.NewState, "version") != "1.1.0" || asString(t, h.attrs(off.NewState)["status"]) != asString(t, h.attrs(state)["status"]) {
		t.Errorf("the release fields changed: %v", h.attrs(off.NewState))
	}
	// A stopped VM answers no SSH: the refresh never asks it.
	f.set("status", reply{exit: 255, stderr: "ssh: connect to host 192.0.2.7 port 22: No route to host"})
	r := h.read(off.NewState)
	if d := errorsOf(r.Diagnostics); d != "" || len(f.ops()) != 0 || r.NewState == nil || vmAttr(t, h, r.NewState, "power") != "off" {
		t.Fatalf("refresh while off: %s, ops %q", d, f.ops())
	}
	if p := h.plan(r.NewState, h.powerConfig("off", nil)); errorsOf(p.Diagnostics) != "" || len(f.ops()) != 0 {
		t.Fatalf("plan while off: %s, ops %q", errorsOf(p.Diagnostics), f.ops())
	}
	// deletion_protection may change while off (a restore, a remove lift it).
	lift := h.powerConfig("off", map[string]tftypes.Value{"deletion_protection": tftypes.NewValue(tftypes.Bool, false)})
	if p := h.plan(r.NewState, lift); errorsOf(p.Diagnostics) != "" {
		t.Fatalf("deletion_protection while off: %s", errorsOf(p.Diagnostics))
	}
	lifted := h.update(r.NewState, lift)
	if d := errorsOf(lifted.Diagnostics); d != "" || len(f.ops()) != 0 {
		t.Fatalf("deletion_protection while off: %s, ops %q", d, f.ops())
	}
	// On again: recorded without reaching the VM; the next refresh reads it.
	on := h.update(lifted.NewState, h.powerConfig("on", nil))
	if d := errorsOf(on.Diagnostics); d != "" || len(f.ops()) != 0 || vmAttr(t, h, on.NewState, "power") != "on" {
		t.Fatalf("power on: %s, ops %q", d, f.ops())
	}
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-2", "")})
	if r := h.read(on.NewState); errorsOf(r.Diagnostics) != "" || !strings.Contains(strings.Join(f.ops(), " "), "status") {
		t.Fatalf("refresh once on: %s, ops %q", errorsOf(r.Diagnostics), f.ops())
	}
	// Left out is on: a state from before power existed refreshes as it did.
	f.reset()
	f.set("status", reply{exit: 255, stderr: "ssh: connect to host 192.0.2.7 port 22: No route to host"})
	if r := h.read(state); !strings.Contains(errorsOf(r.Diagnostics), "Cannot reach the VM") {
		t.Errorf("power left out, the VM down: %s", errorsOf(r.Diagnostics))
	}
}

// TestVMPowerChangeGoesAlone: a change the VM would apply is refused while it is off, and beside
// a change of power either way, naming what it changes.
func TestVMPowerChangeGoesAlone(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	inputs := map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "new@b"})}
	f.reset()
	if p := h.plan(state, h.powerConfig("off", inputs)); !strings.Contains(errorsOf(p.Diagnostics), "powers the VM off and changes what it applies (inputs)") {
		t.Errorf("off with inputs: %s", errorsOf(p.Diagnostics))
	}
	offState := h.update(state, h.powerConfig("off", nil)).NewState
	for name, cfg := range map[string]tftypes.Value{
		"inputs":           h.powerConfig("off", inputs),
		"version":          h.vmConfig("1.2.0", map[string]tftypes.Value{"vm": h.vmBlock("1.2.0", map[string]tftypes.Value{"power": str("off")})}),
		"ssh_allow":        h.vmConfig("1.1.0", map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"power": str("off"), "ssh_allow": strSet("198.51.100.0/24")})}),
		"secret_rotations": h.powerConfig("off", map[string]tftypes.Value{"secret_rotations": tftypes.NewValue(tftypes.Map{ElementType: tftypes.Number}, map[string]tftypes.Value{"S": tftypes.NewValue(tftypes.Number, 1)})}),
		"backup":           h.powerConfig("off", map[string]tftypes.Value{"backup": h.backupValue(map[string]tftypes.Value{"keep_local": num(3), "recipients": strList("age1ops")})}),
	} {
		if p := h.plan(offState, cfg); !strings.Contains(errorsOf(p.Diagnostics), "The VM is powered off") || !strings.Contains(errorsOf(p.Diagnostics), "("+name+")") {
			t.Errorf("%s while off: %s", name, errorsOf(p.Diagnostics))
		}
	}
	if p := h.plan(offState, h.powerConfig("on", inputs)); !strings.Contains(errorsOf(p.Diagnostics), "powers the VM on and changes what it applies (inputs)") {
		t.Errorf("on with inputs: %s", errorsOf(p.Diagnostics))
	}
	if len(f.ops()) != 0 {
		t.Errorf("a plan reached the VM: %q", f.ops())
	}
}

// TestVMPowerOffWaitsForPendingSteps: SSH's sources a create could not set refuse powering off
// (the other pending steps: TestVMPowerOffWaitsForEachPendingStep).
func TestVMPowerOffWaitsForPendingSteps(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.set("ssh-allow", reply{exit: 1, stderr: "Error: the VM's firewall is busy"})
	cfg := h.sshConfig("198.51.100.0/24")
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	off := h.vmConfig("1.1.0", map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"power": str("off"), "ssh_allow": strSet("198.51.100.0/24")})})
	if p := h.plan(a.NewState, off); !strings.Contains(errorsOf(p.Diagnostics), "could not finish SSH's sources") {
		t.Errorf("pending SSH sources: %s", errorsOf(p.Diagnostics))
	}
}

// TestVMPowerOffAtCreateOrImport: a create, and an imported state's first apply, read the VM:
// power off is refused there.
func TestVMPowerOffAtCreateOrImport(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	if p := h.plan(nil, h.powerConfig("off", nil)); !strings.Contains(errorsOf(p.Diagnostics), "The install is made on a running VM") {
		t.Errorf("create: %s", errorsOf(p.Diagnostics))
	}
	resp := h.importState("vm:192.0.2.7/notes-stow")
	if d := errorsOf(resp.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if p := h.plan(resp.ImportedResources[0].State, h.powerConfig("off", nil)); !strings.Contains(errorsOf(p.Diagnostics), "An imported install's first apply reads the VM") {
		t.Errorf("import: %s", errorsOf(p.Diagnostics))
	}
	// Unknown: the plan at apply, power known, decides.
	unknown := h.vmConfig("1.1.0", map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"power": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)})})
	if p := h.plan(resp.ImportedResources[0].State, unknown); strings.Contains(errorsOf(p.Diagnostics), "power") {
		t.Errorf("import, power unknown: %s", errorsOf(p.Diagnostics))
	}
	if len(f.ops()) != 0 {
		t.Errorf("a plan reached the VM: %q", f.ops())
	}
}

// TestVMPowerUnknownAtCreate: a root's power is unknown at a create's plan (a box made again while
// off boots for its install): the plan passes, and an apply given "off" then is refused, saving
// no state and running nothing.
func TestVMPowerUnknownAtCreate(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	unknown := h.vmConfig("1.1.0", map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"power": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)})})
	if p := h.plan(nil, unknown); errorsOf(p.Diagnostics) != "" {
		t.Fatalf("unknown at plan: %s", errorsOf(p.Diagnostics))
	}
	on := h.powerConfig("on", nil)
	planned := h.plan(nil, on)
	if d := errorsOf(planned.Diagnostics); d != "" {
		t.Fatal(d)
	}
	off, err := tftypes.Transform(h.value(planned.PlannedState), func(p *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
		if p.Equal(tftypes.NewAttributePath().WithAttributeName("vm").WithAttributeName("power")) {
			return tftypes.NewValue(tftypes.String, "off"), nil
		}
		return v, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	offDV := h.dv(h.typ, off)
	prior := h.dv(h.typ, tftypes.NewValue(h.typ, nil))
	cfg := h.dv(h.outers["vm"].typ, h.out("vm", h.powerConfig("off", nil)))
	f.reset()
	resp, err := h.srv.ApplyResourceChange(context.Background(), &tfprotov6.ApplyResourceChangeRequest{
		TypeName: h.outers["vm"].name, PriorState: h.outDV("vm", &prior), PlannedState: h.outDV("vm", &offDV), Config: &cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errorsOf(resp.Diagnostics), "The install is made on a running VM") || len(f.ops()) != 0 {
		t.Errorf("off at apply: %s, ops %q", errorsOf(resp.Diagnostics), f.ops())
	}
	if v := h.value(h.inDV("vm", resp.NewState)); !v.IsNull() {
		t.Errorf("state saved: %v", v)
	}
}

// TestVMPowerOffReachesNothingWithItsSteps: with secret_rotations and backup set, and no rotate
// ways kept (a state from an older provider), powering off and on still runs nothing on the VM:
// no rotation's describe, no backup step. A changed rclone config while off is refused.
func TestVMPowerOffReachesNothingWithItsSteps(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.set("backup", reply{stdout: backupSettingsJSON})
	// The release says how its secrets rotate (Stowage 0.46.0 or later).
	f.set("describe", reply{stdout: strings.TrimSuffix(vmDescribe, "}") + `,"secrets":[{"key":"SESSION_SECRET","rotate":{"kairos":"replace"},"settable":{},"as_file":false}]}`})
	steps := func(power string, rclone int64) tftypes.Value {
		return h.powerConfig(power, map[string]tftypes.Value{
			"secret_rotations":                tftypes.NewValue(tftypes.Map{ElementType: tftypes.Number}, map[string]tftypes.Value{"SESSION_SECRET": tftypes.NewValue(tftypes.Number, 1)}),
			"backup":                          h.backupValue(map[string]tftypes.Value{"destination": str("dav:backups"), "recipients": strList("age1ops")}),
			"backup_rclone_config_wo":         str("[dav]\n"),
			"backup_rclone_config_wo_version": num(rclone),
		})
	}
	state := h.create(steps("on", 1))
	h.keepPrivate(state, nil) // no rotate ways kept
	f.reset()
	off := h.update(state, steps("off", 1))
	if d := errorsOf(off.Diagnostics); d != "" || len(f.ops()) != 0 {
		t.Fatalf("power off: %s, ops %q", d, f.ops())
	}
	if p := h.plan(off.NewState, steps("off", 2)); !strings.Contains(errorsOf(p.Diagnostics), "(backup_rclone_config_wo_version)") {
		t.Errorf("rclone config while off: %s", errorsOf(p.Diagnostics))
	}
	on := h.update(off.NewState, steps("on", 1))
	if d := errorsOf(on.Diagnostics); d != "" || len(f.ops()) != 0 {
		t.Fatalf("power on: %s, ops %q", d, f.ops())
	}
}

// TestVMPowerUnknownAtUpdate: a power not known until the apply may be off: it is refused beside a
// change the VM applies, and while a step is pending, naming that it is not known; alone, it
// passes, and its apply, power known either way, runs nothing on the VM.
func TestVMPowerUnknownAtUpdate(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.set("ssh-allow", reply{exit: 1, stderr: "Error: the VM's firewall is busy"})
	cfg := h.sshConfig("198.51.100.0/24")
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	vm := func(power tftypes.Value, extra map[string]tftypes.Value) tftypes.Value {
		block := map[string]tftypes.Value{"power": power, "ssh_allow": strSet("198.51.100.0/24")}
		vals := map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", block)}
		for k, v := range extra {
			vals[k] = v
		}
		return h.vmConfig("1.1.0", vals)
	}
	unknown := tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
	if p := h.plan(a.NewState, vm(unknown, map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "new@b"})})); !strings.Contains(errorsOf(p.Diagnostics), "power is not known until the apply") {
		t.Errorf("unknown with inputs: %s", errorsOf(p.Diagnostics))
	}
	if p := h.plan(a.NewState, vm(unknown, nil)); !strings.Contains(errorsOf(p.Diagnostics), "could not finish SSH's sources") || !strings.Contains(errorsOf(p.Diagnostics), "may be off") {
		t.Errorf("unknown, SSH's sources pending: %s", errorsOf(p.Diagnostics))
	}

	// Nothing pending: an unknown power passes, and its apply runs nothing, off or on.
	hc, fc := newVMHarness(t)
	state := hc.create(hc.vmConfig("1.1.0", nil))
	alone := hc.vmConfig("1.1.0", map[string]tftypes.Value{"vm": hc.vmBlock("1.1.0", map[string]tftypes.Value{"power": unknown})})
	p := hc.plan(state, alone)
	if d := errorsOf(p.Diagnostics); d != "" {
		t.Fatalf("unknown alone: %s", d)
	}
	fc.reset()
	for _, power := range []string{"off", "on"} {
		u := hc.apply(state, p.PlannedState, hc.powerConfig(power, nil))
		if d := errorsOf(u.Diagnostics); d != "" || len(fc.ops()) != 0 || vmAttr(t, hc, u.NewState, "power") != power {
			t.Errorf("unknown, %s at apply: %s, ops %q", power, d, fc.ops())
		}
	}
}

// TestVMPowerIsOnOrOff: power takes on and off alone.
func TestVMPowerIsOnOrOff(t *testing.T) {
	t.Parallel()
	h, _ := newVMHarness(t)
	for power, ok := range map[string]bool{"on": true, "off": true, "stopped": false, "ON": false, "": false} {
		if d := errorsOf(h.validate(h.powerConfig(power, nil))); (d == "") != ok || (!ok && !strings.Contains(d, "power")) {
			t.Errorf("%q: %s", power, d)
		}
	}
}

// TestVMPowerOffWaitsForEachPendingStep: NICs a create could not attach, and backup settings it
// could not set, each refuse powering off, naming the step.
func TestVMPowerOffWaitsForEachPendingStep(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	edge := nicsValue(h, map[string]tftypes.Value{"edge": nicValue(h, "02:00:00:00:00:02", "static", "192.0.2.20/24")})
	nics := func(power string) tftypes.Value {
		return h.vmConfig("1.1.0", map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"interfaces": edge, "power": str(power)})})
	}
	f.set("network", reply{exit: 1, stderr: "the NIC is not there"})
	a := h.apply(nil, h.plan(nil, nics("on")).PlannedState, nics("on"))
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if p := h.plan(a.NewState, nics("off")); !strings.Contains(errorsOf(p.Diagnostics), "could not finish NICs to attach") {
		t.Errorf("pending NICs: %s", errorsOf(p.Diagnostics))
	}

	hb, fb := newVMHarness(t)
	fb.set("backup", reply{exit: 1, stderr: "error: the destination answers nothing"})
	backup := func(power string) tftypes.Value {
		return hb.powerConfig(power, map[string]tftypes.Value{"backup": hb.backupValue(map[string]tftypes.Value{"destination": str("dav:backups"), "recipients": strList("age1ops")})})
	}
	b := hb.apply(nil, hb.plan(nil, backup("on")).PlannedState, backup("on"))
	if d := errorsOf(b.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if p := hb.plan(b.NewState, backup("off")); !strings.Contains(errorsOf(p.Diagnostics), "could not finish the backup settings or a restore") || !strings.Contains(errorsOf(p.Diagnostics), "with power = \"on\" (or left out), then power it off") {
		t.Errorf("pending backup: %s", errorsOf(p.Diagnostics))
	}
}

// TestVMPowerOffDestroyReachesNothing: the destroy's plan of a VM powered off does not ask it
// whether it can be made again, and says so.
func TestVMPowerOffDestroyReachesNothing(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", map[string]tftypes.Value{"deletion_protection": tftypes.NewValue(tftypes.Bool, false), "vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"platform": str("truenas")})}))
	off := h.update(state, h.vmConfig("1.1.0", map[string]tftypes.Value{"deletion_protection": tftypes.NewValue(tftypes.Bool, false), "vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"platform": str("truenas"), "power": str("off")})}))
	if d := errorsOf(off.Diagnostics); d != "" {
		t.Fatal(d)
	}
	f.reset()
	p := h.planDestroy(off.NewState)
	if !strings.Contains(diagText(p.Diagnostics), "State holds power = \"off\"") || len(f.ops()) != 0 {
		t.Errorf("destroy while off: %s, ops %q", diagText(p.Diagnostics), f.ops())
	}
}

// TestVMPowerOffTakesSettingsOut: taking SSH's sources, the backup settings or a secret's number
// out runs nothing on the VM, so it is not refused while off; its apply runs nothing.
func TestVMPowerOffTakesSettingsOut(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.set("backup", reply{stdout: backupSettingsJSON})
	f.set("ssh-allow", sshAnswer("set", "", "198.51.100.0/24"))
	f.set("describe", reply{stdout: strings.TrimSuffix(vmDescribe, "}") + `,"secrets":[{"key":"SESSION_SECRET","rotate":{"kairos":"replace"},"settable":{},"as_file":false}]}`})
	full := func(power string) tftypes.Value {
		return h.vmConfig("1.1.0", map[string]tftypes.Value{
			"vm":               h.vmBlock("1.1.0", map[string]tftypes.Value{"power": str(power), "ssh_allow": strSet("198.51.100.0/24")}),
			"secret_rotations": tftypes.NewValue(tftypes.Map{ElementType: tftypes.Number}, map[string]tftypes.Value{"SESSION_SECRET": tftypes.NewValue(tftypes.Number, 1)}),
			"backup":           h.backupValue(map[string]tftypes.Value{"destination": str("dav:backups"), "recipients": strList("age1ops")}),
		})
	}
	state := h.create(full("on"))
	off := h.update(state, full("off"))
	if d := errorsOf(off.Diagnostics); d != "" {
		t.Fatal(d)
	}
	f.reset()
	bare := h.powerConfig("off", nil)
	if p := h.plan(off.NewState, bare); errorsOf(p.Diagnostics) != "" {
		t.Fatalf("taken out while off: %s", errorsOf(p.Diagnostics))
	}
	u := h.update(off.NewState, bare)
	if d := errorsOf(u.Diagnostics); d != "" || len(f.ops()) != 0 {
		t.Fatalf("taken out while off: %s, ops %q", d, f.ops())
	}
}

// TestVMPowerRefusalsSayTheWayOut: each refusal's hint is a step that is not refused in turn.
func TestVMPowerRefusalsSayTheWayOut(t *testing.T) {
	t.Parallel()
	h, _ := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	offState := h.update(state, h.powerConfig("off", nil)).NewState
	inputs := map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "new@b"})}
	unknown := h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": inputs["inputs"], "vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"power": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)})})
	if d := errorsOf(h.plan(offState, unknown).Diagnostics); !strings.Contains(d, "the VM is off: set power = \"on\" and apply that alone") {
		t.Errorf("off, unknown, inputs: %s", d)
	}
	if d := errorsOf(h.plan(state, unknown).Diagnostics); !strings.Contains(d, "apply that with power known first, while the VM runs") {
		t.Errorf("on, unknown, inputs: %s", d)
	}
	// The way out from off: power on alone passes.
	if d := errorsOf(h.plan(offState, h.powerConfig("on", nil)).Diagnostics); d != "" {
		t.Errorf("power on alone: %s", d)
	}
}
