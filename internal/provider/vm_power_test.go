package provider

import (
	"context"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/norvexlabs/terraform-provider-stowage/internal/vsphere"
	"github.com/norvexlabs/terraform-provider-stowage/internal/vsphere/vspheretest"
)

const (
	powerVM   = "vm-42"
	powerUUID = "4231b0a6-1111-2222-3333-44445555aBcD"
)

// inMemory serves a request with a handler, in this process: no network is reached.
type inMemory struct{ h http.Handler }

func (m inMemory) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	m.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

// powerHarness is a harness and stowage_vm_power, logging in to a fake vCenter with one VM,
// powerVM, off, whose guest shuts down when asked.
func powerHarness(t *testing.T) (*harness, *typed, *vspheretest.VCenter) {
	t.Helper()
	vc := &vspheretest.VCenter{User: "op@vsphere.local", Pass: "pw", VMs: map[string]*vspheretest.VM{
		powerVM: {Name: "notes", UUID: strings.ToLower(powerUUID), Power: "POWERED_OFF", Tools: true, Shutdown: true}}}
	base := &url.URL{Scheme: "https", Host: "vcenter.test"}
	h := newHarnessWith(t, nil, nil, hypervisors{VSphere: func(ctx context.Context) (*vsphere.Client, error) {
		return vsphere.Login(ctx, base, "op@vsphere.local", "pw", &http.Client{Transport: inMemory{vc}})
	}})
	return h, typedOf(h, "stowage_vm_power"), vc
}

func (k *typed) powerConfig(power string, extra map[string]tftypes.Value) tftypes.Value {
	vals := map[string]tftypes.Value{"platform": str("vmware"), "vm": str(powerVM), "vm_uuid": str(powerUUID), "power": str(power)}
	maps.Copy(vals, extra)
	return k.config(vals)
}

// did is the vCenter's actions since the last call, which it forgets.
func did(vc *vspheretest.VCenter, seen *int) []string {
	all := vc.Did()
	d := all[*seen:]
	*seen = len(all)
	return d
}

// The create powers the VM through vCenter, one session closed after it: no installer runs.
func TestVMPowerCreate(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		power, from string
		want        []string
	}{
		{"on", "POWERED_OFF", []string{"start", "logout"}},
		{"off", "POWERED_ON", []string{"shutdown", "logout"}},
		{"on", "POWERED_ON", []string{"logout"}}, // in the state asked already: left
	} {
		h, k, vc := powerHarness(t)
		vc.VMs[powerVM].Power = c.from
		a := k.planApply(nil, k.powerConfig(c.power, nil))
		if len(a.Diagnostics) != 0 {
			t.Fatalf("%s: %s", c.power, diagText(a.Diagnostics))
		}
		if got := vc.Did(); !slices.Equal(got, c.want) {
			t.Errorf("%s from %s: %v, want %v", c.power, c.from, got, c.want)
		}
		at := k.attrs(a.NewState)
		if asString(t, at["power_state"]) != c.power || asString(t, at["id"]) != powerVM || asString(t, at["shutdown_timeout"]) != "5m" || !at["force_off"].Equal(boolean(true)) || !at["ctl_path"].IsNull() {
			t.Errorf("%s: state %v", c.power, at)
		}
		if len(h.fake.calls) != 0 {
			t.Errorf("%s: an installer ran: %v", c.power, h.fake.ops())
		}
	}
}

// A change of power is an update in place whose plan has nothing unknown, and powers the VM.
func TestVMPowerUpdate(t *testing.T) {
	t.Parallel()
	_, k, vc := powerHarness(t)
	seen := 0
	state := k.planApply(nil, k.powerConfig("on", nil)).NewState
	did(vc, &seen)
	off := k.powerConfig("off", nil)
	p := k.plan(state, off)
	if d := errorsOf(p.Diagnostics); d != "" {
		t.Fatal(d)
	}
	pv, err := p.PlannedState.Unmarshal(k.typ)
	if err != nil {
		t.Fatal(err)
	}
	if !pv.IsFullyKnown() || asString(t, k.attrs(p.PlannedState)["power_state"]) != "off" || len(p.RequiresReplace) != 0 {
		t.Fatalf("a power-only plan: %v %v", pv, p.RequiresReplace)
	}
	a := k.apply(state, p.PlannedState, off)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	k.consistent(p.PlannedState, a.NewState)
	if got := did(vc, &seen); !slices.Equal(got, []string{"shutdown", "logout"}) || vc.State(powerVM) != "POWERED_OFF" {
		t.Errorf("off: %v, %s", got, vc.State(powerVM))
	}
	a = k.planApply(a.NewState, k.powerConfig("on", nil))
	if got := did(vc, &seen); errorsOf(a.Diagnostics) != "" || !slices.Equal(got, []string{"start", "logout"}) || asString(t, k.attrs(a.NewState)["power_state"]) != "on" {
		t.Errorf("on: %s %v %v", diagText(a.Diagnostics), got, k.attrs(a.NewState))
	}
}

