package provider

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/norvexlabs/terraform-provider-stowage/internal/target"
)

// configure configures h's provider again with vals.
func (h *harness) configure(vals map[string]tftypes.Value) []*tfprotov6.Diagnostic {
	h.t.Helper()
	cfg := h.dv(h.ptyp, fill(h.ptyp, vals))
	resp, err := h.srv.ConfigureProvider(context.Background(), &tfprotov6.ConfigureProviderRequest{Config: &cfg})
	if err != nil {
		h.t.Fatal(err)
	}
	return resp.Diagnostics
}

// keysUsed are the key files of the connections made, one after another alike told once.
func keysUsed(conns []Connection) string {
	var out []string
	for _, c := range conns {
		if len(out) == 0 || out[len(out)-1] != c.KeyFile {
			out = append(out, c.KeyFile)
		}
	}
	return strings.Join(out, " ")
}

var unknownStr = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)

// The key of a connection: the resource's own, else the provider's, else the environment's, else
// none (ssh's agent and default keys); none on this machine. An unknown one is an error, never the
// next in the order.
func TestKeyFileOrder(t *testing.T) {
	t.Parallel()
	null, unk, host := types.StringNull(), types.StringUnknown(), types.StringValue("app.example")
	val := types.StringValue
	for name, c := range map[string]struct {
		host, own, attr types.String
		env             string
		want, from      string
		fails           bool
	}{
		"own":                       {host, val("/own"), val("/prov"), "/env", "/own", keyOfResource, false},
		"own, the provider unknown": {host, val("/own"), unk, "/env", "/own", keyOfResource, false},
		"provider":                  {host, null, val("~/prov"), "/env", "~/prov", keyOfProvider, false},
		"own empty":                 {host, val(""), val("/prov"), "", "/prov", keyOfProvider, false},
		"environment":               {host, null, null, "/env", "/env", PrivateKeyFileVar, false},
		"provider empty":            {host, null, val(""), "/env", "/env", PrivateKeyFileVar, false},
		"none":                      {host, null, null, "", "", "", false},
		"this machine":              {null, null, val("/prov"), "/env", "", "", false},
		"this machine, unknown":     {null, null, unk, "", "", "", false},
		"provider unknown":          {host, null, unk, "/env", "", "", true},
		"own unknown":               {host, unk, val("/prov"), "/env", "", "", true},
	} {
		var diags diag.Diagnostics
		d := &Data{SSHKey: defaultSSHKey(c.attr, func(k string) string {
			if k != PrivateKeyFileVar {
				t.Errorf("%s: read %s", name, k)
			}
			return c.env
		}, &diags)}
		if diags.HasError() {
			t.Errorf("%s: %v", name, diags)
		}
		got, from, err := d.keyFile(c.host, c.own)
		if got != c.want || from != c.from || (err != nil) != c.fails || c.fails && !errors.Is(err, errKeyUnknown) {
			t.Errorf("%s: %q from %q, %v", name, got, from, err)
		}
	}
	// A path ssh would misread is refused where it was given, the environment's named by its variable,
	// and not read when the provider's own is given.
	for _, c := range []struct {
		attr types.String
		env  string
		want string
	}{
		{val("/k/%h/id"), "", "private_key_file ssh would misread"},
		{null, "/k/$HOME/id", PrivateKeyFileVar + " ssh would misread"},
		{val("/k/id"), "/k/%h/id", ""},
	} {
		var diags diag.Diagnostics
		defaultSSHKey(c.attr, func(string) string { return c.env }, &diags)
		got := ""
		if diags.HasError() {
			got = diags.Errors()[0].Summary()
		}
		if got != c.want {
			t.Errorf("%v, %q: %q, want %q", c.attr, c.env, got, c.want)
		}
	}
}

