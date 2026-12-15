package provider

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/norvexlabs/terraform-provider-stowage/internal/truenas"
	"github.com/norvexlabs/terraform-provider-stowage/internal/truenas/truenastest"
)

// stopHarness is a harness and stowage_truenas_vm_stop, reaching a fake TrueNAS whose VM 7 runs.
func stopHarness(t *testing.T) (*typed, *truenastest.Server) {
	t.Helper()
	s := truenastest.New(t)
	s.Do(func() { s.VMs[7] = "RUNNING" })
	h := newHarnessWith(t, nil, nil, hypervisors{TrueNAS: func(ctx context.Context, _ func(string) string) (*truenas.Client, error) {
		return truenas.Dial(ctx, s.URL, truenastest.Key, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // the fake's own certificate
	}})
	return typedOf(h, "stowage_truenas_vm_stop"), s
}

func (k *typed) stopConfig(id int64, extra map[string]tftypes.Value) tftypes.Value {
	vals := map[string]tftypes.Value{"vm_id": num(id)}
	maps.Copy(vals, extra)
	return k.config(vals)
}

func (k *typed) stopTimeouts(d string) map[string]tftypes.Value {
	tt := k.typ.AttributeTypes["timeouts"].(tftypes.Object)
	return map[string]tftypes.Value{"timeouts": fill(tt, map[string]tftypes.Value{"delete": str(d)})}
}

// stops are the stop and power-off calls the fake took.
func stops(s *truenastest.Server) []string {
	var out []string
	for _, c := range s.Calls() {
		if strings.HasPrefix(c, "vm.stop") || strings.HasPrefix(c, "vm.poweroff") {
			out = append(out, c)
		}
	}
	return out
}

// The create, a refresh and an update reach no TrueNAS; the destroy stops the VM, once.
func TestTrueNASStop(t *testing.T) {
	t.Parallel()
	k, s := stopHarness(t)
	a := k.planApply(nil, k.stopConfig(7, nil))
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if got := k.attrs(a.NewState)["id"]; !got.Equal(str("7")) {
		t.Errorf("id %v, want 7", got)
	}
	if r := k.read(a.NewState); errorsOf(r.Diagnostics) != "" || k.isNull(r.NewState) {
		t.Fatalf("read: %s", errorsOf(r.Diagnostics))
	}
	u := k.planApply(a.NewState, k.stopConfig(7, k.stopTimeouts("20m")))
	if d := errorsOf(u.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if c := s.Calls(); len(c) != 0 {
		t.Fatalf("the create, read and update reached TrueNAS: %q", c)
	}
	d := k.apply(u.NewState, k.null(), tftypes.NewValue(k.typ, nil))
	if errorsOf(d.Diagnostics) != "" || !k.isNull(d.NewState) {
		t.Fatalf("destroy: %s", diagText(d.Diagnostics))
	}
	var st string
	s.Do(func() { st = s.VMs[7] })
	if want := []string{`vm.stop 7 {"force_after_timeout":true}`}; st != "STOPPED" || !slices.Equal(stops(s), want) {
		t.Errorf("VM 7 %s after %q, want STOPPED after %q", st, stops(s), want)
	}
	// Stopped already, or gone: the destroy succeeds, no stop called.
	s.Do(func() { s.VMs[8] = "STOPPED" })
	for _, id := range []int64{7, 8, 9} {
		state := k.planApply(nil, k.stopConfig(id, nil)).NewState
		if d := k.apply(state, k.null(), tftypes.NewValue(k.typ, nil)); errorsOf(d.Diagnostics) != "" || !k.isNull(d.NewState) {
			t.Errorf("VM %d stopped or gone: %s", id, diagText(d.Diagnostics))
		}
	}
	if len(stops(s)) != 1 {
		t.Errorf("a VM stopped or gone was stopped: %q", stops(s))
	}
}

// A change of vm_id replaces the resource: the VM it named is stopped by its destroy.
func TestTrueNASStopReplaces(t *testing.T) {
	t.Parallel()
	k, _ := stopHarness(t)
	state := k.planApply(nil, k.stopConfig(7, nil)).NewState
	p := k.plan(state, k.stopConfig(8, nil))
	if len(p.RequiresReplace) != 1 || !p.RequiresReplace[0].Equal(tftypes.NewAttributePath().WithAttributeName("vm_id")) {
		t.Errorf("requires replace %v, want vm_id", p.RequiresReplace)
	}
}

// A VM the stop leaves running, or a stop cut off by the timeout, fails the destroy and keeps the
// resource: the destroy stops before the VM's devices.
func TestTrueNASStopFails(t *testing.T) {
	t.Parallel()
	k, s := stopHarness(t)
	s.Handle("vm.stop", func([]json.RawMessage) (any, *truenastest.Error) { return s.Start("SUCCESS"), nil }) // the VM stays RUNNING
	state := k.planApply(nil, k.stopConfig(7, nil)).NewState
	d := k.apply(state, k.null(), tftypes.NewValue(k.typ, nil))
	if e := errorsOf(d.Diagnostics); !strings.Contains(e, "Stopping TrueNAS VM 7") || !strings.Contains(e, "VM 7 is RUNNING after vm.stop, not STOPPED") ||
		!strings.Contains(e, "stop it on TrueNAS, then run the apply or destroy again") || strings.Contains(e, "check the API key's rights") || k.isNull(d.NewState) {
		t.Errorf("a VM left running: %s %v", e, d.NewState)
	}
	s.Handle("vm.stop", func([]json.RawMessage) (any, *truenastest.Error) { return s.Start("RUNNING"), nil }) // the job never ends
	state = k.planApply(nil, k.stopConfig(7, k.stopTimeouts("50ms"))).NewState
	d = k.apply(state, k.null(), tftypes.NewValue(k.typ, nil))
	if e := errorsOf(d.Diagnostics); !strings.Contains(e, "the timeout, 50ms, ran out: stop the VM on TrueNAS, then run the apply or destroy again") || k.isNull(d.NewState) {
		t.Errorf("a stop cut off: %s", e)
	}
	// Run again once the VM stopped meanwhile, with the default timeout (the 50ms one would bound
	// the API's dial too, which a loaded machine exceeds): done, nothing called again.
	s.Do(func() { s.VMs[7] = "STOPPED" })
	state = k.planApply(nil, k.stopConfig(7, nil)).NewState
	if d := k.apply(state, k.null(), tftypes.NewValue(k.typ, nil)); errorsOf(d.Diagnostics) != "" || !k.isNull(d.NewState) {
		t.Errorf("a stop run again: %s", diagText(d.Diagnostics))
	}
	// A call TrueNAS refuses: its error, with the key's rights named.
	s.Handle("vm.stop", func([]json.RawMessage) (any, *truenastest.Error) {
		return nil, &truenastest.Error{Code: 13, Message: "Not authorized"}
	})
	s.Handle("vm.query", func([]json.RawMessage) (any, *truenastest.Error) {
		return nil, &truenastest.Error{Code: 13, Message: "Not authorized"}
	})
	state2 := k.planApply(nil, k.stopConfig(7, nil)).NewState
	d = k.apply(state2, k.null(), tftypes.NewValue(k.typ, nil))
	if e := errorsOf(d.Diagnostics); !strings.Contains(e, "Not authorized") || !strings.Contains(e, "check the API key's rights (vm.query, core.get_jobs, vm.stop, vm.poweroff)") || k.isNull(d.NewState) {
		t.Errorf("a refused call: %s", e)
	}
	// A connection the timeout cuts off (a host that never answers): the variables, and the timeout.
	k2 := typedOf(newHarnessWith(t, nil, nil, hypervisors{TrueNAS: func(ctx context.Context, _ func(string) string) (*truenas.Client, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}), "stowage_truenas_vm_stop")
	state = k2.planApply(nil, k2.stopConfig(7, k2.stopTimeouts("50ms"))).NewState
	d = k2.apply(state, k2.null(), tftypes.NewValue(k2.typ, nil))
	if e := errorsOf(d.Diagnostics); !strings.Contains(e, "the timeout, 50ms, ran out") || !strings.Contains(e, "check the TrueNAS host") || k2.isNull(d.NewState) {
		t.Errorf("a connection cut off: %s", e)
	}
}

func TestTrueNASStopValidation(t *testing.T) {
	t.Parallel()
	k, _ := stopHarness(t)
	for _, c := range []struct {
		id      int64
		timeout string
		want    string
	}{
		{1, "", ""},
		{0, "", "vm_id value must be at least 1"},
		{-3, "", "vm_id value must be at least 1"},
		{1, "1s", ""},
		{1, "0s", "timeouts.delete is not past zero"},
		{1, "-1m", "timeouts.delete is not past zero"},
	} {
		var extra map[string]tftypes.Value
		if c.timeout != "" {
			extra = k.stopTimeouts(c.timeout)
		}
		d := errorsOf(k.validate(k.stopConfig(c.id, extra)))
		if (c.want == "") != (d == "") || !strings.Contains(strings.ReplaceAll(d, "Attribute ", ""), c.want) {
			t.Errorf("vm_id %d, timeouts.delete %q: %q, want %q", c.id, c.timeout, d, c.want)
		}
	}
}

// The TrueNAS host, its key and its certificate's check are the environment's, as truenas/truenas
// reads them, at each run: a variable missing fails the destroy naming the variables and keeps
// the resource; set, they reach the host, the key in no state.
func TestTrueNASStopEnvironment(t *testing.T) {
	s := truenastest.New(t)
	s.Do(func() { s.VMs[7], s.VMs[8], s.VMs[9] = "RUNNING", "RUNNING", "RUNNING" })
	k := typedOf(newHarnessRunning(t, nil, nil), "stowage_truenas_vm_stop")
	env := s.Env(t)
	for _, v := range []string{"TRUENAS_ENDPOINT", "TRUENAS_URL", "TRUENAS_API_KEY", "TRUENAS_CA_CERT", "TRUENAS_INSECURE_SKIP_VERIFY"} {
		t.Setenv(v, "")
	}
	const fix = "check the TrueNAS host and its API key in TRUENAS_ENDPOINT (as truenas/truenas reads it) or TRUENAS_URL and TRUENAS_API_KEY, " +
		"and for its certificate TRUENAS_CA_CERT (its CA) or TRUENAS_INSECURE_SKIP_VERIFY=1 (this provider's: truenas/truenas's insecure is not read); then run the apply or destroy again"
	destroy := func(id int64) string {
		t.Helper()
		state := k.planApply(nil, k.stopConfig(id, nil)).NewState
		if strings.Contains(k.text(state), truenastest.Key) {
			t.Error("the API key is in the state")
		}
		d := k.apply(state, k.null(), tftypes.NewValue(k.typ, nil))
		e := errorsOf(d.Diagnostics)
		if (e == "") != k.isNull(d.NewState) {
			t.Errorf("VM %d: the resource kept %v after %q", id, !k.isNull(d.NewState), e)
		}
		return e
	}
	if e := destroy(7); !strings.Contains(e, "TRUENAS_ENDPOINT") || !strings.Contains(e, fix) {
		t.Errorf("no variables: %s", e)
	}
	for v, val := range env {
		t.Setenv(v, val)
	}
	if e := destroy(7); e != "" {
		t.Errorf("the variables set: %s", e)
	}
	// The certificate: unchecked by TRUENAS_INSECURE_SKIP_VERIFY, checked without it and without
	// its CA (the hint naming both).
	t.Setenv("TRUENAS_CA_CERT", "")
	if e := destroy(8); !strings.Contains(e, "certificate") || !strings.Contains(e, fix) {
		t.Errorf("an unknown certificate: %s", e)
	}
	t.Setenv("TRUENAS_INSECURE_SKIP_VERIFY", "1")
	if e := destroy(8); e != "" {
		t.Errorf("TRUENAS_INSECURE_SKIP_VERIFY: %s", e)
	}
	if want := []string{`vm.stop 7 {"force_after_timeout":true}`, `vm.stop 8 {"force_after_timeout":true}`}; !slices.Equal(stops(s), want) {
		t.Errorf("stops %q, want %q", stops(s), want)
	}
}