// A change of anything but power — ctl_path (going to null, from a state of 0.16.0, which ran an
// installer), shutdown_timeout, force_off, the timeouts — is recorded and reaches no vCenter: no
// session, no power action.
func TestVMPowerUpdateOfTheRestReachesNoVCenter(t *testing.T) {
	t.Parallel()
	_, k, vc := powerHarness(t)
	tt := k.typ.AttributeTypes["timeouts"].(tftypes.Object)
	old := k.powerConfig("on", map[string]tftypes.Value{"ctl_path": str("/home/op/.cache/terraform-provider-stowage/installers/notes-stow")})
	if ds := k.validate(old); errorsOf(ds) != "" || !strings.Contains(diagText(ds), "ctl_path is ignored") {
		t.Fatalf("ctl_path is not deprecated: %s", diagText(ds))
	}
	state := k.planApply(nil, old).NewState
	seen := len(vc.Did())
	for name, cfg := range map[string]tftypes.Value{
		"ctl_path":         k.powerConfig("on", nil),
		"shutdown_timeout": k.powerConfig("on", map[string]tftypes.Value{"shutdown_timeout": str("90s")}),
		"force_off":        k.powerConfig("on", map[string]tftypes.Value{"force_off": boolean(false)}),
		"timeouts":         k.powerConfig("on", map[string]tftypes.Value{"timeouts": fill(tt, map[string]tftypes.Value{"update": str("20m")})}),
	} {
		p := k.plan(state, cfg)
		if errorsOf(p.Diagnostics) != "" || len(p.RequiresReplace) != 0 || samePlan(t, k, state, p.PlannedState) {
			t.Fatalf("%s: not an update in place: %s %v", name, diagText(p.Diagnostics), p.RequiresReplace)
		}
		a := k.apply(state, p.PlannedState, cfg)
		if errorsOf(a.Diagnostics) != "" {
			t.Fatalf("%s: %s", name, diagText(a.Diagnostics))
		}
		k.consistent(p.PlannedState, a.NewState)
		if got := did(vc, &seen); len(got) != 0 {
			t.Errorf("%s: the update reached the vCenter: %v", name, got)
		}
		if name == "ctl_path" && !k.attrs(a.NewState)["ctl_path"].IsNull() {
			t.Errorf("ctl_path: state %v", k.attrs(a.NewState))
		}
	}
}

// A power not known at plan leaves power_state unknown: the apply may leave either.
func TestVMPowerUnknownPower(t *testing.T) {
	t.Parallel()
	_, k, _ := powerHarness(t)
	state := k.planApply(nil, k.powerConfig("on", nil)).NewState
	p := k.plan(state, k.powerConfig("", map[string]tftypes.Value{"power": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)}))
	if d := errorsOf(p.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if ps := k.attrs(p.PlannedState)["power_state"]; ps.IsKnown() {
		t.Errorf("power_state planned %v with power unknown", ps)
	}
}

// vm, vm_uuid and platform replace the resource.
func TestVMPowerReplaces(t *testing.T) {
	t.Parallel()
	_, k, _ := powerHarness(t)
	state := k.planApply(nil, k.powerConfig("on", nil)).NewState
	for attr, v := range map[string]string{"vm": "vm-43", "vm_uuid": "4231b0a6-1111-2222-3333-444455556666"} {
		p := k.plan(state, k.powerConfig("on", map[string]tftypes.Value{attr: str(v)}))
		if len(p.RequiresReplace) != 1 || p.RequiresReplace[0].String() != tftypes.NewAttributePath().WithAttributeName(attr).String() {
			t.Errorf("%s: requires replace %v", attr, p.RequiresReplace)
		}
	}
}

