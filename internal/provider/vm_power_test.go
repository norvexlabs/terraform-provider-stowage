package provider

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/norvexlabs/terraform-provider-stowage/internal/testutil"
)

const (
	powerVM   = "vm-42"
	powerUUID = "4231b0a6-1111-2222-3333-44445555aBcD"
)

// powerState is `vm vsphere power --json`'s object for state s.
func powerState(s string, forced bool) reply {
	f := "false"
	if forced {
		f = "true"
	}
	return reply{stdout: `{"format":1,"vm":"vm-42","uuid":"` + powerUUID + `","power_state":"` + s + `","forced":` + f + `}`}
}

// powerHarness is a harness and stowage_vm_power, its installer a file of the test's (a Read
// stats it), answering on and off with the state asked and a read with on.
func powerHarness(t *testing.T) (*harness, *typed, string) {
	t.Helper()
	h := newHarness(t, nil)
	ctl := filepath.Join(t.TempDir(), "notes-stow")
	if err := os.WriteFile(ctl, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.fake.set("vsphere-on", powerState("on", false))
	h.fake.set("vsphere-off", powerState("off", false))
	h.fake.set("vsphere-read", powerState("on", false))
	return h, typedOf(h, "stowage_vm_power"), ctl
}

func (k *typed) powerConfig(ctl, power string, extra map[string]tftypes.Value) tftypes.Value {
	vals := map[string]tftypes.Value{"ctl_path": str(ctl), "platform": str("vmware"), "vm": str(powerVM), "vm_uuid": str(powerUUID), "power": str(power)}
	maps.Copy(vals, extra)
	return k.config(vals)
}

// argvOf is the only call to op, joined, its program shown as CTL; the test fails on another count.
func argvOf(t *testing.T, h *harness, op, ctl string) string {
	t.Helper()
	calls := h.fake.callsOf(op)
	if len(calls) != 1 {
		t.Fatalf("%s: %d calls, want 1 (%v)", op, len(calls), h.fake.ops())
	}
	if calls[0].unset != nil {
		t.Errorf("%s ran without %v: the environment goes whole (VSPHERE_*)", op, calls[0].unset)
	}
	return strings.Replace(strings.Join(calls[0].argv, " "), ctl, "CTL", 1)
}

func TestVMPowerCreate(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ power, want string }{
		{"on", "CTL vm vsphere power on --vm vm-42 --uuid " + powerUUID + " --timeout 10m0s --json"},
		{"off", "CTL vm vsphere power off --vm vm-42 --uuid " + powerUUID + " --shutdown-timeout 5m --timeout 10m0s --json"},
	} {
		h, k, ctl := powerHarness(t)
		a := k.planApply(nil, k.powerConfig(ctl, c.power, nil))
		if d := errorsOf(a.Diagnostics); d != "" {
			t.Fatalf("%s: %s", c.power, d)
		}
		if got := argvOf(t, h, "vsphere-"+c.power, ctl); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.power, got, c.want)
		}
		at := k.attrs(a.NewState)
		if asString(t, at["power_state"]) != c.power || asString(t, at["id"]) != powerVM || asString(t, at["shutdown_timeout"]) != "5m" || !at["force_off"].Equal(boolean(true)) {
			t.Errorf("%s: state %v", c.power, at)
		}
		if len(h.fake.conns) != 1 || h.fake.conns[0].Host != "" {
			t.Errorf("%s: runs on this machine alone: %+v", c.power, h.fake.conns)
		}
	}
}

