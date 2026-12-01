package provider

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const seedJSON = `{"format":1,"platform":"truenas","user_data":"#cloud-config\nssh_keys: …\n","known_hosts_line":"vm-seed-host-key ssh-ed25519 ` + edKey + `",
"fingerprint":"SHA256:abc","host_key_private":"-----BEGIN OPENSSH PRIVATE KEY-----\nx\n","disk":{"truenas":{"format":"qcow2","image":"registry.example.com/notes/notes-disk@` + digest + `","os_gib":23,"disk_gib":43},
"aws":{"format":"raw","image":"registry.example.com/notes/notes-disk@` + digest + `","os_gib":23,"image_gib":23,"disk_gib":43,"cloud_image":"notes-0123456789ab"}},"waiting":["API_KEY"],
"meta_data":"instance-id: app\nlocal-hostname: app\n","app_gib":20,"disk_file":{"path":"/disks/notes.qcow2","format":"qcow2","sha256":"ab12","disk_gib":43},"await_secrets":true}`

// seedHarness drives stowage_vm_seed through the protocol; the fake's "install" op is the
// fetched installer's run that is neither describe nor upgrade: vm seed.
type seedHarness struct {
	*harness
	styp tftypes.Object
}

func newSeedHarness(t *testing.T, providerConfig map[string]tftypes.Value) *seedHarness {
	h := newHarness(t, providerConfig)
	s, err := h.srv.GetProviderSchema(context.Background(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	sh := &seedHarness{harness: h, styp: s.ResourceSchemas["stowage_vm_seed"].ValueType().(tftypes.Object)}
	h.fake.set("describe", reply{stdout: strings.Replace(describe1, `"shapes":["docker"]`, `"shapes":["docker","kairos"]`, 1)})
	h.fake.set("install", reply{stdout: seedJSON})
	return sh
}

func (s *seedHarness) config(vals map[string]tftypes.Value) tftypes.Value {
	base := map[string]tftypes.Value{"installer": str(image), "platform": str("truenas")}
	for k, v := range vals {
		base[k] = v
	}
	return fill(s.styp, base)
}

func (s *seedHarness) validate(config tftypes.Value) []*tfprotov6.Diagnostic {
	cfg := s.dv(s.styp, config)
	resp, err := s.srv.ValidateResourceConfig(context.Background(), &tfprotov6.ValidateResourceConfigRequest{TypeName: "stowage_vm_seed", Config: &cfg})
	if err != nil {
		s.t.Fatal(err)
	}
	return resp.Diagnostics
}

func (s *seedHarness) plan(prior *tfprotov6.DynamicValue, config tftypes.Value) *tfprotov6.PlanResourceChangeResponse {
	if prior == nil {
		p := s.dv(s.styp, tftypes.NewValue(s.styp, nil))
		prior = &p
	}
	cfg := s.dv(s.styp, config)
	resp, err := s.srv.PlanResourceChange(context.Background(), &tfprotov6.PlanResourceChangeRequest{
		TypeName: "stowage_vm_seed", PriorState: prior, ProposedNewState: &cfg, Config: &cfg})
	if err != nil {
		s.t.Fatal(err)
	}
	return resp
}

func (s *seedHarness) create(config tftypes.Value) *tfprotov6.ApplyResourceChangeResponse {
	p := s.plan(nil, config)
	if d := errorsOf(p.Diagnostics); d != "" {
		s.t.Fatalf("plan: %s", d)
	}
	prior := s.dv(s.styp, tftypes.NewValue(s.styp, nil))
	cfg := s.dv(s.styp, config)
	resp, err := s.srv.ApplyResourceChange(context.Background(), &tfprotov6.ApplyResourceChangeRequest{
		TypeName: "stowage_vm_seed", PriorState: &prior, PlannedState: p.PlannedState, Config: &cfg})
	if err != nil {
		s.t.Fatal(err)
	}
	return resp
}

func (s *seedHarness) attrs(state *tfprotov6.DynamicValue) map[string]tftypes.Value {
	v, err := state.Unmarshal(s.styp)
	if err != nil {
		s.t.Fatal(err)
	}
	out := map[string]tftypes.Value{}
	if err := v.As(&out); err != nil {
		s.t.Fatal(err)
	}
	return out
}

func TestSeedCreate(t *testing.T) {
	t.Parallel()
	s := newSeedHarness(t, map[string]tftypes.Value{"username": str("pull"), "password": str(secretVal), "registry": str("mirror.example/notes")})
	a := s.create(s.config(map[string]tftypes.Value{
		"hostname": str("app"), "ssh_public_key": str("ssh-ed25519 AAAA me"), "inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b"}),
		"await_secrets": boolean(true), "disk_dir": str("/disks"),
	}))
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if got := s.fake.ops(); !slices.Equal(got, []string{"fetch", "describe", "install"}) {
		t.Errorf("ops %q", got)
	}
	for _, c := range s.fake.calls {
		if strings.Contains(strings.Join(c.argv, " "), secretVal) {
			t.Errorf("the pull password on a command line: %q", c.argv)
		}
	}
	seed := s.fake.callsOf("install")[0]
	for _, want := range []string{"vm", "seed", "--json", "--platform=truenas", "--hostname=app", "--registry=mirror.example/notes", "ADMIN_EMAIL=a@b", "--await-secrets", "--disk-dir=/disks"} {
		if !slices.Contains(seed.argv, want) {
			t.Errorf("vm seed's argv lacks %q: %q", want, seed.argv)
		}
	}
	if seed.argv[5] != "ssh-key" || !strings.Contains(string(seed.stdin), "ssh-ed25519 AAAA me") {
		t.Errorf("the SSH key is not a file: %q", seed.argv)
	}
	st := s.attrs(a.NewState)
	if asString(t, st["id"]) != "SHA256:abc" || asString(t, st["short_name"]) != "notes" || asString(t, st["version"]) != "1.2.0" ||
		asString(t, st["known_hosts_line"]) != "vm-seed-host-key ssh-ed25519 "+edKey || !strings.HasPrefix(asString(t, st["host_key_private"]), "-----BEGIN") {
		t.Errorf("state %v", st)
	}
	var disk map[string]tftypes.Value
	if err := st["disk"].As(&disk); err != nil || disk["truenas"].IsNull() {
		t.Errorf("disk %v %v", st["disk"], err)
	}
	var aws, file map[string]tftypes.Value
	_ = disk["aws"].As(&aws)
	_ = st["disk_file"].As(&file)
	if asString(t, aws["cloud_image"]) != "notes-0123456789ab" || asString(t, st["meta_data"]) != "instance-id: app\nlocal-hostname: app\n" ||
		asString(t, file["path"]) != "/disks/notes.qcow2" || asString(t, file["sha256"]) != "ab12" {
		t.Errorf("aws %v, meta_data %v, disk_file %v", aws, st["meta_data"], file)
	}
	var tr map[string]tftypes.Value
	_ = disk["truenas"].As(&tr)
	if !tr["cloud_image"].IsNull() {
		t.Errorf("a disk with no cloud image: %v", tr["cloud_image"])
	}
	// image_gib as the seed gives it; null from a seed that gives none (an older installer).
	gib := func(v tftypes.Value) string {
		var f *big.Float
		if err := v.As(&f); err != nil || f == nil {
			return "null"
		}
		return f.String()
	}
	if gib(aws["image_gib"]) != "23" || !file["image_gib"].IsNull() || !tr["image_gib"].IsNull() {
		t.Errorf("image_gib: aws %v, disk_file %v, truenas %v", aws["image_gib"], file["image_gib"], tr["image_gib"])
	}
	// Every argument replaces the seed: its key is generated once.
	p := s.plan(a.NewState, s.config(map[string]tftypes.Value{"hostname": str("app2"), "ssh_public_key": str("ssh-ed25519 AAAA me"), "inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b"})}))
	if len(p.RequiresReplace) == 0 {
		t.Error("a new hostname does not replace the seed")
	}
	// The schema marks the key's carriers sensitive.
	sch, _ := s.srv.GetProviderSchema(context.Background(), &tfprotov6.GetProviderSchemaRequest{})
	for _, at := range sch.ResourceSchemas["stowage_vm_seed"].Block.Attributes {
		if (at.Name == "user_data" || at.Name == "host_key_private") != at.Sensitive {
			t.Errorf("%s: sensitive %v", at.Name, at.Sensitive)
		}
	}
}