// A read records the state it finds: another than power is planned back, and the update brings it
// back; a VM gone — removed, or its moid now another VM's — removes the resource; a read that
// fails is an error naming the VM.
func TestVMPowerRead(t *testing.T) {
	t.Parallel()
	_, k, vc := powerHarness(t)
	cfg := k.powerConfig("on", nil)
	state := k.planApply(nil, cfg).NewState
	seen := len(vc.Did())
	vc.VMs[powerVM].Power = "SUSPENDED"
	r := k.read(state)
	if d := errorsOf(r.Diagnostics); d != "" {
		t.Fatal(d)
	}
	at := k.attrs(r.NewState)
	if asString(t, at["power_state"]) != "suspended" || asString(t, at["power"]) != "on" {
		t.Fatalf("drift: %v", at)
	}
	if got := did(vc, &seen); !slices.Equal(got, []string{"logout"}) {
		t.Errorf("a read acts: %v", got)
	}
	p := k.plan(r.NewState, cfg)
	if asString(t, k.attrs(p.PlannedState)["power_state"]) != "on" || samePlan(t, k, r.NewState, p.PlannedState) {
		t.Fatalf("the drift is not planned back: %v", k.attrs(p.PlannedState))
	}
	a := k.apply(r.NewState, p.PlannedState, cfg)
	if got := did(vc, &seen); errorsOf(a.Diagnostics) != "" || !slices.Equal(got, []string{"start", "logout"}) || vc.State(powerVM) != "POWERED_ON" {
		t.Fatalf("the update back: %s %v", diagText(a.Diagnostics), got)
	}

	vc.VMs[powerVM].UUID = "4231b0a6-1111-2222-3333-444455556666"
	if r := k.read(a.NewState); errorsOf(r.Diagnostics) != "" || !k.isNull(r.NewState) {
		t.Fatalf("another VM at the moid: %s %v", diagText(r.Diagnostics), r.NewState)
	}
	delete(vc.VMs, powerVM)
	if r := k.read(a.NewState); errorsOf(r.Diagnostics) != "" || !k.isNull(r.NewState) {
		t.Fatalf("absent: %s %v", diagText(r.Diagnostics), r.NewState)
	}
	vc.Pass = "changed"
	if d := errorsOf(k.read(a.NewState).Diagnostics); !strings.Contains(d, "Reading the VM's power state") || !strings.Contains(d, "logging in to vcenter.test as op@vsphere.local") || !strings.Contains(d, "UNAUTHENTICATED") {
		t.Fatalf("a failed login: %s", d)
	}
}

// stalling is inMemory whose answers to the calls stall names never come: the request waits for
// its context's end.
type stalling struct {
	inMemory
	stall *atomic.Value // the path's start that stalls ("" none)
}

func (s stalling) RoundTrip(r *http.Request) (*http.Response, error) {
	if p, _ := s.stall.Load().(string); p != "" && strings.HasPrefix(r.URL.Path, p) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	return s.inMemory.RoundTrip(r)
}

// A run its timeout cuts — at the login, or at an API call after it, at a create or a read — says
// so, naming the way out. (The plan here skips the validation that holds a create's timeout to
// shutdown_timeout's margin.)
func TestVMPowerTimeout(t *testing.T) {
	t.Parallel()
	vc := &vspheretest.VCenter{User: "u", Pass: "p", VMs: map[string]*vspheretest.VM{powerVM: {Name: "notes", UUID: powerUUID, Power: "POWERED_OFF"}}}
	var stall atomic.Value
	stall.Store("")
	h := newHarnessWith(t, nil, nil, hypervisors{VSphere: func(ctx context.Context) (*vsphere.Client, error) {
		return vsphere.Login(ctx, &url.URL{Scheme: "https", Host: "vcenter.test"}, "u", "p", &http.Client{Transport: stalling{inMemory{vc}, &stall}})
	}})
	k := typedOf(h, "stowage_vm_power")
	tt := k.typ.AttributeTypes["timeouts"].(tftypes.Object)
	cfg := k.powerConfig("on", map[string]tftypes.Value{"timeouts": fill(tt, map[string]tftypes.Value{"create": str("50ms"), "read": str("50ms")})})
	const cut = "context deadline exceeded (the timeout, 50ms, ran out: apply again, or give a longer one in timeouts)"
	stall.Store("/api/vcenter/vm/" + powerVM + "/power")
	if d := errorsOf(k.planApply(nil, cfg).Diagnostics); !strings.Contains(d, "Powering the VM on: vm-42") || !strings.Contains(d, cut) {
		t.Errorf("a create cut off: %s", d)
	}
	stall.Store("")
	state := k.planApply(nil, cfg).NewState
	for _, p := range []string{"/api/vcenter/vm/", "/api/session"} {
		stall.Store(p)
		if d := errorsOf(k.read(state).Diagnostics); !strings.Contains(d, "Reading the VM's power state") || !strings.Contains(d, cut) {
			t.Errorf("a read cut off at %s: %s", p, d)
		}
	}
}