// The provider's private_key_file reaches a Docker host from a create to a destroy, and is in no
// plan or state; another machine's provider reads the same state with its own key.
func TestProviderKeyOnDocker(t *testing.T) {
	t.Parallel()
	h := newHarness(t, map[string]tftypes.Value{"private_key_file": str("~/keys/one")})
	cfg := h.dockerConfig(map[string]tftypes.Value{"deletion_protection": boolean(false)})
	p := h.plan(nil, cfg)
	a := h.apply(nil, p.PlannedState, cfg)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	r := h.read(a.NewState)
	for what, v := range map[string]*tfprotov6.DynamicValue{"plan": p.PlannedState, "state": a.NewState, "refreshed state": r.NewState} {
		if bytes.Contains(v.MsgPack, []byte("keys/one")) {
			t.Errorf("the %s holds the provider's key file", what)
		}
	}
	if got := keysUsed(h.fake.conns); got != "~/keys/one" {
		t.Fatalf("the create's and the read's keys %q", got)
	}
	if d := errorsOf(h.configure(map[string]tftypes.Value{"private_key_file": str("/other/two")})); d != "" {
		t.Fatal(d)
	}
	h.fake.reset()
	r = h.read(a.NewState)
	if d := errorsOf(r.Diagnostics); d != "" || keysUsed(h.fake.conns) != "/other/two" || !bytes.Equal(r.NewState.MsgPack, a.NewState.MsgPack) {
		t.Fatalf("another machine's refresh: %s %q", d, keysUsed(h.fake.conns))
	}
	if again := h.plan(r.NewState, cfg); !bytes.Equal(again.PlannedState.MsgPack, r.NewState.MsgPack) {
		t.Error("another machine's key plans a change")
	}
	h.fake.reset()
	if d := errorsOf(h.destroy(r.NewState).Diagnostics); d != "" || keysUsed(h.fake.conns) != "/other/two" {
		t.Fatalf("the destroy: %s %q", d, keysUsed(h.fake.conns))
	}
}

// private_key_file taken out of an install is an update in place that reaches nothing, and the
// provider's serves the next refresh.
func TestOwnKeyTakenOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t, map[string]tftypes.Value{"private_key_file": str("/prov/key")})
	docker := func(extra map[string]tftypes.Value) tftypes.Value {
		vals := map[string]tftypes.Value{"host": str("app.example"), "user": str("ops"), "known_hosts_line": str(hostLine), "work_dir": str("/srv")}
		for k, v := range extra {
			vals[k] = v
		}
		return h.dockerConfig(map[string]tftypes.Value{"docker": h.block("docker", vals)})
	}
	state := h.create(docker(map[string]tftypes.Value{"private_key_file": str("/own/key")}))
	if got := keysUsed(h.fake.conns); got != "/own/key" {
		t.Fatalf("the create's keys %q", got)
	}
	h.fake.reset()
	p := h.plan(state, docker(nil))
	if d := errorsOf(p.Diagnostics); d != "" || len(p.RequiresReplace) != 0 {
		t.Fatalf("plan: %s, replace %v", d, p.RequiresReplace)
	}
	a := h.apply(state, p.PlannedState, docker(nil))
	if d := errorsOf(a.Diagnostics); d != "" || len(h.fake.calls) != 0 {
		t.Fatalf("taking the key out: %s, ran %q", d, h.fake.ops())
	}
	conn := map[string]tftypes.Value{}
	if err := h.attrs(a.NewState)["docker"].As(&conn); err != nil || !conn["private_key_file"].IsNull() {
		t.Fatalf("state's key file %v %v", conn["private_key_file"], err)
	}
	if r := h.read(a.NewState); errorsOf(r.Diagnostics) != "" || keysUsed(h.fake.conns) != "/prov/key" {
		t.Fatalf("the refresh after it: %s %q", errorsOf(r.Diagnostics), keysUsed(h.fake.conns))
	}
}

// The same on a VM: its create, its refresh, and the key taken out of it.
func TestProviderKeyOnVM(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	if d := errorsOf(h.configure(map[string]tftypes.Value{"private_key_file": str("/prov/key")})); d != "" {
		t.Fatal(d)
	}
	own := h.vmConfig("1.1.0", map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"private_key_file": str("/own/key")})})
	state := h.create(own)
	if c := f.lastConn(); c.KeyFile != "/own/key" {
		t.Fatalf("the create's key %q", c.KeyFile)
	}
	f.reset()
	a := h.update(state, h.vmConfig("1.1.0", nil))
	if d := errorsOf(a.Diagnostics); d != "" || len(f.ops()) != 0 || vmAttr(t, h, a.NewState, "private_key_file") != "<null>" {
		t.Fatalf("taking the key out: %s, ran %q, state %s", d, f.ops(), vmAttr(t, h, a.NewState, "private_key_file"))
	}
	if r := h.read(a.NewState); errorsOf(r.Diagnostics) != "" || f.lastConn().KeyFile != "/prov/key" || bytes.Contains(r.NewState.MsgPack, []byte("/prov/key")) {
		t.Fatalf("the refresh after it: %s, key %q", errorsOf(r.Diagnostics), f.lastConn().KeyFile)
	}
}