func TestSeedRefusals(t *testing.T) {
	t.Parallel()
	s := newSeedHarness(t, nil)
	if got := errorsOf(s.validate(s.config(map[string]tftypes.Value{"tls": str("byo")}))); got != "" {
		t.Errorf("byo: %s", got)
	}
	for _, d := range []string{".", "disks", "/disks/", "/a/../b"} {
		if got := errorsOf(s.validate(s.config(map[string]tftypes.Value{"disk_dir": str(d)}))); !strings.Contains(got, "disk_dir is not an absolute, clean path") {
			t.Errorf("disk_dir %q: %s", d, got)
		}
	}
	if got := errorsOf(s.validate(s.config(map[string]tftypes.Value{"tls": str("byo"), "await_secrets": boolean(true)}))); !strings.Contains(got, "await_secrets with tls byo") {
		t.Errorf("byo with await_secrets: %s", got)
	}
	s.fake.set("install", reply{exit: 3, stdout: `{"format":1,"refused":{"reason":"API_KEY: a seed carries no secret input and no TLS material; they go after the boot, over SSH"}}`,
		stderr: "error: API_KEY: a seed carries no secret input and no TLS material; they go after the boot, over SSH\n"})
	a := s.create(s.config(map[string]tftypes.Value{"inputs": strMap(map[string]string{"API_KEY": "x"})}))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "a seed carries no secret input") {
		t.Errorf("a refused seed: %s", got)
	}
	s2 := newSeedHarness(t, nil)
	s2.fake.set("describe", reply{stdout: describe1}) // docker alone
	a = s2.create(s2.config(nil))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "No Kairos shape") || slices.Contains(s2.fake.ops(), "install") {
		t.Errorf("no kairos shape: %s %q", got, s2.fake.ops())
	}
}