// The apply's failures are errors with the vCenter's reason and the way out; a failed create saves
// nothing, a failed update keeps state as it was.
func TestVMPowerErrors(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		vm   func(*vspheretest.VM, *vspheretest.VCenter)
		cfg  map[string]tftypes.Value
		want string
	}{
		"gone": {func(_ *vspheretest.VM, vc *vspheretest.VCenter) { delete(vc.VMs, powerVM) }, nil,
			"Powering the VM off: the VM vm-42 (BIOS UUID " + powerUUID + ") is not on the vCenter: make the VM again, or give vm the moid"},
		"not forced": {func(vm *vspheretest.VM, _ *vspheretest.VCenter) { vm.Tools = false },
			map[string]tftypes.Value{"force_off": boolean(false), "shutdown_timeout": str("1ns")},
			"vm-42 (" + powerUUID + "): the VM vm-42 was not asked to shut its guest down within 1ns (guest NOT_RUNNING): power it off in vSphere, or apply again with force_off = true"},
		"login": {func(_ *vspheretest.VM, vc *vspheretest.VCenter) { vc.EmptyToken = true }, nil,
			"Powering the VM off: logging in to vcenter.test as op@vsphere.local: no session token in the answer"},
	} {
		_, k, vc := powerHarness(t)
		vc.VMs[powerVM].Power = "POWERED_ON"
		on := k.planApply(nil, k.powerConfig("on", c.cfg)).NewState
		c.vm(vc.VMs[powerVM], vc)
		cfg := k.powerConfig("off", c.cfg)
		p := k.plan(on, cfg)
		a := k.apply(on, p.PlannedState, cfg)
		if d := errorsOf(a.Diagnostics); !strings.Contains(d, c.want) {
			t.Errorf("%s update: %q, want %q", name, d, c.want)
		}
		if at := k.attrs(a.NewState); asString(t, at["power"]) != "on" || asString(t, at["power_state"]) != "on" {
			t.Errorf("%s: a failed update saves %v", name, at)
		}
		p = k.plan(nil, cfg)
		if a := k.apply(nil, p.PlannedState, cfg); !strings.Contains(errorsOf(a.Diagnostics), c.want) || !k.isNull(a.NewState) {
			t.Errorf("%s create: %s %v", name, diagText(a.Diagnostics), a.NewState)
		}
	}
}

// A VM forced off is a warning saying why; a guest's shutdown is none.
func TestVMPowerForced(t *testing.T) {
	t.Parallel()
	_, k, vc := powerHarness(t)
	vc.VMs[powerVM].Power = "SUSPENDED"
	a := k.planApply(nil, k.powerConfig("off", nil))
	if errorsOf(a.Diagnostics) != "" {
		t.Fatal(diagText(a.Diagnostics))
	}
	var warned bool
	for _, d := range a.Diagnostics {
		warned = warned || d.Severity == tfprotov6.DiagnosticSeverityWarning && d.Summary == "The VM was forced off" && strings.Contains(d.Detail, "the VM vm-42 is suspended (its guest cannot shut down): powered it off")
	}
	if !warned || vc.State(powerVM) != "POWERED_OFF" {
		t.Errorf("no warning: %s", diagText(a.Diagnostics))
	}
	_, k, vc = powerHarness(t)
	vc.VMs[powerVM].Power = "POWERED_ON"
	if a := k.planApply(nil, k.powerConfig("off", nil)); len(a.Diagnostics) != 0 || vc.State(powerVM) != "POWERED_OFF" {
		t.Errorf("a shutdown warned: %s", diagText(a.Diagnostics))
	}
}

// A destroy forgets the resource and reaches no vCenter: the VM keeps its power.
func TestVMPowerDeleteRunsNothing(t *testing.T) {
	t.Parallel()
	_, k, vc := powerHarness(t)
	state := k.planApply(nil, k.powerConfig("on", nil)).NewState
	seen := len(vc.Did())
	a := k.apply(state, k.null(), tftypes.NewValue(k.typ, nil))
	if errorsOf(a.Diagnostics) != "" || !k.isNull(a.NewState) || len(did(vc, &seen)) != 0 || vc.State(powerVM) != "POWERED_ON" {
		t.Fatalf("destroy: %s %v %v", diagText(a.Diagnostics), a.NewState, vc.Did())
	}
}