// A key ssh cannot use is refused before the VM's first boot is waited for, named where it was given.
func TestKeyRefusedWhereItWasGiven(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	if d := errorsOf(h.configure(map[string]tftypes.Value{"private_key_file": str("/k/id")})); d != "" {
		t.Fatal(d)
	}
	f.keyErr = &target.KeyError{KeyFile: "/k/id", Reason: "there is no ssh agent: SSH_AUTH_SOCK is not set", Fix: "ssh-add /k/id"}
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "ssh cannot use the provider's private_key_file") || !strings.Contains(got, "ssh-add /k/id") || len(f.ops()) != 0 {
		t.Fatalf("%q, ran %q", got, f.ops())
	}
	for _, d := range a.Diagnostics {
		if d.Attribute != nil {
			t.Errorf("the error names %s, which the resource does not give", d.Attribute)
		}
	}
}

// A provider key not known at plan (another resource writes the file): a refresh keeps state and
// a plan's dry run waits, reaching nothing; an apply that still does not know it is refused; an
// install with its own key is read.
func TestProviderKeyUnknown(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	state := h.create(h.dockerConfig(nil))
	ownBlock := map[string]tftypes.Value{"host": str("app.example"), "user": str("ops"), "known_hosts_line": str(hostLine), "work_dir": str("/srv"), "private_key_file": str("/own/key")}
	owned := h.create(h.dockerConfig(map[string]tftypes.Value{"docker": h.block("docker", ownBlock)}))
	unknown := map[string]tftypes.Value{"private_key_file": unknownStr}
	if d := errorsOf(h.configure(unknown)); d != "" {
		t.Fatal(d)
	}
	h.fake.reset()
	if r := h.read(state); errorsOf(r.Diagnostics) != "" || len(h.fake.calls) != 0 || !bytes.Equal(r.NewState.MsgPack, state.MsgPack) {
		t.Fatalf("read: %s %q", errorsOf(r.Diagnostics), h.fake.ops())
	}
	next := h.dockerConfig(map[string]tftypes.Value{"installer": str("registry.example.com/notes/notes-installer@" + digest2), "plan_dry_run": boolean(true)})
	if p := h.plan(state, next); errorsOf(p.Diagnostics) != "" || !strings.Contains(diagText(p.Diagnostics), "No dry run of this plan yet") || len(h.fake.calls) != 0 {
		t.Fatalf("a dry run: %s %q", diagText(p.Diagnostics), h.fake.ops())
	}
	if r := h.read(owned); errorsOf(r.Diagnostics) != "" || keysUsed(h.fake.conns) != "/own/key" {
		t.Fatalf("an install with its own key: %s %q", errorsOf(r.Diagnostics), keysUsed(h.fake.conns))
	}
	h.fake.reset()
	cfg := h.dockerConfig(nil)
	if got := errorsOf(h.apply(nil, h.plan(nil, cfg).PlannedState, cfg).Diagnostics); !strings.Contains(got, "private_key_file is not known yet") || len(h.fake.calls) != 0 {
		t.Fatalf("an apply: %q %q", got, h.fake.ops())
	}

	v, f := newVMHarness(t)
	vs := v.create(v.vmConfig("1.1.0", nil))
	if d := errorsOf(v.configure(unknown)); d != "" {
		t.Fatal(d)
	}
	f.reset()
	if r := v.read(vs); errorsOf(r.Diagnostics) != "" || len(f.ops()) != 0 || !bytes.Equal(r.NewState.MsgPack, vs.MsgPack) {
		t.Fatalf("a VM's read: %s %q", errorsOf(r.Diagnostics), f.ops())
	}
	p := v.plan(vs, v.vmConfig("1.2.0", map[string]tftypes.Value{"plan_dry_run": boolean(true)}))
	if errorsOf(p.Diagnostics) != "" || !strings.Contains(diagText(p.Diagnostics), "No dry run of this plan yet") || len(f.ops()) != 0 {
		t.Fatalf("a VM's dry run: %s %q", diagText(p.Diagnostics), f.ops())
	}
}