// Validation reads inputs by key: a value not known yet (a variable at validate) is no error.
func TestSeedValidateUnknownInput(t *testing.T) {
	t.Parallel()
	s := newSeedHarness(t, nil)
	cfg := s.config(map[string]tftypes.Value{"inputs": tftypes.NewValue(tftypes.Map{ElementType: tftypes.String},
		map[string]tftypes.Value{"ADMIN_EMAIL": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)})})
	if got := errorsOf(s.validate(cfg)); got != "" {
		t.Fatalf("%q", got)
	}
	bad := s.config(map[string]tftypes.Value{"inputs": tftypes.NewValue(tftypes.Map{ElementType: tftypes.String},
		map[string]tftypes.Value{"A=B": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)})})
	if got := errorsOf(s.validate(bad)); !strings.Contains(got, "not an input key") {
		t.Fatalf("a bad key: %q", got)
	}
}

// The seed's run logs the pull account in to the installer's registry alone: a provider registry
// on another host (a mirror) is read with the machine's own login, the account never sent there.
func TestSeedLoginIsTheInstallerRegistrys(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		registry, wantHost, wantUser string
	}{
		"no registry":            {"", "registry.example.com", "pull"},
		"the installer's host":   {"registry.example.com/mirror", "registry.example.com", "pull"},
		"a mirror on other host": {"mirror.lan:5000/site", "", ""},
	} {
		cfg := map[string]tftypes.Value{"username": str("pull"), "password": str(secretVal)}
		if c.registry != "" {
			cfg["registry"] = str(c.registry)
		}
		s := newSeedHarness(t, cfg)
		if d := errorsOf(s.create(s.config(nil)).Diagnostics); d != "" {
			t.Fatalf("%s: %s", name, d)
		}
		seed := s.fake.callsOf("install")[0]
		if seed.argv[6] != c.wantHost || seed.argv[7] != c.wantUser || (c.wantUser == "") == strings.Contains(string(seed.stdin), secretVal) {
			t.Errorf("%s: login %q %q", name, seed.argv[6], seed.argv[7])
		}
	}
}