// The vCenter and its account are the environment's, as vmware/vsphere reads it: a variable
// missing or malformed fails the apply naming them, and a set one reaches the vCenter, its password
// in no state.
func TestVMPowerEnvironment(t *testing.T) {
	vc := &vspheretest.VCenter{User: "op@vsphere.local", Pass: "vc-s3cr3t", VMs: map[string]*vspheretest.VM{
		powerVM: {Name: "notes", UUID: powerUUID, Power: "POWERED_OFF"}}}
	srv := httptest.NewUnstartedServer(vc)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // the unchecked certificate's refusal, expected
	srv.StartTLS()
	t.Cleanup(srv.Close)
	h := newHarnessRunning(t, nil, nil)
	k := typedOf(h, "stowage_vm_power")
	host := strings.TrimPrefix(srv.URL, "https://")
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"VSPHERE_SERVER": ""}, "VSPHERE_SERVER \"\": the vCenter's host name or address"},
		{map[string]string{"VSPHERE_SERVER": "https://" + host}, "no scheme or path"},
		{map[string]string{"VSPHERE_SERVER": host, "VSPHERE_USER": ""}, "VSPHERE_USER is not set: set VSPHERE_SERVER, VSPHERE_USER and VSPHERE_PASSWORD (and VSPHERE_ALLOW_UNVERIFIED_SSL for a certificate not checked) as for vmware/vsphere"},
		{map[string]string{"VSPHERE_SERVER": host, "VSPHERE_USER": vc.User, "VSPHERE_PASSWORD": vc.Pass, "VSPHERE_ALLOW_UNVERIFIED_SSL": "maybe"}, `VSPHERE_ALLOW_UNVERIFIED_SSL "maybe": true or false`},
		{map[string]string{"VSPHERE_SERVER": host, "VSPHERE_USER": vc.User, "VSPHERE_PASSWORD": vc.Pass, "VSPHERE_ALLOW_UNVERIFIED_SSL": ""}, "certificate"},
		{map[string]string{"VSPHERE_SERVER": host, "VSPHERE_USER": vc.User, "VSPHERE_PASSWORD": vc.Pass, "VSPHERE_ALLOW_UNVERIFIED_SSL": "true"}, ""},
	} {
		for _, v := range []string{"VSPHERE_SERVER", "VSPHERE_USER", "VSPHERE_PASSWORD", "VSPHERE_ALLOW_UNVERIFIED_SSL"} {
			t.Setenv(v, c.env[v])
		}
		a := k.planApply(nil, k.powerConfig("on", nil))
		d := errorsOf(a.Diagnostics)
		if (c.want == "") != (d == "") || !strings.Contains(d, c.want) {
			t.Errorf("%v: %q, want %q", c.env, d, c.want)
		}
		if c.want == "" && (vc.State(powerVM) != "POWERED_ON" || strings.Contains(k.text(a.NewState), vc.Pass)) {
			t.Errorf("the run: %s, state %s", vc.State(powerVM), k.text(a.NewState))
		}
	}
}