// An update runs the power command for the planned power, off's settings and the update's timeout
// passed; a plan changing power alone has nothing unknown, power_state planned as power.
func TestVMPowerUpdate(t *testing.T) {
	t.Parallel()
	h, k, ctl := powerHarness(t)
	extra := map[string]tftypes.Value{"shutdown_timeout": str("90s"), "force_off": boolean(false),
		"timeouts": fill(k.typ.AttributeTypes["timeouts"].(tftypes.Object), map[string]tftypes.Value{"update": str("20m")})}
	state := k.planApply(nil, k.powerConfig(ctl, "on", extra)).NewState
	h.fake.reset()

	off := k.powerConfig(ctl, "off", extra)
	p := k.plan(state, off)
	if d := errorsOf(p.Diagnostics); d != "" {
		t.Fatal(d)
	}
	pv, err := p.PlannedState.Unmarshal(k.typ)
	if err != nil {
		t.Fatal(err)
	}
	if !pv.IsFullyKnown() || asString(t, k.attrs(p.PlannedState)["power_state"]) != "off" {
		t.Fatalf("a power-only plan: %v", pv)
	}
	if len(p.RequiresReplace) != 0 {
		t.Fatalf("power replaces: %v", p.RequiresReplace)
	}
	a := k.apply(state, p.PlannedState, off)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	k.consistent(p.PlannedState, a.NewState)
	if got, want := argvOf(t, h, "vsphere-off", ctl), "CTL vm vsphere power off --vm vm-42 --uuid "+powerUUID+" --shutdown-timeout 90s --force=false --timeout 20m0s --json"; got != want {
		t.Errorf("off:\n got %s\nwant %s", got, want)
	}
	h.fake.reset()
	a = k.planApply(a.NewState, k.powerConfig(ctl, "on", extra))
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if got, want := argvOf(t, h, "vsphere-on", ctl), "CTL vm vsphere power on --vm vm-42 --uuid "+powerUUID+" --timeout 20m0s --json"; got != want {
		t.Errorf("on:\n got %s\nwant %s", got, want)
	}
	if asString(t, k.attrs(a.NewState)["power_state"]) != "on" {
		t.Errorf("state %v", k.attrs(a.NewState))
	}
}

// A power not known at plan leaves power_state unknown: the apply may leave either.
func TestVMPowerUnknownPower(t *testing.T) {
	t.Parallel()
	_, k, ctl := powerHarness(t)
	state := k.planApply(nil, k.powerConfig(ctl, "on", nil)).NewState
	p := k.plan(state, k.powerConfig(ctl, "", map[string]tftypes.Value{"power": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)}))
	if d := errorsOf(p.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if ps := k.attrs(p.PlannedState)["power_state"]; ps.IsKnown() {
		t.Errorf("power_state planned %v with power unknown", ps)
	}
}

// ctl_path changes in place, and the update runs the new program; vm, vm_uuid and platform
// replace the resource.
func TestVMPowerChanges(t *testing.T) {
	t.Parallel()
	h, k, ctl := powerHarness(t)
	state := k.planApply(nil, k.powerConfig(ctl, "on", nil)).NewState
	h.fake.reset()
	moved := filepath.Join(t.TempDir(), "notes-stow")
	p := k.plan(state, k.powerConfig(moved, "on", nil))
	if len(p.RequiresReplace) != 0 || errorsOf(p.Diagnostics) != "" {
		t.Fatalf("ctl_path: %v %s", p.RequiresReplace, diagText(p.Diagnostics))
	}
	a := k.apply(state, p.PlannedState, k.powerConfig(moved, "on", nil))
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if got := h.fake.callsOf("vsphere-on"); len(got) != 1 || got[0].argv[0] != moved {
		t.Errorf("the update runs the new program: %v", got)
	}
	for attr, v := range map[string]string{"vm": "vm-43", "vm_uuid": "4231b0a6-1111-2222-3333-444455556666"} {
		p := k.plan(state, k.powerConfig(ctl, "on", map[string]tftypes.Value{attr: str(v)}))
		if len(p.RequiresReplace) != 1 || p.RequiresReplace[0].String() != tftypes.NewAttributePath().WithAttributeName(attr).String() {
			t.Errorf("%s: requires replace %v", attr, p.RequiresReplace)
		}
	}
}