// The seed reads a mirror with its own login (in the tar), the pull account never sent there.
func TestSeedMirrorLogin(t *testing.T) {
	t.Parallel()
	s := newSeedHarness(t, map[string]tftypes.Value{"username": str("pull"), "password": str("pull-" + secretVal),
		"registry": str("mirror.lan:5000/site"), "registry_username": str("site"), "registry_password": str("site-" + secretVal)})
	if d := errorsOf(s.create(s.config(nil)).Diagnostics); d != "" {
		t.Fatal(d)
	}
	seed := s.fake.callsOf("install")[0]
	files := untarAll(t, seed.stdin)
	if seed.argv[6] != "" || files["mirror-host"] != "mirror.lan:5000" || files["mirror-password"] != "site-"+secretVal || strings.Contains(string(seed.stdin), "pull-"+secretVal) {
		t.Fatalf("seed %q %q", seed.argv[6:8], files)
	}
}

// nics names each NIC by role, as the seed does: its MAC and network, null when the seed gives
// none; empty for a release declaring none; null, with a warning, from an installer naming none.
func TestSeedNICs(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		json, warn string
		want       map[string][3]string // role → mac, attach, primary ("" null)
		null       bool
	}{
		"two NICs": {json: `,"interfaces":[{"role":"edge","mac":"02:00:00:00:00:0b","attach":"br1"},{"role":"uplink","mac":"02:00:00:00:00:0a","primary":true}]`,
			want: map[string][3]string{"edge": {"02:00:00:00:00:0b", "br1", "false"}, "uplink": {"02:00:00:00:00:0a", "", "true"}}},
		"one NIC":          {json: `,"interfaces":[{"role":"uplink","primary":true}]`, want: map[string][3]string{"uplink": {"", "", "true"}}},
		"none declared":    {json: `,"interfaces":[]`, want: map[string][3]string{}},
		"an old installer": {warn: "The seed names no NIC", null: true},
	} {
		s := newSeedHarness(t, nil)
		s.fake.set("install", reply{stdout: strings.TrimSuffix(seedJSON, "}") + c.json + "}"})
		a := s.create(s.config(nil))
		if d := errorsOf(a.Diagnostics); d != "" {
			t.Fatalf("%s: %s", name, d)
		}
		if w := warningsOf(a.Diagnostics); (c.warn == "") != (w == "") || !strings.Contains(w, c.warn) {
			t.Errorf("%s: warnings %q", name, w)
		}
		nics := s.attrs(a.NewState)["nics"]
		if c.null {
			if !nics.IsNull() {
				t.Errorf("%s: %v", name, nics)
			}
			continue
		}
		var m map[string]tftypes.Value
		if err := nics.As(&m); err != nil || len(m) != len(c.want) {
			t.Fatalf("%s: %v %v", name, nics, err)
		}
		for role, w := range c.want {
			var o map[string]tftypes.Value
			_ = m[role].As(&o)
			var primary bool
			_ = o["primary"].As(&primary)
			for i, k := range []string{"mac", "attach"} {
				if (w[i] == "") != o[k].IsNull() || (w[i] != "" && asString(t, o[k]) != w[i]) {
					t.Errorf("%s: %s.%s %v", name, role, k, o[k])
				}
			}
			if fmt.Sprint(primary) != w[2] {
				t.Errorf("%s: %s.primary %v", name, role, primary)
			}
		}
	}
	s := newSeedHarness(t, nil)
	s.fake.set("install", reply{stdout: strings.TrimSuffix(seedJSON, "}") + `,"interfaces":[{"role":"a"},{"role":"a"}]}`})
	if d := errorsOf(s.create(s.config(nil)).Diagnostics); !strings.Contains(d, "a role named twice") {
		t.Errorf("a role twice: %q", d)
	}
}