// The kits' runs and the data sources reach their install with the provider's key.
func TestProviderKeyElsewhere(t *testing.T) {
	t.Parallel()
	prov := map[string]tftypes.Value{"private_key_file": str("/prov/key")}
	h, k := kitHarness(t)
	h.fake.set("kit-check", reply{stdout: kitProvenLine})
	if d := errorsOf(h.configure(prov)); d != "" {
		t.Fatal(d)
	}
	used := func(what string) {
		t.Helper()
		if got := keysUsed(h.fake.conns); got != "/prov/key" {
			t.Errorf("%s: keys %q", what, got)
		}
		h.fake.reset()
	}
	a := k.planApply(nil, k.kitConfig(nil))
	if d := errorsOf(a.Diagnostics); d != "" || bytes.Contains(a.NewState.MsgPack, []byte("/prov/key")) {
		t.Fatalf("stowage_kit: %s, its state holds the key: %t", d, d == "")
	}
	used("stowage_kit")
	block := map[string]tftypes.Value{}
	if err := k.dockerBlock().As(&block); err != nil {
		t.Fatal(err)
	}
	block["private_key_file"] = str("/own/key")
	owned := k.planApply(nil, k.kitConfig(map[string]tftypes.Value{"docker": tftypes.NewValue(k.dockerBlock().Type(), block)}))
	if got := keysUsed(h.fake.conns); errorsOf(owned.Diagnostics) != "" || got != "/own/key" {
		t.Fatalf("a kit with its own key: %s, keys %q", errorsOf(owned.Diagnostics), got)
	}
	h.fake.reset()
	if out := k.planApply(owned.NewState, k.kitConfig(nil)); errorsOf(out.Diagnostics) != "" || len(h.fake.calls) != 0 || bytes.Contains(out.NewState.MsgPack, []byte("/own/key")) {
		t.Fatalf("a kit's key taken out: %s, ran %q", errorsOf(out.Diagnostics), h.fake.ops())
	}
	h.fake.reset()
	tk := typedOf(h, "stowage_kit_take")
	tk.planApply(nil, tk.config(map[string]tftypes.Value{"docker": tk.dockerBlock(), "kit_wo": str(kitArmor), "kit_code_wo": str("c"), "kit_wo_version": str("k1")}))
	used("stowage_kit_take")
	ck := typedOf(h, "stowage_kit_check")
	ck.planApply(nil, ck.config(map[string]tftypes.Value{"docker": ck.dockerBlock(), "handoff": str("client"), "instance": str("site-2")}))
	used("stowage_kit_check")
	h.fake.set("status", reply{stdout: statusHeld})
	resp, typ := h.readData("docker", map[string]tftypes.Value{"name": str("notes"), "short_name": str("notes"), "host": str("app.example"), "user": str("ops"),
		"known_hosts_line": str(hostLine), "work_dir": str("/srv")})
	if d := errorsOf(resp.Diagnostics); d != "" || !dataAttrs(t, resp, typ)["private_key_file"].IsNull() {
		t.Fatalf("the docker data source: %s", d)
	}
	used("the docker data source")
	v, f := newVMHarness(t)
	if d := errorsOf(v.configure(prov)); d != "" {
		t.Fatal(d)
	}
	vals := map[string]tftypes.Value{"name": str("notes"), "short_name": str("notes"), "host": str("192.0.2.7"), "user": str("ops"), "known_hosts_line": str(seedLine)}
	if resp, _ := v.readData("vm", vals); errorsOf(resp.Diagnostics) != "" || f.lastConn().KeyFile != "/prov/key" {
		t.Fatalf("the vm data source: %s, key %q", errorsOf(resp.Diagnostics), f.lastConn().KeyFile)
	}
	if d := errorsOf(v.configure(map[string]tftypes.Value{"private_key_file": unknownStr})); d != "" {
		t.Fatal(d)
	}
	f.reset()
	if resp, _ := v.readData("vm", vals); !strings.Contains(errorsOf(resp.Diagnostics), "private_key_file is not known yet") || len(f.ops()) != 0 {
		t.Fatalf("the vm data source, the key unknown: %s", errorsOf(resp.Diagnostics))
	}
}

// The environment's key, read by the provider itself. Sets the environment: not parallel.
func TestKeyFromTheEnvironment(t *testing.T) {
	t.Setenv(PrivateKeyFileVar, "/env/key")
	h := newHarness(t, nil)
	h.create(h.dockerConfig(nil))
	if got := keysUsed(h.fake.conns); got != "/env/key" {
		t.Fatalf("keys %q", got)
	}
	t.Setenv(PrivateKeyFileVar, "/env/%d")
	if got := errorsOf(h.configure(nil)); !strings.Contains(got, PrivateKeyFileVar+" ssh would misread") {
		t.Fatalf("a path ssh expands: %q", got)
	}
}