// A read records the state it finds: another than power is planned back; absent removes the
// resource; an installer not on this machine reads nothing.
func TestVMPowerRead(t *testing.T) {
	t.Parallel()
	h, k, ctl := powerHarness(t)
	cfg := k.powerConfig(ctl, "on", map[string]tftypes.Value{
		"timeouts": fill(k.typ.AttributeTypes["timeouts"].(tftypes.Object), map[string]tftypes.Value{"read": str("2m")})})
	state := k.planApply(nil, cfg).NewState
	h.fake.reset()
	h.fake.set("vsphere-read", powerState("suspended", false))
	r := k.read(state)
	if d := errorsOf(r.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if got, want := argvOf(t, h, "vsphere-read", ctl), "CTL vm vsphere power --vm vm-42 --uuid "+powerUUID+" --timeout 2m0s --json"; got != want {
		t.Errorf("read:\n got %s\nwant %s", got, want)
	}
	at := k.attrs(r.NewState)
	if asString(t, at["power_state"]) != "suspended" || asString(t, at["power"]) != "on" {
		t.Fatalf("drift: %v", at)
	}
	p := k.plan(r.NewState, cfg)
	if asString(t, k.attrs(p.PlannedState)["power_state"]) != "on" || samePlan(t, k, r.NewState, p.PlannedState) {
		t.Fatalf("the drift is not planned back: %v", k.attrs(p.PlannedState))
	}
	h.fake.reset()
	a := k.apply(r.NewState, p.PlannedState, cfg)
	if errorsOf(a.Diagnostics) != "" || len(h.fake.callsOf("vsphere-on")) != 1 {
		t.Fatalf("the update back: %s %v", diagText(a.Diagnostics), h.fake.ops())
	}

	h.fake.set("vsphere-read", powerState("absent", false))
	if r := k.read(a.NewState); errorsOf(r.Diagnostics) != "" || !k.isNull(r.NewState) {
		t.Fatalf("absent: %s %v", diagText(r.Diagnostics), r.NewState)
	}
	h.fake.set("vsphere-read", reply{exit: 1, stderr: "error: the vCenter is not reached\n"})
	if r := k.read(a.NewState); !strings.Contains(errorsOf(r.Diagnostics), "the vCenter is not reached") {
		t.Fatalf("a failed read: %s", diagText(r.Diagnostics))
	}

	h.fake.reset()
	if err := os.Remove(ctl); err != nil {
		t.Fatal(err)
	}
	r = k.read(a.NewState)
	if errorsOf(r.Diagnostics) != "" || !strings.Contains(diagText(r.Diagnostics), "ctl_path is not this machine's installer") || len(h.fake.calls) != 0 {
		t.Fatalf("an installer elsewhere: %s %v", diagText(r.Diagnostics), h.fake.ops())
	}
	// Not read: power_state null, the rest kept, so the plan — config naming the same missing
	// path — updates, and the update runs its ctl_path (here, the fake's run).
	if at := k.attrs(r.NewState); !at["power_state"].IsNull() || asString(t, at["power"]) != "on" || asString(t, at["ctl_path"]) != ctl {
		t.Errorf("an installer elsewhere: state %v", at)
	}
	if p := k.plan(r.NewState, cfg); samePlan(t, k, r.NewState, p.PlannedState) || asString(t, k.attrs(p.PlannedState)["power_state"]) != "on" {
		t.Errorf("an installer elsewhere plans no update: %v", k.attrs(p.PlannedState))
	}
	if err := os.Mkdir(ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	r = k.read(a.NewState)
	if d := errorsOf(r.Diagnostics); !strings.Contains(d, "ctl_path is not a program") || !strings.Contains(d, "is a directory") ||
		!strings.Contains(d, "apply with -refresh=false") || len(h.fake.calls) != 0 {
		t.Fatalf("a directory: %s %v", diagText(r.Diagnostics), h.fake.ops())
	}

	// A path through a file (ENOTDIR): another machine's installer, read as not there.
	through := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(through, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	state = k.planApply(nil, k.powerConfig(filepath.Join(through, "notes-stow"), "on", nil)).NewState
	h.fake.reset()
	r = k.read(state)
	if errorsOf(r.Diagnostics) != "" || !strings.Contains(diagText(r.Diagnostics), "ctl_path is not this machine's installer") || len(h.fake.calls) != 0 || !k.attrs(r.NewState)["power_state"].IsNull() {
		t.Fatalf("a path through a file: %s %v", diagText(r.Diagnostics), h.fake.ops())
	}

	// A path through a symlink loop (ELOOP) cannot be read: an error naming the way out.
	loop := t.TempDir()
	if os.Symlink(filepath.Join(loop, "b"), filepath.Join(loop, "a")) != nil || os.Symlink(filepath.Join(loop, "a"), filepath.Join(loop, "b")) != nil {
		t.Fatal("symlinks")
	}
	state = k.planApply(nil, k.powerConfig(filepath.Join(loop, "a"), "on", nil)).NewState
	h.fake.reset()
	r = k.read(state)
	if d := errorsOf(r.Diagnostics); !strings.Contains(d, "ctl_path cannot be read") || !strings.Contains(d, "apply with -refresh=false") || len(h.fake.calls) != 0 {
		t.Fatalf("a symlink loop: %s %v", diagText(r.Diagnostics), h.fake.ops())
	}
}

// A path this user cannot reach, as another user's 0700 home with state shared (EACCES): read as
// not there. Root reaches every path: skipped then.
func TestVMPowerReadAnotherUsersPath(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reaches every path")
	}
	h, k, _ := powerHarness(t)
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	ctl := filepath.Join(home, "notes-stow")
	if err := os.WriteFile(ctl, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	state := k.planApply(nil, k.powerConfig(ctl, "on", nil)).NewState
	if err := os.Chmod(home, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(home, 0o700) })
	h.fake.reset()
	r := k.read(state)
	if errorsOf(r.Diagnostics) != "" || !strings.Contains(diagText(r.Diagnostics), "permission denied") || len(h.fake.calls) != 0 || !k.attrs(r.NewState)["power_state"].IsNull() {
		t.Fatalf("another user's path: %s %v", diagText(r.Diagnostics), h.fake.ops())
	}
}

// A ctl_path that is a file but no program to run — not executable (EACCES, root too), or not a
// program (ENOEXEC) — fails the refresh with the way out.
func TestVMPowerReadNotRunnable(t *testing.T) {
	t.Parallel()
	h := newHarnessRunning(t, nil, DefaultRunner)
	k := typedOf(h, "stowage_vm_power")
	ctl := filepath.Join(t.TempDir(), "notes-stow")
	testutil.WriteExecutable(t, ctl, "#!/bin/sh\necho '{\"format\":1,\"vm\":\"vm-42\",\"uuid\":\"u\",\"power_state\":\"on\",\"forced\":false}'\n")
	state := k.planApply(nil, k.powerConfig(ctl, "on", nil)).NewState
	if r := k.read(state); errorsOf(r.Diagnostics) != "" {
		t.Fatalf("a program: %s", diagText(r.Diagnostics))
	}
	testutil.WriteExecutable(t, ctl, "\x7fnot a program\n")
	if d := errorsOf(k.read(state).Diagnostics); !strings.Contains(d, "exec format error") || !strings.Contains(d, "apply with -refresh=false") {
		t.Errorf("not a program: %s", d)
	}
	if err := os.Chmod(ctl, 0o644); err != nil {
		t.Fatal(err)
	}
	if d := errorsOf(k.read(state).Diagnostics); !strings.Contains(d, "permission denied") || !strings.Contains(d, "apply with -refresh=false") {
		t.Errorf("not executable: %s", d)
	}
}

func TestVMPowerValidation(t *testing.T) {
	t.Parallel()
	_, k, ctl := powerHarness(t)
	for _, c := range []struct {
		attr, value, want string
	}{
		{"platform", "vmware", ""},
		{"platform", "truenas", `value must be one of: ["vmware"]`},
		{"vm", "42", ""}, // the installer's to check (TestVMPowerErrors)
		{"vm_uuid", "not-a-uuid", ""},
		{"power", "off", ""},
		{"power", "suspended", `value must be one of: ["on" "off"]`},
		{"shutdown_timeout", "1ns", ""},
		{"shutdown_timeout", "0s", "shutdown_timeout is not past zero"},
		{"shutdown_timeout", "-1m", "shutdown_timeout is not past zero"},
		{"shutdown_timeout", "5 minutes", "shutdown_timeout is not a duration"},
		{"ctl_path", "", "ctl_path"},
	} {
		d := errorsOf(k.validate(k.powerConfig(ctl, "on", map[string]tftypes.Value{c.attr: str(c.value)})))
		if (c.want == "") != (d == "") || !strings.Contains(d, c.want) {
			t.Errorf("%s = %q: %q, want %q", c.attr, c.value, d, c.want)
		}
	}
	tt := k.typ.AttributeTypes["timeouts"].(tftypes.Object)
	// Each timeout past zero, refused alone (a create or update timeout not past zero is not also
	// held to the margin); 1s passes, a create or update one held to the margin then.
	for _, op := range []string{"create", "read", "update"} {
		for v, want := range map[string]string{"1s": "", "0s": "timeouts." + op + " is not past zero", "-1m": "timeouts." + op + " is not past zero"} {
			if op != "read" && want == "" {
				want = "shutdown_timeout leaves no time to force the VM off"
			}
			var got []string
			for _, d := range k.validate(k.powerConfig(ctl, "on", map[string]tftypes.Value{"timeouts": fill(tt, map[string]tftypes.Value{op: str(v)})})) {
				if d.Severity == tfprotov6.DiagnosticSeverityError {
					got = append(got, d.Summary)
				}
			}
			if strings.Join(got, "|") != want {
				t.Errorf("timeouts.%s = %q: %q, want %q", op, v, got, want)
			}
		}
	}
}

// The command's refusals and failures fail the apply with its message, and an update's leaves
// state as it was; a format this provider does not read, and a state other than the one asked, too.
func TestVMPowerErrors(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		r    reply
		want string
	}{
		"refused":    {reply{exit: 3, stderr: "error: VSPHERE_SERVER is not set\n"}, "vm vsphere power refused: VSPHERE_SERVER is not set"},
		"failed":     {reply{exit: 1, stderr: "error: vm-42: the guest's shutdown ran out of time, and --force=false\n"}, "failed (exit 1)\nerror: vm-42: the guest's shutdown ran out of time"},
		"format 2":   {reply{stdout: `{"format":2,"power_state":"off","forced":false}`}, "format 2 is newer than this provider reads"},
		"not json":   {reply{stdout: "vm-42: off\n"}, "breaks the machine interface"},
		"not off":    {powerState("on", false), "The VM is not off: vm-42 reads on after power off"},
		"old stow":   {reply{exit: 1, stderr: "error: unknown flag: --vm\n"}, "give ctl_path the installer of a release built by Stowage 0.61.0 or later"},
		"a bad moid": {reply{exit: 3, stderr: "error: --vm \"vm-x\": not a VM's managed object id (vm-<number>)\n"}, `refused: --vm "vm-x": not a VM's managed object id`},
		"no answer":  {reply{exit: 99, stderr: "boom"}, "Powering the VM off: vm-42 (" + powerUUID + "), with "},
	} {
		h, k, ctl := powerHarness(t)
		h.fake.set("vsphere-off", c.r)
		p := k.plan(nil, k.powerConfig(ctl, "off", nil))
		a := k.apply(nil, p.PlannedState, k.powerConfig(ctl, "off", nil))
		if d := errorsOf(a.Diagnostics); !strings.Contains(d, c.want) {
			t.Errorf("%s create: %q, want %q", name, d, c.want)
		}
		if !k.isNull(a.NewState) {
			t.Errorf("%s: a failed create saves state", name)
		}
		h.fake.set("vsphere-off", powerState("off", false))
		state := k.planApply(nil, k.powerConfig(ctl, "on", nil)).NewState
		h.fake.set("vsphere-off", c.r)
		p = k.plan(state, k.powerConfig(ctl, "off", nil))
		a = k.apply(state, p.PlannedState, k.powerConfig(ctl, "off", nil))
		if d := errorsOf(a.Diagnostics); !strings.Contains(d, c.want) {
			t.Errorf("%s update: %q, want %q", name, d, c.want)
		}
		if at := k.attrs(a.NewState); asString(t, at["power"]) != "on" || asString(t, at["power_state"]) != "on" {
			t.Errorf("%s: a failed update saves %v", name, at)
		}
	}
}

// A VM forced off is a warning, with the installer's line saying why.
func TestVMPowerForced(t *testing.T) {
	t.Parallel()
	h, k, ctl := powerHarness(t)
	r := powerState("off", true)
	r.stderr = "vm-42: VMware Tools do not run: forced off\n"
	h.fake.set("vsphere-off", r)
	a := k.planApply(nil, k.powerConfig(ctl, "off", nil))
	if errorsOf(a.Diagnostics) != "" {
		t.Fatal(diagText(a.Diagnostics))
	}
	var warned bool
	for _, d := range a.Diagnostics {
		warned = warned || d.Severity == tfprotov6.DiagnosticSeverityWarning && d.Summary == "The VM was forced off" && strings.Contains(d.Detail, "VMware Tools do not run: forced off")
	}
	if !warned {
		t.Errorf("no warning: %s", diagText(a.Diagnostics))
	}
	h.fake.set("vsphere-off", powerState("off", false))
	if a := k.planApply(nil, k.powerConfig(ctl, "off", nil)); len(a.Diagnostics) != 0 {
		t.Errorf("a shutdown warned: %s", diagText(a.Diagnostics))
	}
}

// A destroy forgets the resource and runs nothing: the VM keeps its power.
func TestVMPowerDeleteRunsNothing(t *testing.T) {
	t.Parallel()
	h, k, ctl := powerHarness(t)
	state := k.planApply(nil, k.powerConfig(ctl, "on", nil)).NewState
	h.fake.reset()
	a := k.apply(state, k.null(), tftypes.NewValue(k.typ, nil))
	if errorsOf(a.Diagnostics) != "" || !k.isNull(a.NewState) || len(h.fake.calls) != 0 {
		t.Fatalf("destroy: %s %v %v", diagText(a.Diagnostics), a.NewState, h.fake.ops())
	}
}

// The installer runs on this machine with the provider's environment: the vCenter's variables
// reach it, nothing else carries them.
func TestVMPowerEnvironment(t *testing.T) {
	t.Setenv("VSPHERE_SERVER", "vcenter.example")
	t.Setenv("VSPHERE_PASSWORD", "vc-s3cr3t")
	h := newHarnessRunning(t, nil, DefaultRunner)
	k := typedOf(h, "stowage_vm_power")
	dir := t.TempDir()
	ctl := filepath.Join(dir, "notes-stow")
	testutil.WriteExecutable(t, ctl, "#!/bin/sh\necho \"$VSPHERE_SERVER $VSPHERE_PASSWORD $*\" > \"$(dirname \"$0\")/seen\"\n"+
		`echo '{"format":1,"vm":"vm-42","uuid":"u","power_state":"on","forced":false}'`+"\n")
	a := k.planApply(nil, k.powerConfig(ctl, "on", nil))
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	seen, err := os.ReadFile(filepath.Join(dir, "seen"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "vcenter.example vc-s3cr3t vm vsphere power on --vm vm-42 --uuid " + powerUUID + " --timeout 10m0s --json\n"; string(seen) != want {
		t.Errorf("the run:\n got %q\nwant %q", seen, want)
	}
	if strings.Contains(k.text(a.NewState), "vc-s3cr3t") {
		t.Error("state holds the vCenter's password")
	}
}

// The create and update timeouts must each be at least a minute longer than shutdown_timeout
// (the installer's off refuses less), each checked once known.
func TestVMPowerTimeoutMargin(t *testing.T) {
	t.Parallel()
	_, k, ctl := powerHarness(t)
	tt := k.typ.AttributeTypes["timeouts"].(tftypes.Object)
	unknown := ptr(tftypes.NewValue(tftypes.String, tftypes.UnknownValue))
	s := func(d string) *tftypes.Value { return ptr(str(d)) }
	for _, c := range []struct {
		shutdown       string
		create, update *tftypes.Value // nil: left out
		want           []string       // the ops refused
	}{
		{"9m", nil, nil, nil},
		{"9m1s", nil, nil, []string{"create", "update"}},
		{"10m", s("11m"), s("11m"), nil},
		{"10m", s("20m"), s("10m59s"), []string{"update"}},
		{"10m", s("10m59s"), s("20m"), []string{"create"}},
		{"30m", unknown, s("31m"), nil},
		{"30m", s("31m"), unknown, nil},
		{"30m", unknown, nil, []string{"update"}},
	} {
		vals := map[string]tftypes.Value{"shutdown_timeout": str(c.shutdown)}
		if c.create != nil || c.update != nil {
			to := map[string]tftypes.Value{}
			if c.create != nil {
				to["create"] = *c.create
			}
			if c.update != nil {
				to["update"] = *c.update
			}
			vals["timeouts"] = fill(tt, to)
		}
		ds := k.validate(k.powerConfig(ctl, "off", vals))
		var got []string
		for _, d := range ds {
			if d.Severity == tfprotov6.DiagnosticSeverityError && d.Summary == "shutdown_timeout leaves no time to force the VM off" {
				got = append(got, strings.Fields(strings.TrimPrefix(d.Detail, "The "))[0])
			}
		}
		if strings.Join(got, ",") != strings.Join(c.want, ",") || errorsOf(ds) != "" && len(got) == 0 {
			t.Errorf("shutdown %s, create %v, update %v: %v, want %v (%s)", c.shutdown, c.create, c.update, got, c.want, diagText(ds))
		}
	}
	// A timeouts block not known yet (another resource's) is checked at the apply.
	if d := errorsOf(k.validate(k.powerConfig(ctl, "off", map[string]tftypes.Value{"shutdown_timeout": str("30m"),
		"timeouts": tftypes.NewValue(tt, tftypes.UnknownValue)}))); d != "" {
		t.Errorf("an unknown timeouts block: %s", d)
	}
	d := errorsOf(k.validate(k.powerConfig(ctl, "off", map[string]tftypes.Value{"shutdown_timeout": str("10m")})))
	for _, w := range []string{"timeouts.update, default 10m0s) is 10m0s", "at least 1m0s longer than shutdown_timeout \"10m\"", "set timeouts.update to 11m0s or more, or lower shutdown_timeout to 9m0s or less"} {
		if !strings.Contains(d, w) {
			t.Errorf("%q lacks %q", d, w)
		}
	}
	// No hint a timeout cannot take: a timeout of 1m or less (no shutdown_timeout fits), a
	// shutdown_timeout no timeout exceeds by 1m (the largest durations, compared without a sum).
	d = errorsOf(k.validate(k.powerConfig(ctl, "off", map[string]tftypes.Value{"shutdown_timeout": str("30s"),
		"timeouts": fill(tt, map[string]tftypes.Value{"create": str("1m")})})))
	if !strings.Contains(d, "set timeouts.create to 1m30s or more.") || strings.Contains(d, "lower") {
		t.Errorf("a 1m timeout: %q", d)
	}
	d = errorsOf(k.validate(k.powerConfig(ctl, "off", map[string]tftypes.Value{"shutdown_timeout": str("2562047h47m")})))
	if !strings.Contains(d, "lower shutdown_timeout to 9m0s or less.") || strings.Contains(d, "set timeouts") || strings.Count(d, "leaves no time") != 2 {
		t.Errorf("the largest shutdown_timeout: %q", d)
	}
	// Neither alone fits: both named, a pair that does.
	d = errorsOf(k.validate(k.powerConfig(ctl, "off", map[string]tftypes.Value{"shutdown_timeout": str("2562047h47m"),
		"timeouts": fill(tt, map[string]tftypes.Value{"create": str("30s")})})))
	if !strings.Contains(d, "The create timeout") || !strings.Contains(d, "lower shutdown_timeout and set timeouts.create to at least 1m0s more (shutdown_timeout 5m and timeouts.create 10m0s, say).") {
		t.Errorf("a 30s timeout, the largest shutdown_timeout: %q", d)
	}
	// A longer timeout is offered only when it is one taken (not past the longest).
	for shutdown, raise := range map[string]bool{"2562047h45m46s": true, "2562047h45m47s": false} {
		d := errorsOf(k.validate(k.powerConfig(ctl, "off", map[string]tftypes.Value{"shutdown_timeout": str(shutdown)})))
		if strings.Contains(d, "set timeouts.create to") != raise || !strings.Contains(d, "lower shutdown_timeout to 9m0s or less") {
			t.Errorf("shutdown_timeout %s: %q", shutdown, d)
		}
	}
	// The longest timeout: the provider's wait past it must not wrap around.
	for _, op := range []string{"create", "read", "update"} {
		for v, want := range map[string]bool{"2562047h46m46s": false, "2562047h46m47s": true} {
			d := errorsOf(k.validate(k.powerConfig(ctl, "off", map[string]tftypes.Value{"timeouts": fill(tt, map[string]tftypes.Value{op: str(v)})})))
			if strings.Contains(d, "timeouts."+op+" is too long") != want || !want && d != "" {
				t.Errorf("timeouts.%s %s: %q", op, v, d)
			}
		}
	}
	if d := errorsOf(k.validate(k.powerConfig(ctl, "off", map[string]tftypes.Value{"shutdown_timeout": str("5m"),
		"timeouts": fill(tt, map[string]tftypes.Value{"create": str("-2562047h47m16s"), "update": str("20m")})}))); !strings.Contains(d, "timeouts.create is not past zero") || strings.Contains(d, "leaves no time") {
		t.Errorf("the least create timeout: %q", d)
	}
	// shutdown_timeout left out is its default, 5m, at validation too.
	for create, want := range map[string]bool{"6m": false, "5m59s": true} {
		d := errorsOf(k.validate(k.powerConfig(ctl, "off", map[string]tftypes.Value{
			"timeouts": fill(tt, map[string]tftypes.Value{"create": str(create)})})))
		if strings.Contains(d, "The create timeout") != want {
			t.Errorf("shutdown_timeout left out, create %s: %q", create, d)
		}
	}
	// The apply's validation refuses it too, the run never made.
	h, k, ctl := powerHarness(t)
	cfg := k.powerConfig(ctl, "off", map[string]tftypes.Value{"shutdown_timeout": str("10m")})
	if a := k.planApplyChecked(cfg); !strings.Contains(errorsOf(a), "leaves no time") || len(h.fake.calls) != 0 {
		t.Errorf("apply: %s %v", errorsOf(a), h.fake.ops())
	}
}

// planApplyChecked validates cfg, then plans and applies it as a create, as OpenTofu does: the
// diagnostics of the first step that fails, or of the apply.
func (k *typed) planApplyChecked(cfg tftypes.Value) []*tfprotov6.Diagnostic {
	if ds := k.validate(cfg); errorsOf(ds) != "" {
		return ds
	}
	p := k.plan(nil, cfg)
	if errorsOf(p.Diagnostics) != "" {
		return p.Diagnostics
	}
	return k.apply(nil, p.PlannedState, cfg).Diagnostics
}

func ptr[T any](v T) *T { return &v }