// The seed keeps its installer for this machine (ctl_path, outside the run's directory), the size
// and firewall its release takes; a refresh writes ctl_path again when it is gone.
func TestSeedCtlPathSizeFirewall(t *testing.T) {
	t.Parallel()
	s := newSeedHarness(t, nil)
	full := strings.Replace(seedJSON, `"await_secrets":true}`, `"await_secrets":true,"await_given":["SMTP_PASSWORD"],"size":{"cpus":{"min":1,"recommended":2},"memory_mib":{"min":1024,"recommended":4096},"app_gib":{"min":4,"recommended":20}},`+
		`"firewall":{"ssh_sources":["0.0.0.0/0"],"open_ports":[{"protocol":"tcp","port":443,"sources":["0.0.0.0/0","::/0"]}]}}`, 1)
	s.fake.set("install", reply{stdout: full})
	a := s.create(s.config(nil))
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	at := s.attrs(a.NewState)
	ctl := asString(t, at["ctl_path"])
	if ctl != s.fake.programs+"/notes-stow" {
		t.Fatalf("ctl_path %q", ctl)
	}
	var size, cpus map[string]tftypes.Value
	_ = at["size"].As(&size)
	_ = size["cpus"].As(&cpus)
	var fw map[string]tftypes.Value
	_ = at["firewall"].As(&fw)
	var ports []tftypes.Value
	_ = fw["open_ports"].As(&ports)
	var given []tftypes.Value
	_ = at["await_given"].As(&given)
	if !cpus["recommended"].Equal(num(2)) || len(ports) != 1 || len(given) != 1 {
		t.Fatalf("size %v firewall %v await_given %v", size, fw, given)
	}
	// Gone from the cache: a read fetches it again (the fake answers at the same path).
	s.fake.reset()
	r, err := s.srv.ReadResource(context.Background(), &tfprotov6.ReadResourceRequest{TypeName: "stowage_vm_seed", CurrentState: a.NewState})
	if err != nil || errorsOf(r.Diagnostics) != "" || !slices.Equal(s.fake.ops(), []string{"fetch"}) || asString(t, s.attrs(r.NewState)["ctl_path"]) != ctl {
		t.Fatalf("read %v %s %q", err, diagText(r.Diagnostics), s.fake.ops())
	}
	writeTestFile(t, ctl, "exe")
	s.fake.reset()
	if _, err := s.srv.ReadResource(context.Background(), &tfprotov6.ReadResourceRequest{TypeName: "stowage_vm_seed", CurrentState: a.NewState}); err != nil || len(s.fake.calls) != 0 {
		t.Fatalf("a program there is fetched again: %q", s.fake.ops())
	}
	// A size that is no size is refused as the machine interface's breach.
	s.fake.set("install", reply{stdout: strings.Replace(full, `"cpus":{"min":1,"recommended":2}`, `"cpus":{"min":3,"recommended":2}`, 1)})
	if got := errorsOf(s.create(s.config(nil)).Diagnostics); !strings.Contains(got, "size.cpus") {
		t.Fatalf("a bad size: %q", got)
	}
}

