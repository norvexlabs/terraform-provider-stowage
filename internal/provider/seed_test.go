package provider

import (
	"context"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/norvexlabs/terraform-provider-stowage/internal/fetch"
)

const seedJSON = `{"format":2,"platform":"truenas","user_data":"#cloud-config\nssh_keys: …\n","host_keys":[{"type":"ecdsa-sha2-nistp384","public_key":"ecdsa-sha2-nistp384 ` + seedKey + `","known_hosts_line":"vm-seed-host-key ecdsa-sha2-nistp384 ` + seedKey + `",
"fingerprint":"SHA256:abc"}],"host_key_private":"-----BEGIN OPENSSH PRIVATE KEY-----\nx\n","disk":{"truenas":{"format":"qcow2","image":"registry.example.com/notes/notes-disk@` + digest + `","os_gib":23,"disk_gib":43},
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
		asString(t, st["known_hosts_line"]) != seedLine || !strings.HasPrefix(asString(t, st["host_key_private"]), "-----BEGIN") {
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
	// A restore of a byo install: the awaited export brings the certificate (Stowage 0.59.0 or later).
	if got := errorsOf(s.validate(s.config(map[string]tftypes.Value{"tls": str("byo"), "await_secrets": boolean(true)}))); got != "" {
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

// A byo install made again: tls byo and await_secrets reach `vm seed` together, and an older
// installer's refusal of them is the apply's error.
func TestSeedByoAwaitingItsSecrets(t *testing.T) {
	t.Parallel()
	s := newSeedHarness(t, nil)
	cfg := map[string]tftypes.Value{"tls": str("byo"), "await_secrets": boolean(true)}
	if d := errorsOf(s.create(s.config(cfg)).Diagnostics); d != "" {
		t.Fatal(d)
	}
	argv := s.fake.callsOf("install")[0].argv
	if !slices.Contains(argv, "--await-secrets") || !slices.Contains(argv, "--tls=byo") {
		t.Errorf("seed argv %q", argv)
	}
	s.fake.set("install", reply{exit: 3, stdout: `{"format":1,"refused":{"reason":"--await-secrets and --tls byo: the first install waits for one of them over SSH"}}`,
		stderr: "error: --await-secrets and --tls byo: the first install waits for one of them over SSH\n"})
	if got := errorsOf(s.create(s.config(cfg)).Diagnostics); !strings.Contains(got, "--await-secrets and --tls byo") {
		t.Errorf("an older installer's refusal: %s", got)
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
		want       map[string][4]string // role → mac, attach, primary, bridge ("" null)
		null       bool
	}{
		"two NICs": {json: `,"interfaces":[{"role":"edge","mac":"02:00:00:00:00:0b","attach":"br1"},{"role":"uplink","mac":"02:00:00:00:00:0a","primary":true}]`,
			want: map[string][4]string{"edge": {"02:00:00:00:00:0b", "br1", "false"}, "uplink": {"02:00:00:00:00:0a", "", "true"}}},
		"a LAN's port": {json: `,"interfaces":[{"role":"port1","mac":"02:00:00:00:00:0b","attach":"br1","bridge":"lan"},{"role":"port2","mac":"02:00:00:00:00:0c","bridge":"lan"},{"role":"uplink","mac":"02:00:00:00:00:0a","primary":true}]`,
			want: map[string][4]string{"port1": {"02:00:00:00:00:0b", "br1", "false", "lan"}, "port2": {"02:00:00:00:00:0c", "", "false", "lan"}, "uplink": {"02:00:00:00:00:0a", "", "true"}}},
		"one NIC":          {json: `,"interfaces":[{"role":"uplink","primary":true}]`, want: map[string][4]string{"uplink": {"", "", "true"}}},
		"none declared":    {json: `,"interfaces":[]`, want: map[string][4]string{}},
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
			for i, k := range map[int]string{0: "mac", 1: "attach", 3: "bridge"} {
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

// stowage_version is the seed's, when it gives one (Stowage 0.57.0 or later); null from a seed
// that gives none.
func TestSeedStowageVersion(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ json, want string }{
		"given":      {strings.Replace(seedJSON, `"await_secrets":true}`, `"await_secrets":true,"stowage_version":"0.57.0"}`, 1), "0.57.0"},
		"an old one": {seedJSON, ""},
	} {
		s := newSeedHarness(t, nil)
		if c.want != "" && c.json == seedJSON {
			t.Fatalf("%s: the mutation does nothing", name)
		}
		s.fake.set("install", reply{stdout: c.json})
		a := s.create(s.config(nil))
		if d := errorsOf(a.Diagnostics); d != "" {
			t.Fatalf("%s: %s", name, d)
		}
		v := s.attrs(a.NewState)["stowage_version"]
		if c.want == "" && !v.IsNull() || c.want != "" && (v.IsNull() || asString(t, v) != c.want) {
			t.Errorf("%s: stowage_version %v", name, v)
		}
	}
}

// capabilities are the seed's list, [] included; null from a seed that gives none (before Stowage
// 0.58.0), which tells nothing.
func TestSeedCapabilities(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		json string
		want []string
	}{
		"given": {strings.Replace(seedJSON, `"await_secrets":true}`, `"await_secrets":true,"capabilities":["ssh-allow"]}`, 1), []string{"ssh-allow"}},
		"none":  {strings.Replace(seedJSON, `"await_secrets":true}`, `"await_secrets":true,"capabilities":[]}`, 1), []string{}},
		"old":   {seedJSON, nil},
	} {
		s := newSeedHarness(t, nil)
		if c.want != nil && c.json == seedJSON {
			t.Fatalf("%s: the mutation does nothing", name)
		}
		s.fake.set("install", reply{stdout: c.json})
		a := s.create(s.config(nil))
		if d := errorsOf(a.Diagnostics); d != "" {
			t.Fatalf("%s: %s", name, d)
		}
		v := s.attrs(a.NewState)["capabilities"]
		if c.want == nil {
			if !v.IsNull() {
				t.Errorf("%s: capabilities %v, want null", name, v)
			}
			continue
		}
		var got []tftypes.Value
		if err := v.As(&got); err != nil || len(got) != len(c.want) {
			t.Fatalf("%s: capabilities %v %v", name, v, err)
		}
		for i, g := range got {
			if asString(t, g) != c.want[i] {
				t.Errorf("%s: capabilities %v", name, got)
			}
		}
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

// otherMachine is the provider on another machine than the seed's harness: its cache in cache, the
// installer read from the registry by get, its image's signature checked by verify (nativeSource).
func (s *seedHarness) otherMachine(cache string, config map[string]tftypes.Value,
	get func(context.Context, string, fetch.Options) (*fetch.Installer, error), verify func(context.Context, string, fetch.Options) error) tfprotov6.ProviderServer {
	s.t.Helper()
	srv, err := providerserver.NewProtocol6WithError(newIn("test", s.fake.factory, time.Millisecond, s.t.TempDir(), cache, nativeSource{get: get, verify: verify}, hypervisors{})())()
	if err != nil {
		s.t.Fatal(err)
	}
	cfg := s.dv(s.ptyp, fill(s.ptyp, config))
	resp, err := srv.ConfigureProvider(context.Background(), &tfprotov6.ConfigureProviderRequest{Config: &cfg})
	if err != nil || len(resp.Diagnostics) > 0 {
		s.t.Fatalf("configure: %v %s", err, diagText(resp.Diagnostics))
	}
	return srv
}

// ctlOn reads, plans (without a refresh: prior is the state as recorded) and applies stowage_vm_seed
// on srv.
type ctlOn struct {
	s   *seedHarness
	srv tfprotov6.ProviderServer
}

func (c ctlOn) read(state *tfprotov6.DynamicValue) *tfprotov6.ReadResourceResponse {
	r, err := c.srv.ReadResource(context.Background(), &tfprotov6.ReadResourceRequest{TypeName: "stowage_vm_seed", CurrentState: state})
	if err != nil {
		c.s.t.Fatal(err)
	}
	return r
}

func (c ctlOn) plan(prior *tfprotov6.DynamicValue, config tftypes.Value, proposed *tfprotov6.DynamicValue) *tfprotov6.PlanResourceChangeResponse {
	cfg := c.s.dv(c.s.styp, config)
	p, err := c.srv.PlanResourceChange(context.Background(), &tfprotov6.PlanResourceChangeRequest{
		TypeName: "stowage_vm_seed", PriorState: prior, ProposedNewState: proposed, Config: &cfg})
	if err != nil {
		c.s.t.Fatal(err)
	}
	return p
}

func (c ctlOn) apply(prior, planned *tfprotov6.DynamicValue, config tftypes.Value) *tfprotov6.ApplyResourceChangeResponse {
	cfg := c.s.dv(c.s.styp, config)
	a, err := c.srv.ApplyResourceChange(context.Background(), &tfprotov6.ApplyResourceChangeRequest{
		TypeName: "stowage_vm_seed", PriorState: prior, PlannedState: planned, Config: &cfg})
	if err != nil {
		c.s.t.Fatal(err)
	}
	return a
}

// ctl_path names the program of the machine that plans: a state recorded on another machine (its
// cache elsewhere, its program there or not) is rewritten to this machine's cache, the program
// fetched into it and checked against the trust, by a refresh and by a plan without one
// (-refresh=false), whose in-place update records it; on the machine whose program state names,
// nothing is read and nothing changes; a replacement fetches nothing; a fetch that fails keeps the
// path recorded, said.
func TestSeedCtlPathOnTheMachineThatPlans(t *testing.T) {
	t.Parallel()
	key := publicKeyPEM(t)
	s := newSeedHarness(t, map[string]tftypes.Value{"public_keys": strList(key)})
	s.fake.keys = map[string]map[string][]byte{image: {"release.pub": []byte(key)}}
	config := s.config(nil)
	a := s.create(config)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	first := asString(t, s.attrs(a.NewState)["ctl_path"])
	// The first machine's program is there, as on a file system both machines see.
	writeTestFile(t, first, "exe")

	var gets, verifies int
	var getErr error
	get := func(_ context.Context, ref string, o fetch.Options) (*fetch.Installer, error) {
		gets++
		if getErr != nil {
			return nil, getErr
		}
		f, err := os.CreateTemp(o.Dir, ".x-*")
		if err != nil {
			return nil, err
		}
		_, _ = f.Write(withPayload("exe", [2]string{"keys/release.pub", key}))
		_ = f.Close()
		return &fetch.Installer{Short: "notes", Path: f.Name(), Image: "registry.example.com/notes/notes-installer@sha256:" + strings.Repeat("e", 64), Keys: map[string][]byte{"release.pub": []byte(key)}}, nil
	}
	verify := func(context.Context, string, fetch.Options) error { verifies++; return nil }
	cache := t.TempDir()
	b := ctlOn{s, s.otherMachine(cache, map[string]tftypes.Value{"public_keys": strList(key)}, get, verify)}
	second := filepath.Join(cache, strings.TrimPrefix(digest, "sha256:"), strings.ReplaceAll(Platform, "/", "-"), "notes-stow")
	there := func(what string, state *tfprotov6.DynamicValue) {
		t.Helper()
		if got := asString(t, s.attrs(state)["ctl_path"]); got != second {
			t.Fatalf("%s: ctl_path %q, not the second machine's %q", what, got, second)
		}
		if b, err := os.ReadFile(second); err != nil || !strings.HasPrefix(string(b), "exe") {
			t.Fatalf("%s: the program is not there: %v", what, err)
		}
	}

	// A refresh on the second machine: fetched into its cache, under the trust.
	r := b.read(a.NewState)
	if d := errorsOf(r.Diagnostics) + warningsOf(r.Diagnostics); d != "" || gets != 1 {
		t.Fatalf("read: %s, %d reads", d, gets)
	}
	there("refresh", r.NewState)
	// Then, on the machine it names: nothing read, nothing changed, by a refresh or a plan.
	r2 := b.read(r.NewState)
	p := b.plan(r.NewState, config, r.NewState)
	if gets != 1 || verifies != 0 || errorsOf(r2.Diagnostics)+warningsOf(r2.Diagnostics) != "" || !s.same(r2.NewState, r.NewState) || errorsOf(p.Diagnostics) != "" {
		t.Fatalf("this machine's own: %d reads, %d checks, %s %s", gets, verifies, diagText(r2.Diagnostics), diagText(p.Diagnostics))
	}
	if !s.same(p.PlannedState, r.NewState) {
		t.Fatalf("this machine's own plans a change: %v", s.attrs(p.PlannedState)["ctl_path"])
	}

	// Without a refresh: the plan names this machine's program (kept: checked again against the
	// trust, not read), and its apply records it.
	p = b.plan(a.NewState, config, a.NewState)
	if d := errorsOf(p.Diagnostics); d != "" || gets != 1 || verifies != 1 {
		t.Fatalf("plan: %s, %d reads, %d checks", d, gets, verifies)
	}
	there("plan", p.PlannedState)
	if err := os.Remove(second); err != nil { // gone between the plan and its apply: fetched again
		t.Fatal(err)
	}
	ap := b.apply(a.NewState, p.PlannedState, config)
	if d := errorsOf(ap.Diagnostics) + warningsOf(ap.Diagnostics); d != "" || gets != 2 {
		t.Fatalf("apply: %s, %d reads", d, gets)
	}
	there("apply", ap.NewState)
	// That plan applied on a third machine: its path recorded as planned, a warning naming this
	// machine's.
	third := t.TempDir()
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	ap = ctlOn{s, s.otherMachine(third, map[string]tftypes.Value{"public_keys": strList(key)}, get, verify)}.apply(a.NewState, p.PlannedState, config)
	if w := warningsOf(ap.Diagnostics); !strings.Contains(w, "this machine's cache keeps it at \""+third+"/") || errorsOf(ap.Diagnostics) != "" ||
		asString(t, s.attrs(ap.NewState)["ctl_path"]) != second {
		t.Fatalf("another machine's plan: %s", diagText(ap.Diagnostics))
	}

	// A replacement plans a new seed: nothing read here.
	gets, verifies = 0, 0
	replaced := s.config(map[string]tftypes.Value{"hostname": str("app2")})
	proposed := s.dv(s.styp, replaced)
	p = b.plan(a.NewState, replaced, &proposed)
	if len(p.RequiresReplace) == 0 || gets != 0 || verifies != 0 {
		t.Fatalf("a replacement: %v, %d reads, %d checks", p.RequiresReplace, gets, verifies)
	}

	// A fetch that fails keeps the recorded path, said.
	cache2 := t.TempDir()
	getErr = fmt.Errorf("dial tcp: registry.example.com: no route to host")
	c := ctlOn{s, s.otherMachine(cache2, map[string]tftypes.Value{"public_keys": strList(key)}, get, verify)}
	r = c.read(a.NewState)
	// first is there (a file system both see): the warning does not say it is gone.
	if w := warningsOf(r.Diagnostics); !strings.Contains(w, "no route to host") || !strings.Contains(w, "ctl_path is not this machine's kept installer: ") ||
		!strings.Contains(w, "is not the one this machine's cache keeps for it") ||
		errorsOf(r.Diagnostics) != "" || asString(t, s.attrs(r.NewState)["ctl_path"]) != first {
		t.Fatalf("a failed fetch: %s, ctl_path %v", diagText(r.Diagnostics), s.attrs(r.NewState)["ctl_path"])
	}
	p = c.plan(a.NewState, config, a.NewState)
	if w := warningsOf(p.Diagnostics); !strings.Contains(w, "no route to host") || !s.same(p.PlannedState, a.NewState) {
		t.Fatalf("a failed fetch's plan: %s", diagText(p.Diagnostics))
	}
	// This machine's own path, its program failing its checksum, not fetched again: said so.
	writeTestFile(t, second, "tampered")
	r = b.read(ap.NewState)
	if w := warningsOf(r.Diagnostics); !strings.Contains(w, "fails its check in this machine's cache") || asString(t, s.attrs(r.NewState)["ctl_path"]) != second {
		t.Fatalf("a tampered program: %s", diagText(r.Diagnostics))
	}
}

// same is whether two stowage_vm_seed values are equal.
func (s *seedHarness) same(a, b *tfprotov6.DynamicValue) bool {
	va, err := a.Unmarshal(s.styp)
	if err != nil {
		s.t.Fatal(err)
	}
	vb, err := b.Unmarshal(s.styp)
	if err != nil {
		s.t.Fatal(err)
	}
	return va.Equal(vb)
}

// A machine without a cache keeps the ctl_path state names when its program is there, or none,
// and says it when it is gone; a machine with one fills a ctl_path a machine without one left null.
func TestSeedCtlPathWithoutACache(t *testing.T) {
	t.Parallel()
	s := newSeedHarness(t, nil)
	config := s.config(nil)
	a := s.create(config)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	gets := 0
	get := func(_ context.Context, ref string, o fetch.Options) (*fetch.Installer, error) {
		gets++
		f, err := os.CreateTemp(o.Dir, ".x-*")
		if err != nil {
			return nil, err
		}
		_, _ = f.Write(withPayload("exe"))
		_ = f.Close()
		return &fetch.Installer{Short: "notes", Path: f.Name(), Image: "registry.example.com/notes/notes-installer@sha256:" + strings.Repeat("e", 64)}, nil
	}
	none := ctlOn{s, s.otherMachine("", nil, get, nil)}
	r := none.read(a.NewState)
	if w := warningsOf(r.Diagnostics); !strings.Contains(w, "this machine has no cache directory") || !strings.Contains(w, ") is not on this machine") || gets != 0 || !s.same(r.NewState, a.NewState) {
		t.Fatalf("gone, no cache: %s, %d reads", diagText(r.Diagnostics), gets)
	}
	writeTestFile(t, asString(t, s.attrs(a.NewState)["ctl_path"]), "exe")
	r = none.read(a.NewState)
	if d := diagText(r.Diagnostics); d != "" || gets != 0 || !s.same(r.NewState, a.NewState) {
		t.Fatalf("there, no cache: %s, %d reads", d, gets)
	}
	// A state with no ctl_path (made on a machine without a cache).
	v, err := a.NewState.Unmarshal(s.styp)
	if err != nil {
		t.Fatal(err)
	}
	var at map[string]tftypes.Value
	_ = v.As(&at)
	at["ctl_path"] = tftypes.NewValue(tftypes.String, nil)
	nullCtl := s.dv(s.styp, tftypes.NewValue(s.styp, at))
	r = none.read(&nullCtl)
	if d := diagText(r.Diagnostics); d != "" || gets != 0 || !s.same(r.NewState, &nullCtl) {
		t.Fatalf("null, no cache: %s, %d reads", d, gets)
	}
	cache := t.TempDir()
	r = ctlOn{s, s.otherMachine(cache, nil, get, nil)}.read(&nullCtl)
	if got := s.attrs(r.NewState)["ctl_path"]; diagText(r.Diagnostics) != "" || gets != 1 || !strings.HasPrefix(asString(t, got), cache+"/") {
		t.Fatalf("null, a cache: %s, %d reads, ctl_path %v", diagText(r.Diagnostics), gets, got)
	}
}

// stack_ipv6 reaches vm seed only from an installer naming the capability stack-ipv6: another is
// refused before the seed runs, naming the Stowage release that brings it; null gives no flag.
func TestSeedStackIPv6(t *testing.T) {
	t.Parallel()
	kairos := strings.Replace(describe1, `"shapes":["docker"]`, `"shapes":["docker","kairos"]`, 1)
	base := map[string]tftypes.Value{"hostname": str("app"), "ssh_public_key": str("ssh-ed25519 AAAA me")}
	with := func(k string, v tftypes.Value) map[string]tftypes.Value {
		m := maps.Clone(base)
		m[k] = v
		return m
	}

	s := newSeedHarness(t, nil)
	a := s.create(s.config(with("stack_ipv6", boolean(true))))
	if d := errorsOf(a.Diagnostics); !strings.Contains(d, "does not name the capability stack-ipv6: stack_ipv6 needs a release built by Stowage 0.67.0 or later") {
		t.Fatalf("an installer without the capability: %s", d)
	}
	if got := s.fake.ops(); slices.Contains(got, "install") {
		t.Errorf("vm seed ran: %q", got)
	}

	s = newSeedHarness(t, nil)
	s.fake.set("describe", reply{stdout: strings.Replace(kairos, `"shapes":`, `"capabilities":["ssh-allow","stack-ipv6"],"shapes":`, 1)})
	if d := errorsOf(s.create(s.config(with("stack_ipv6", boolean(false)))).Diagnostics); d != "" {
		t.Fatal(d)
	}
	if argv := s.fake.callsOf("install")[0].argv; !slices.Contains(argv, "--stack-ipv6=false") {
		t.Errorf("vm seed's argv lacks --stack-ipv6=false: %q", argv)
	}

	s = newSeedHarness(t, nil)
	if d := errorsOf(s.create(s.config(base)).Diagnostics); d != "" {
		t.Fatal(d)
	}
	if argv := strings.Join(s.fake.callsOf("install")[0].argv, " "); strings.Contains(argv, "stack-ipv6") {
		t.Errorf("a null stack_ipv6 gave a flag: %s", argv)
	}
}

// A seed an earlier provider made says no bridge: null, and no change is planned.
func TestSeedNICsOnAnEarlierState(t *testing.T) {
	t.Parallel()
	s := newSeedHarness(t, nil)
	s.fake.set("install", reply{stdout: strings.TrimSuffix(seedJSON, "}") + `,"interfaces":[{"role":"uplink","primary":true}]}`})
	config := s.config(nil)
	a := s.create(config)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	old := s.upgraded("stowage_vm_seed", s.styp, a.NewState, func(m map[string]any) {
		delete(m["nics"].(map[string]any)["uplink"].(map[string]any), "bridge")
	})
	if !s.same(old, a.NewState) {
		t.Fatalf("an earlier state reads %v", s.attrs(old)["nics"])
	}
	cfg := s.dv(s.styp, config)
	p, err := s.srv.PlanResourceChange(context.Background(), &tfprotov6.PlanResourceChangeRequest{TypeName: "stowage_vm_seed", PriorState: old, ProposedNewState: old, Config: &cfg})
	if err != nil || errorsOf(p.Diagnostics) != "" || len(p.RequiresReplace) != 0 || !s.same(p.PlannedState, old) {
		t.Fatalf("an earlier state plans a change: %v %s %v", err, errorsOf(p.Diagnostics), p.RequiresReplace)
	}
}