func TestVMPowerValidation(t *testing.T) {
	t.Parallel()
	_, k, _ := powerHarness(t)
	for _, c := range []struct {
		attr, value, want string
	}{
		{"platform", "vmware", ""},
		{"platform", "truenas", `value must be one of: ["vmware"]`},
		{"vm", "vm-7", ""},
		{"vm", "42", `vm "42": the VM's managed object id, vm-<number>`},
		{"vm_uuid", "4231B0A6-1111-2222-3333-44445555ABCD", ""},
		{"vm_uuid", "not-a-uuid", `vm_uuid "not-a-uuid": the VM's BIOS UUID`},
		{"power", "off", ""},
		{"power", "suspended", `value must be one of: ["on" "off"]`},
		{"shutdown_timeout", "1ns", ""},
		{"shutdown_timeout", "0s", "shutdown_timeout is not past zero"},
		{"shutdown_timeout", "-1m", "shutdown_timeout is not past zero"},
		{"shutdown_timeout", "5 minutes", "shutdown_timeout is not a duration"},
	} {
		d := errorsOf(k.validate(k.powerConfig("on", map[string]tftypes.Value{c.attr: str(c.value)})))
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
			for _, d := range k.validate(k.powerConfig("on", map[string]tftypes.Value{"timeouts": fill(tt, map[string]tftypes.Value{op: str(v)})})) {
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

// The create and update timeouts must each be at least a minute longer than shutdown_timeout
// (the installer's off refuses less), each checked once known.
func TestVMPowerTimeoutMargin(t *testing.T) {
	t.Parallel()
	_, k, _ := powerHarness(t)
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
		ds := k.validate(k.powerConfig("off", vals))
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
	if d := errorsOf(k.validate(k.powerConfig("off", map[string]tftypes.Value{"shutdown_timeout": str("30m"),
		"timeouts": tftypes.NewValue(tt, tftypes.UnknownValue)}))); d != "" {
		t.Errorf("an unknown timeouts block: %s", d)
	}
	d := errorsOf(k.validate(k.powerConfig("off", map[string]tftypes.Value{"shutdown_timeout": str("10m")})))
	for _, w := range []string{"timeouts.update, default 10m0s) is 10m0s", "at least 1m0s longer than shutdown_timeout \"10m\"", "set timeouts.update to 11m0s or more, or lower shutdown_timeout to 9m0s or less"} {
		if !strings.Contains(d, w) {
			t.Errorf("%q lacks %q", d, w)
		}
	}
	// No hint a timeout cannot take: a timeout of 1m or less (no shutdown_timeout fits), a
	// shutdown_timeout no timeout exceeds by 1m (the largest durations, compared without a sum).
	d = errorsOf(k.validate(k.powerConfig("off", map[string]tftypes.Value{"shutdown_timeout": str("30s"),
		"timeouts": fill(tt, map[string]tftypes.Value{"create": str("1m")})})))
	if !strings.Contains(d, "set timeouts.create to 1m30s or more.") || strings.Contains(d, "lower") {
		t.Errorf("a 1m timeout: %q", d)
	}
	d = errorsOf(k.validate(k.powerConfig("off", map[string]tftypes.Value{"shutdown_timeout": str("2562047h47m")})))
	if !strings.Contains(d, "lower shutdown_timeout to 9m0s or less.") || strings.Contains(d, "set timeouts") || strings.Count(d, "leaves no time") != 2 {
		t.Errorf("the largest shutdown_timeout: %q", d)
	}
	// Neither alone fits: both named, a pair that does.
	d = errorsOf(k.validate(k.powerConfig("off", map[string]tftypes.Value{"shutdown_timeout": str("2562047h47m"),
		"timeouts": fill(tt, map[string]tftypes.Value{"create": str("30s")})})))
	if !strings.Contains(d, "The create timeout") || !strings.Contains(d, "lower shutdown_timeout and set timeouts.create to at least 1m0s more (shutdown_timeout 5m and timeouts.create 10m0s, say).") {
		t.Errorf("a 30s timeout, the largest shutdown_timeout: %q", d)
	}
	// A longer timeout is offered only when it is one taken (not past the longest).
	for shutdown, raise := range map[string]bool{"2562047h46m16s": true, "2562047h46m17s": false} {
		d := errorsOf(k.validate(k.powerConfig("off", map[string]tftypes.Value{"shutdown_timeout": str(shutdown)})))
		if strings.Contains(d, "set timeouts.create to") != raise || !strings.Contains(d, "lower shutdown_timeout to 9m0s or less") {
			t.Errorf("shutdown_timeout %s: %q", shutdown, d)
		}
	}
	if d := errorsOf(k.validate(k.powerConfig("off", map[string]tftypes.Value{"shutdown_timeout": str("5m"),
		"timeouts": fill(tt, map[string]tftypes.Value{"create": str("-2562047h47m16s"), "update": str("20m")})}))); !strings.Contains(d, "timeouts.create is not past zero") || strings.Contains(d, "leaves no time") {
		t.Errorf("the least create timeout: %q", d)
	}
	// shutdown_timeout left out is its default, 5m, at validation too.
	for create, want := range map[string]bool{"6m": false, "5m59s": true} {
		d := errorsOf(k.validate(k.powerConfig("off", map[string]tftypes.Value{
			"timeouts": fill(tt, map[string]tftypes.Value{"create": str(create)})})))
		if strings.Contains(d, "The create timeout") != want {
			t.Errorf("shutdown_timeout left out, create %s: %q", create, d)
		}
	}
	// The apply's validation refuses it too, the run never made.
	h, k, _ := powerHarness(t)
	cfg := k.powerConfig("off", map[string]tftypes.Value{"shutdown_timeout": str("10m")})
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