// On metal-ipxe the seed passes base_url and network boot, and netboot gives what the machine reads
// at base_url: ca_name and ca_pem null without a CA, files null without disk_dir; null on another
// platform. A new base_url replaces the seed.
func TestSeedNetboot(t *testing.T) {
	t.Parallel()
	const nb = `,"netboot":{"base_url":"https://boot.example.org/notes","script_name":"app.ipxe","boot_script":"#!ipxe\nboot\n",` +
		`"config_url":"https://boot.example.org/notes/app-user-data.yaml","user_data_name":"app-user-data.yaml","kernel_name":"notes-1.2.0-1-kernel",` +
		`"initrd_name":"notes-1.2.0-1-initrd","rootfs_name":"notes-1.2.0-1.squashfs"%s}}`
	for name, c := range map[string]struct {
		extra       string
		ca, files   bool
		wantMissing bool
	}{
		"bare":             {},
		"a CA and files":   {extra: `,"ca_name":"app-ca.pem","ca_pem":"-----BEGIN CERTIFICATE-----\nx\n","files":{"notes-1.2.0-1-kernel":"/disks/notes-1.2.0-1-kernel"}`, ca: true, files: true},
		"another platform": {wantMissing: true},
	} {
		s := newSeedHarness(t, nil)
		cfg := map[string]tftypes.Value{"platform": str("metal-ipxe"), "device": str("/dev/sda"), "network": str("boot"), "base_url": str("https://boot.example.org/notes/")}
		if c.wantMissing {
			cfg = nil
		} else {
			s.fake.set("install", reply{stdout: strings.TrimSuffix(seedJSON, "}") + fmt.Sprintf(nb, c.extra)})
		}
		if d := errorsOf(s.validate(s.config(cfg))); d != "" {
			t.Fatalf("%s: validate: %s", name, d)
		}
		a := s.create(s.config(cfg))
		if d := errorsOf(a.Diagnostics); d != "" {
			t.Fatalf("%s: %s", name, d)
		}
		at := s.attrs(a.NewState)
		if c.wantMissing {
			if !at["netboot"].IsNull() || slices.ContainsFunc(s.fake.callsOf("install")[0].argv, func(a string) bool { return strings.HasPrefix(a, "--base-url") }) {
				t.Errorf("%s: netboot %v", name, at["netboot"])
			}
			continue
		}
		argv := s.fake.callsOf("install")[0].argv
		for _, want := range []string{"--platform=metal-ipxe", "--device=/dev/sda", "--network=boot", "--base-url=https://boot.example.org/notes/"} {
			if !slices.Contains(argv, want) {
				t.Errorf("%s: vm seed's argv lacks %q: %q", name, want, argv)
			}
		}
		var n map[string]tftypes.Value
		if err := at["netboot"].As(&n); err != nil || n == nil {
			t.Fatalf("%s: netboot %v %v", name, at["netboot"], err)
		}
		for k, want := range map[string]string{"base_url": "https://boot.example.org/notes", "script_name": "app.ipxe", "boot_script": "#!ipxe\nboot\n",
			"config_url": "https://boot.example.org/notes/app-user-data.yaml", "user_data_name": "app-user-data.yaml", "kernel_name": "notes-1.2.0-1-kernel",
			"initrd_name": "notes-1.2.0-1-initrd", "rootfs_name": "notes-1.2.0-1.squashfs"} {
			if asString(t, n[k]) != want {
				t.Errorf("%s: netboot.%s %v", name, k, n[k])
			}
		}
		if n["ca_name"].IsNull() == c.ca || n["ca_pem"].IsNull() == c.ca || n["files"].IsNull() == c.files {
			t.Errorf("%s: ca_name %v ca_pem %v files %v", name, n["ca_name"], n["ca_pem"], n["files"])
		}
		if c.files {
			var files map[string]tftypes.Value
			_ = n["files"].As(&files)
			if asString(t, files["notes-1.2.0-1-kernel"]) != "/disks/notes-1.2.0-1-kernel" {
				t.Errorf("%s: files %v", name, files)
			}
		}
		cfg["base_url"] = str("https://boot.example.org/other")
		if p := s.plan(a.NewState, s.config(cfg)); len(p.RequiresReplace) == 0 {
			t.Errorf("%s: a new base_url does not replace the seed", name)
		}
	}
	s := newSeedHarness(t, nil)
	s.fake.set("install", reply{stdout: strings.TrimSuffix(seedJSON, "}") + strings.Replace(fmt.Sprintf(nb, ""), "https://boot", "http://boot", 1)})
	if d := errorsOf(s.create(s.config(nil)).Diagnostics); !strings.Contains(d, "netboot.base_url") {
		t.Errorf("an http base_url: %q", d)
	}
	if d := errorsOf(s.validate(s.config(map[string]tftypes.Value{"network": str("pxe")}))); !strings.Contains(d, "network") {
		t.Errorf("network pxe: %q", d)
	}
}
