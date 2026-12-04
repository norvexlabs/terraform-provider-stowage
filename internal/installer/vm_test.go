package installer

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

const edKey = "AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"

// vmRecorder is a Runner answering every run with one reply, recording the last call.
type vmRecorder struct {
	argv   []string
	stdin  []byte
	stdout string
	stderr string
	exit   int
}

func (r *vmRecorder) Run(_ context.Context, argv []string, stdin []byte) ([]byte, []byte, int, error) {
	r.argv, r.stdin = argv, stdin
	return []byte(r.stdout), []byte(r.stderr), r.exit, nil
}

const vmStatus = `{"format":1,"name":"notes","os":{"version":"1.1.0","revision":1},"installed":{"version":"1.1.0","revision":1},
"previous":{"version":"1.0.0","revision":1},"inputs":["ADMIN_EMAIL"],"channel":"stable","boot":"active","on_trial":false,
"failed_boot":{"release":{"version":"1.2.0","revision":1},"at":"2026-11-10T10:00:00Z","reason":"api not ready","dir":"/x"},
"reboot_pending":false,"boot_id":"b1","job":"idle","events":3,"disk":{"total":1}}`

func TestParseVMStatus(t *testing.T) {
	t.Parallel()
	st, err := ParseVMStatus([]byte(vmStatus))
	if err != nil {
		t.Fatal(err)
	}
	if st.Installed.Version != "1.1.0" || st.Previous.Version != "1.0.0" || st.BootID != "b1" || st.Boot != "active" ||
		st.FailedBoot == nil || st.FailedBoot.Reason != "api not ready" || st.OS.Version != "1.1.0" || st.Inputs == nil || (*st.Inputs)[0] != "ADMIN_EMAIL" {
		t.Errorf("parsed %+v", st)
	}
	for name, c := range map[string]struct{ in, want string }{
		"no format":          {`{"name":"notes"}`, "no format"},
		"no name":            {`{"format":1}`, "no name"},
		"trailing data":      {`{"format":1,"name":"n"} {}`, "data after"},
		"failed boot no v":   {`{"format":1,"name":"n","failed_boot":{"release":{}}}`, "failed_boot.release has no version"},
		"os without version": {`{"format":1,"name":"n","os":{}}`, "os has no version"},
		"on_trial a string":  {`{"format":1,"name":"n","on_trial":"yes"}`, "cannot unmarshal"},
	} {
		if _, err := ParseVMStatus([]byte(c.in)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestVMVerbs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := &vmRecorder{stdout: vmStatus}
	v := VM{Runner: r, Short: "notes"}
	if _, err := v.Status(ctx); err != nil || !slices.Equal(r.argv, []string{"notes-stow", "status", "--json"}) {
		t.Errorf("status: %v %q", err, r.argv)
	}
	r.stdout = `{"format":1,"result":"done","release":{"version":"1.1.0","revision":1}}`
	if _, err := v.Upgrade(ctx, "1.2.0", Change{}); err != nil || !slices.Equal(r.argv, []string{"sudo", "-n", "notes-stow", "upgrade", "--version", "1.2.0", "--yes", "--json"}) {
		t.Errorf("upgrade: %v %q", err, r.argv)
	}
	// The inputs and secret inputs the release adds, in an answers file on standard input, never
	// on the command line; the dry run gives them the same way.
	added := Change{Inputs: map[string]string{"SMTP_HOST": "mail"}, SecretInputs: map[string]string{"SMTP_PASSWORD": "s3cret"}, Domains: map[string]string{"web": "x"}}
	for name, run := range map[string]func() (*Result, error){
		"upgrade": func() (*Result, error) { return v.Upgrade(ctx, "1.2.0", added) },
		"dry run": func() (*Result, error) { return v.DryRunUpgrade(ctx, "1.2.0", added) },
	} {
		_, err := run()
		answers := untar(t, r.stdin)["answers"]
		if err != nil || !slices.Contains(r.argv, "answers") || slices.Contains(r.argv, "--domains") || slices.Contains(r.argv, "--set") ||
			strings.Contains(strings.Join(r.argv, " "), "s3cret") || !strings.Contains(answers, "s3cret") || !strings.Contains(answers, `SMTP_HOST: "mail"`) {
			t.Errorf("%s with inputs: %v %q", name, err, r.argv)
		}
	}
	// updates --json says whether the upgrade takes them; an answer without it, no; a refusal keeps
	// its reason; another failure, or an answer it cannot read, is an error.
	for name, c := range map[string]struct {
		stdout string
		exit   int
		takes  bool
		err    string
	}{
		"takes":      {`{"channel":"beta","takes_inputs":true}`, 0, true, ""},
		"not said":   {`{"channel":"beta"}`, 0, false, ""},
		"refused":    {`{"format":1,"result":"nothing","refused":{"reason":"no such version","fix":"name another"}}`, 3, false, "no such version"},
		"failed":     {"", 1, false, "updates failed (exit 1)"},
		"unreadable": {"not json", 0, false, "updates failed"},
	} {
		r.stdout, r.stderr, r.exit = c.stdout, "", c.exit
		takes, err := v.TakesInputs(ctx, "1.2.0")
		if takes != c.takes || (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) || !slices.Equal(r.argv, []string{"notes-stow", "updates", "--version", "1.2.0", "--json"}) {
			t.Errorf("updates %s: %v %v %q", name, takes, err, r.argv)
		}
	}
	// An installer whose upgrade takes no input (an OS built before Stowage 0.43.0).
	r.stdout, r.stderr, r.exit = "", "Error: unknown flag: --answers\n", 1
	for name, run := range map[string]func() (*Result, error){
		"upgrade": func() (*Result, error) { return v.Upgrade(ctx, "1.2.0", added) },
		"dry run": func() (*Result, error) { return v.DryRunUpgrade(ctx, "1.2.0", added) },
	} {
		if _, err := run(); !errors.Is(err, ErrNoUpgradeInputs) {
			t.Errorf("%s on an older installer: %v", name, err)
		}
	}
	// A run log naming a flag that begins with one of them is no refusal of it.
	r.stdout, r.stderr, r.exit = `{"format":1,"result":"nothing"}`, "a hook: unknown flag: --answers-file\n", 1
	if _, err := v.Upgrade(ctx, "1.2.0", added); errors.Is(err, ErrNoUpgradeInputs) {
		t.Errorf("--answers-file taken for --answers: %v", err)
	}
	r.stdout, r.stderr, r.exit = `{"format":1,"result":"done","release":{"version":"1.1.0","revision":1}}`, "", 0
	if _, err := v.Rollback(ctx); err != nil || !slices.Equal(r.argv, []string{"sudo", "-n", "notes-stow", "rollback", "--yes", "--json"}) {
		t.Errorf("rollback: %v %q", err, r.argv)
	}
	for _, bad := range []string{"", "-x", "1 2"} {
		if _, err := v.Upgrade(ctx, bad, Change{}); err == nil {
			t.Errorf("upgrade --version %q is taken", bad)
		}
	}
	// ssh's own failure with no result: the reboot may have cut it.
	r.stdout, r.stderr, r.exit = "", "Connection closed by remote host", 255
	if _, err := v.Upgrade(ctx, "1.2.0", Change{}); !errors.Is(err, ErrCut) {
		t.Errorf("a cut upgrade: %v", err)
	}
	// A refusal stays one.
	r.stdout, r.exit = `{"format":1,"result":"nothing","refused":{"reason":"older","fix":"none"}}`, 3
	var refused *RefusedError
	if _, err := v.Upgrade(ctx, "0.9.0", Change{}); !errors.As(err, &refused) {
		t.Errorf("a refused upgrade: %v", err)
	}
	if _, err := (VM{Runner: r, Short: "../x"}).Status(ctx); err == nil || !strings.Contains(err.Error(), "short_name") {
		t.Errorf("a bad short name: %v", err)
	}
	r.stdout, r.exit = "ssh-ed25519 "+edKey+" root@vm\n", 0
	if k, err := v.HostKey(ctx); err != nil || k != "ssh-ed25519 "+edKey {
		t.Errorf("host key: %q %v", k, err)
	}
	r.stdout = "ssh-rsa AAAA\n"
	if _, err := v.HostKey(ctx); err == nil {
		t.Error("an rsa key is taken for the ed25519 one")
	}
}

// TestVMInstallKeepsSecretsOffTheCommandLine: the secret inputs, the given material and the
// export reach the VM on standard input alone.
func TestVMInstallKeepsSecretsOffTheCommandLine(t *testing.T) {
	t.Parallel()
	r := &vmRecorder{stdout: `{"format":1,"result":"done","release":{"version":"1.1.0","revision":1}}`}
	v := VM{Runner: r, Short: "notes"}
	_, err := v.Install(context.Background(), VMInstall{
		Change: Change{Inputs: map[string]string{"ADMIN_EMAIL": "a@b"}, SecretInputs: map[string]string{"API_KEY": "s3cr3t"}, TLS: "internal"},
		Given:  "project: notes\ninputs: {X: given-s3cr3t}\n", Secrets: "export-s3cr3t",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(r.argv, " "), "s3cr3t") {
		t.Fatalf("a secret on the command line: %q", r.argv)
	}
	if r.argv[2] != RunScript || r.argv[4] != "." || r.argv[5] != "answers given secrets" ||
		!slices.Equal(r.argv[6:], []string{"sudo", "-n", "notes-stow", "install", "--no-input", "--json", "--set", "ADMIN_EMAIL=a@b", "--tls", "internal"}) {
		t.Errorf("argv %q", r.argv)
	}
	files := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(r.stdin))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		files[h.Name] = string(b)
	}
	if files["answers"] != "API_KEY: \"s3cr3t\"\n" || !strings.Contains(files["given"], "given-s3cr3t") || files["secrets"] != "export-s3cr3t" {
		t.Errorf("files %q", files)
	}
}

func TestParseSeed(t *testing.T) {
	t.Parallel()
	good := `{"format":1,"platform":"truenas","user_data":"#cloud-config\n","known_hosts_line":"vm-seed-host-key ssh-ed25519 ` + edKey + `",
"fingerprint":"SHA256:x","host_key_private":"-----BEGIN OPENSSH PRIVATE KEY-----\n","disk":{"truenas":{"format":"qcow2","image":"r/notes-disk@sha256:1","os_gib":23,"disk_gib":43},"aws":{"format":"raw","image":"r/notes-disk@sha256:2","os_gib":23,"disk_gib":43,"cloud_image":"notes-0123456789ab"}},
"waiting":["B","A"],"meta_data":"instance-id: app\n","app_gib":20,"disk_file":{"path":"/d/notes.qcow2","format":"qcow2","sha256":"ab","disk_gib":43},"await_secrets":true}`
	s, err := ParseSeed([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if s.Disk["truenas"].Format != "qcow2" || s.Disk["truenas"].DiskGiB != 43 || s.Disk["aws"].CloudImage != "notes-0123456789ab" || !slices.Equal(s.Waiting, []string{"A", "B"}) ||
		s.MetaData != "instance-id: app\n" || s.AppGiB != 20 || s.DiskFile == nil || s.DiskFile.Path != "/d/notes.qcow2" || !s.AwaitSecrets || s.AwaitTLS {
		t.Errorf("parsed %+v", s)
	}
	for name, c := range map[string]struct{ old, new, want string }{
		"no user data":         {`"user_data":"#cloud-config\n"`, `"user_data":""`, "no user_data"},
		"no private key":       {`"host_key_private":"-----BEGIN OPENSSH PRIVATE KEY-----\n"`, `"host_key_private":""`, "no host_key_private"},
		"a marker line":        {`"known_hosts_line":"vm-seed-host-key`, `"known_hosts_line":"@revoked vm-seed-host-key`, "marker"},
		"disk no image":        {`"image":"r/notes-disk@sha256:1"`, `"image":""`, "no format or image"},
		"a relative disk file": {`"path":"/d/notes.qcow2"`, `"path":"d/notes.qcow2"`, "disk_file has no absolute path"},
		"format 2":             {`"format":1`, `"format":2`, "newer"},
	} {
		in := strings.Replace(good, c.old, c.new, 1)
		if in == good {
			t.Fatalf("%s: the mutation does nothing", name)
		}
		if _, err := ParseSeed([]byte(in)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if s.Netboot != nil {
		t.Errorf("netboot from a seed without one: %+v", s.Netboot)
	}
	// stowage_version: read when given (Stowage 0.57.0 or later), "" from an older seed, refused
	// as another type.
	if s.StowageVersion != "" {
		t.Errorf("stowage_version from a seed without one: %q", s.StowageVersion)
	}
	with := strings.Replace(good, `"await_secrets":true}`, `"await_secrets":true,"stowage_version":"0.57.0"}`, 1)
	if v, err := ParseSeed([]byte(with)); err != nil || v.StowageVersion != "0.57.0" {
		t.Errorf("stowage_version: %+v %v", v, err)
	}
	if _, err := ParseSeed([]byte(strings.Replace(with, `"0.57.0"`, `57`, 1))); err == nil || !strings.Contains(err.Error(), "stowage_version") {
		t.Errorf("a stowage_version of another type: %v", err)
	}
}

// A netbooted machine's seed: its netboot block, each of its refusals.
func TestParseSeedNetboot(t *testing.T) {
	t.Parallel()
	good := `{"format":1,"platform":"metal-ipxe","user_data":"#cloud-config\n","known_hosts_line":"vm-seed-host-key ssh-ed25519 ` + edKey + `",
"fingerprint":"SHA256:x","host_key_private":"-----BEGIN OPENSSH PRIVATE KEY-----\n","disk":{"metal-ipxe":{"format":"netboot","image":"r/notes-disk@sha256:1","os_gib":23,"disk_gib":43}},
"app_gib":20,"netboot":{"base_url":"https://boot.example.org/notes","script_name":"notes-1.ipxe","boot_script":"#!ipxe\nboot\n",
"config_url":"https://boot.example.org/notes/notes-1-user-data.yaml","user_data_name":"notes-1-user-data.yaml","kernel_name":"notes-1.0.0-1-kernel",
"initrd_name":"notes-1.0.0-1-initrd","rootfs_name":"notes-1.0.0-1.squashfs","ca_name":"notes-1-ca.pem","ca_pem":"-----BEGIN CERTIFICATE-----\n",
"files":{"notes-1.0.0-1-kernel":"/d/notes-1.0.0-1-kernel","notes-1.0.0-1-initrd":"/d/notes-1.0.0-1-initrd","notes-1.0.0-1.squashfs":"/d/notes-1.0.0-1.squashfs"}}}`
	s, err := ParseSeed([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if n := s.Netboot; n == nil || n.BaseURL != "https://boot.example.org/notes" || n.ScriptName != "notes-1.ipxe" || n.BootScript != "#!ipxe\nboot\n" ||
		n.ConfigURL != "https://boot.example.org/notes/notes-1-user-data.yaml" || n.UserDataName != "notes-1-user-data.yaml" || n.KernelName != "notes-1.0.0-1-kernel" ||
		n.InitrdName != "notes-1.0.0-1-initrd" || n.RootfsName != "notes-1.0.0-1.squashfs" || n.CAName != "notes-1-ca.pem" || n.CAPEM == "" ||
		len(n.Files) != 3 || n.Files["notes-1.0.0-1.squashfs"] != "/d/notes-1.0.0-1.squashfs" || s.DiskFile != nil {
		t.Errorf("netboot %+v, disk_file %+v", s.Netboot, s.DiskFile)
	}
	for name, c := range map[string]struct{ old, new, want string }{
		"an http base url":    {`"base_url":"https://`, `"base_url":"http://`, "netboot.base_url"},
		"no base url":         {`"base_url":"https://boot.example.org/notes"`, `"base_url":""`, "netboot.base_url"},
		"no script name":      {`"script_name":"notes-1.ipxe"`, `"script_name":""`, "netboot has no script_name"},
		"no boot script":      {`"boot_script":"#!ipxe\nboot\n"`, `"boot_script":""`, "netboot has no boot_script"},
		"no config url":       {`"config_url":"https://boot.example.org/notes/notes-1-user-data.yaml"`, `"config_url":""`, "netboot has no config_url"},
		"no user data name":   {`"user_data_name":"notes-1-user-data.yaml"`, `"user_data_name":""`, "netboot has no user_data_name"},
		"no kernel name":      {`"kernel_name":"notes-1.0.0-1-kernel"`, `"kernel_name":""`, "netboot has no kernel_name"},
		"no initrd name":      {`"initrd_name":"notes-1.0.0-1-initrd"`, `"initrd_name":""`, "netboot has no initrd_name"},
		"no rootfs name":      {`"rootfs_name":"notes-1.0.0-1.squashfs"`, `"rootfs_name":""`, "netboot has no rootfs_name"},
		"a CA without PEM":    {`"ca_pem":"-----BEGIN CERTIFICATE-----\n"`, `"ca_pem":""`, "ca_name and ca_pem go together"},
		"a PEM without name":  {`"ca_name":"notes-1-ca.pem"`, `"ca_name":""`, "ca_name and ca_pem go together"},
		"a relative file":     {`:"/d/notes-1.0.0-1-initrd"`, `:"d/notes-1.0.0-1-initrd"`, "netboot.files"},
		"a file with no name": {`"notes-1.0.0-1-initrd":"/d/`, `"":"/d/`, "netboot.files"},
		"netboot not object":  {`"netboot":{`, `"netboot":["x"],"x":{`, "netboot"},
	} {
		in := strings.Replace(good, c.old, c.new, 1)
		if in == good {
			t.Fatalf("%s: the mutation does nothing", name)
		}
		if _, err := ParseSeed([]byte(in)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// No CA and no files (no registry CA, no --disk-dir): taken.
	bare := strings.NewReplacer(`,"ca_name":"notes-1-ca.pem","ca_pem":"-----BEGIN CERTIFICATE-----\n"`, "", `,
"files":{"notes-1.0.0-1-kernel":"/d/notes-1.0.0-1-kernel","notes-1.0.0-1-initrd":"/d/notes-1.0.0-1-initrd","notes-1.0.0-1.squashfs":"/d/notes-1.0.0-1.squashfs"}`, "").Replace(good)
	if s, err := ParseSeed([]byte(bare)); err != nil || s.Netboot.CAName != "" || s.Netboot.Files != nil {
		t.Errorf("a netboot without CA or files: %v %+v", err, s)
	}
}

func TestSeedArgs(t *testing.T) {
	t.Parallel()
	a := SeedArgs{Platform: "truenas", Hostname: "app", Channel: "beta", IPv6: true, HTTPSPort: 8443,
		SSHAllow: []string{"192.0.2.0/24"}, Hosts: map[string]string{"db": "192.0.2.5"}, Interfaces: map[string]string{"edge": "static,address=192.0.2.10/24"},
		Domains: map[string]string{"app": "app.example"}, Inputs: map[string]string{"ADMIN_EMAIL": "a@b"},
		SSHPublicKey: "ssh-ed25519 AAAA me", Registry: "mirror.example/notes", RegistryCA: "PEM", AwaitSecrets: true, DiskDir: "/disks",
		Device: "/dev/sda", BaseURL: "https://boot.example.org/notes", Network: "boot"}
	args, files, err := a.argv()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"vm", "seed", "--json", "--platform=truenas", "--hostname=app", "--channel=beta", "--network=boot", "--device=/dev/sda", "--base-url=https://boot.example.org/notes", "--registry=mirror.example/notes", "--disk-dir=/disks", "--ipv6", "--await-secrets",
		"--https-port=8443", "--ssh-allow=192.0.2.0/24", "--add-host=db=192.0.2.5", "--interface=edge=static,address=192.0.2.10/24",
		"--domains=app=app.example", "--set", "ADMIN_EMAIL=a@b"}
	if !slices.Equal(args, want) {
		t.Errorf("args\n%q\nwant\n%q", args, want)
	}
	if files["ssh-key"] != "ssh-ed25519 AAAA me\n" || files["registry-ca"] != "PEM" || len(files) != 2 {
		t.Errorf("files %q", files)
	}
	for name, bad := range map[string]SeedArgs{
		"a comma in ssh_allow": {SSHAllow: []string{"a,b"}},
		"a newline":            {Hostname: "a\nb"},
		"a base url's newline": {BaseURL: "https://boot.example.org/\nx"},
		"a bad input key":      {Inputs: map[string]string{"A=B": "x"}},
		"a host with =":        {Hosts: map[string]string{"a=b": "x"}},
	} {
		if _, _, err := bad.argv(); err == nil {
			t.Errorf("%s is taken", name)
		}
	}
}

func TestSeedRun(t *testing.T) {
	t.Parallel()
	r := &vmRecorder{exit: 3, stdout: `{"format":1,"refused":{"reason":"--platform aws: the raw disk is not in r","fix":"give --platform truenas"}}`,
		stderr: "fetching…\nerror: --platform aws: the raw disk is not in r (offers truenas)\n"}
	d := Docker{Runner: r, WorkDir: "/w", Name: "notes"}
	_, err := d.Seed(context.Background(), SeedArgs{Platform: "aws"}, nil)
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Reason != "--platform aws: the raw disk is not in r" || refused.Fix != "give --platform truenas" {
		t.Errorf("a refused seed: %v", err)
	}
	r.stdout = ""
	if _, err := d.Seed(context.Background(), SeedArgs{Platform: "aws"}, nil); errors.As(err, &refused) || err == nil {
		t.Errorf("exit 3 without its object is taken for a refusal: %v", err)
	}
	if r.argv[2] != RunLoginScript || !slices.Equal(r.argv[4:11], []string{"/w", "", "", "", "sh", "./notes.sh", "vm"}) {
		t.Errorf("argv %q", r.argv)
	}
	// With a login: its host and user, the password in the tar, never an argument.
	r.exit, r.stdout = 0, ""
	_, _ = d.Seed(context.Background(), SeedArgs{Platform: "aws"}, &Login{Host: "mirror.lan", Username: "puller", Password: "pw-s3cr3t"})
	if r.argv[6] != "mirror.lan" || r.argv[7] != "puller" || strings.Contains(strings.Join(r.argv, " "), "pw-s3cr3t") || !bytes.Contains(r.stdin, []byte("pw-s3cr3t")) {
		t.Errorf("a login: %q", r.argv)
	}
	r.exit, r.stdout = 3, `{"format":1,"refused":{"reason":"x"}}`
	r.exit, r.stderr = 1, "boom"
	var failed *FailedError
	if _, err := d.Seed(context.Background(), SeedArgs{Platform: "aws"}, nil); !errors.As(err, &failed) {
		t.Errorf("a failed seed: %v", err)
	}
}

func TestHasCtl(t *testing.T) {
	t.Parallel()
	r := &vmRecorder{}
	v := VM{Runner: r, Short: "notes"}
	if has, err := v.HasCtl(context.Background()); err != nil || !has || r.argv[2] != CtlScript || r.argv[4] != "notes-stow" {
		t.Errorf("found: %v %v %q", has, err, r.argv)
	}
	r.exit = 1
	if has, err := v.HasCtl(context.Background()); err != nil || has {
		t.Errorf("not found: %v %v", has, err)
	}
	r.exit = 255
	if _, err := v.HasCtl(context.Background()); err == nil {
		t.Error("ssh failing is taken for an answer")
	}
	// Describe blames an old installer for its exit 1 alone.
	r.exit, r.stderr = 127, "sh: jq: not found"
	if _, err := v.Describe(context.Background()); err == nil || strings.Contains(err.Error(), "made by Stowage before") {
		t.Errorf("exit 127: %v", err)
	}
	r.exit, r.stderr = 1, `unknown command "describe"`
	if _, err := v.Describe(context.Background()); err == nil || !strings.Contains(err.Error(), "made by Stowage before") {
		t.Errorf("exit 1: %v", err)
	}
}

// RetireHostKey runs the VM's own verb as root and takes its key; a refusal is one, and a line of
// another key type, or exit 3 without its object, is an error.
func TestRetireHostKey(t *testing.T) {
	t.Parallel()
	r := &vmRecorder{stdout: `{"format":1,"public_key":"ssh-ed25519 ` + edKey + `","known_hosts_line":"notes ssh-ed25519 ` + edKey + `","retired":true,"fingerprint":"SHA256:x"}`}
	v := VM{Runner: r, Short: "notes"}
	key, err := v.RetireHostKey(context.Background())
	if err != nil || key != "ssh-ed25519 "+edKey || !slices.Equal(r.argv, []string{"sudo", "-n", "notes-stow", "host-key", "--json"}) {
		t.Fatalf("%q %v %q", key, err, r.argv)
	}
	r.exit, r.stdout = 3, `{"format":1,"refused":{"reason":"this is Kairos's recovery system or a live boot","fix":"run it again once the VM rebooted"}}`
	var refused *RefusedError
	if _, err := v.RetireHostKey(context.Background()); !errors.As(err, &refused) || !strings.Contains(refused.Reason, "recovery") {
		t.Fatalf("refused: %v", err)
	}
	// The reload not taken: the key, with the reason, exit 1.
	r.exit, r.stdout, r.stderr = 1, `{"format":1,"public_key":"ssh-ed25519 `+edKey+`","retired":false,"reason":"sshd did not reload: it may serve the one-time key until it does"}`,
		"error: sshd did not reload; run `sudo systemctl reload ssh`, or reboot the VM"
	var nr *NotRetiredError
	if key, err := v.RetireHostKey(context.Background()); key != "ssh-ed25519 "+edKey || !errors.As(err, &nr) || !strings.Contains(err.Error(), "sudo systemctl reload ssh") || !strings.Contains(err.Error(), "may serve the one-time key") {
		t.Fatalf("not retired: %q %v", key, err)
	}
	// No reason: a default one.
	r.stdout = `{"format":1,"public_key":"ssh-ed25519 ` + edKey + `","retired":false}`
	if _, err := v.RetireHostKey(context.Background()); !errors.As(err, &nr) || nr.Reason != "sshd did not reload" {
		t.Fatalf("no reason: %v", err)
	}
	// A host name a line cannot hold: no line, the key all the same.
	r.exit, r.stderr, r.stdout = 0, "", `{"format":1,"public_key":"ssh-ed25519 `+edKey+`","retired":true,"note":"no known_hosts line: the VM's host name cannot sit in one"}`
	if key, err := v.RetireHostKey(context.Background()); err != nil || key != "ssh-ed25519 "+edKey {
		t.Fatalf("no line: %q %v", key, err)
	}
	for name, c := range map[string]vmRecorder{
		"exit 3 without its object": {exit: 3},
		"a failure":                 {exit: 1, stderr: "the mark on /oem not written"},
		"an rsa key":                {stdout: `{"format":1,"public_key":"ssh-rsa ` + edKey + `","retired":true}`},
		"no format":                 {stdout: `{"public_key":"ssh-ed25519 ` + edKey + `","retired":true}`},
		"exit 0, not retired":       {stdout: `{"format":1,"public_key":"ssh-ed25519 ` + edKey + `","retired":false}`},
		"exit 1, retired":           {exit: 1, stdout: `{"format":1,"public_key":"ssh-ed25519 ` + edKey + `","retired":true}`},
		"exit 1, no retired":        {exit: 1, stdout: `{"format":1,"public_key":"ssh-ed25519 ` + edKey + `"}`},
		"exit 1, not JSON":          {exit: 1, stdout: "sshd: oops"},
		"a host in public_key":      {stdout: `{"format":1,"public_key":"notes ssh-ed25519 ` + edKey + `","retired":true}`},
		"an empty public_key":       {stdout: `{"format":1,"public_key":"","retired":true}`},
		"data after":                {stdout: `{"format":1,"public_key":"ssh-ed25519 ` + edKey + `","known_hosts_line":"notes ssh-ed25519 ` + edKey + `","retired":true} x`},
	} {
		c := c
		var failed *FailedError
		_, err := (VM{Runner: &c, Short: "notes"}).RetireHostKey(context.Background())
		if err == nil || errors.As(err, &refused) || errors.As(err, &nr) || (name != "no format" && !errors.As(err, &failed)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An uninstall the kept installer refuses as absent (no install there) is nothing to do; another
// refusal stays one.
func TestUninstallAbsent(t *testing.T) {
	t.Parallel()
	r := &vmRecorder{exit: 3, stdout: `{"format":1,"result":"nothing","refused":{"reason":"/srv/notes holds no install","absent":true}}`}
	d := Docker{Runner: r, WorkDir: "/srv", Name: "notes", Short: "notes"}
	if res, err := d.Uninstall(context.Background(), false); err != nil || res.Result != "nothing" {
		t.Fatalf("absent: %+v %v", res, err)
	}
	r.stdout = `{"format":1,"result":"nothing","refused":{"reason":"another run holds the lock"}}`
	var refused *RefusedError
	if _, err := d.Uninstall(context.Background(), false); !errors.As(err, &refused) {
		t.Fatalf("another refusal: %v", err)
	}
}

// A 0.34.0 installer on Kubernetes or the VM is refused naming the hand upgrade that moves the
// release on.
func TestDescribePre035Hints(t *testing.T) {
	t.Parallel()
	old := `{"format":1,"name":"notes","short_name":"notes","release":{"version":"1"}}`
	if _, err := (VM{Runner: &vmRecorder{stdout: old}, Short: "notes"}).Describe(context.Background()); !errors.Is(err, ErrPreRoutes) || !strings.Contains(err.Error(), "sudo notes-stow upgrade --version V") {
		t.Errorf("vm: %v", err)
	}
	if _, err := (K8s{Runner: &vmRecorder{stdout: old}, Name: "notes"}).Describe(context.Background()); !errors.Is(err, ErrPreRoutes) || !strings.Contains(err.Error(), "its own `k8s upgrade --version V`") {
		t.Errorf("k8s: %v", err)
	}
}

// An installer whose host-key verb is unknown (older than the provider reads) is named so.
func TestRetireHostKeyUnknownVerb(t *testing.T) {
	t.Parallel()
	r := &vmRecorder{exit: 1, stderr: `Error: unknown command "host-key" for "notes-stow"`}
	if _, err := (VM{Runner: r, Short: "notes"}).RetireHostKey(context.Background()); err == nil || !strings.Contains(err.Error(), "has no host-key verb") {
		t.Fatalf("%v", err)
	}
}

// An exit-1 object whose stderr happens to say "unknown command" is still read as the object.
func TestRetireHostKeyObjectFirst(t *testing.T) {
	t.Parallel()
	r := &vmRecorder{exit: 1, stdout: `{"format":1,"public_key":"ssh-ed25519 ` + edKey + `","retired":false}`, stderr: "systemctl: unknown command reload"}
	var nr *NotRetiredError
	if key, err := (VM{Runner: r, Short: "notes"}).RetireHostKey(context.Background()); key == "" || !errors.As(err, &nr) {
		t.Fatalf("%q %v", key, err)
	}
}

// TestVMRunsLogged: the status and the reboot verbs are logged at debug with their command and
// standard output; a verb's standard error, its run's free-text log, is not — its size alone.
func TestVMRunsLogged(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	ctx := tflogtest.RootLogger(context.Background(), &buf)
	r := &vmRecorder{stdout: vmStatus, stderr: "daemon note"}
	v := VM{Runner: r, Short: "notes"}
	if _, err := v.Status(ctx); err != nil {
		t.Fatal(err)
	}
	r.stdout, r.stderr = `{"format":1,"result":"done","release":{"version":"1.1.0","revision":1}}`, "provision printed s3cr3t-value"
	if _, err := v.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, want := range []string{"notes-stow status --json", `\"boot_id\":\"b1\"`, "daemon note", "sudo -n notes-stow rollback --yes --json", `\"result\":\"done\"`, `"stderr_bytes":30`} {
		if !strings.Contains(got, want) {
			t.Errorf("the log lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, "s3cr3t-value") {
		t.Errorf("a verb's standard error is logged:\n%s", got)
	}
}

// TestVMEvents: the journal's entries after N, one JSON object per line; a line that is not an
// entry and a failed run are errors.
func TestVMEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := &vmRecorder{stdout: `{"seq":4,"at":"t","kind":"boot.started","boot_id":"b2","slot":"passive"}
{"seq":5,"at":"t","kind":"boot.judged","boot_id":"b2","release":{"version":"1.0.0","revision":1},"on_trial":false,"verdict":"healthy"}
`}
	v := VM{Runner: r, Short: "notes"}
	evs, err := v.Events(ctx, 3)
	if err != nil || !slices.Equal(r.argv, []string{"notes-stow", "events", "--after", "3", "--json"}) {
		t.Fatalf("events: %v %q", err, r.argv)
	}
	if len(evs) != 2 || evs[1].Kind != EvBootJudged || evs[1].Verdict != VerdictHealthy || evs[1].BootID != "b2" || evs[1].Release.Version != "1.0.0" || evs[1].Seq != 5 {
		t.Errorf("parsed %+v", evs)
	}
	r.stdout = ""
	if evs, err := v.Events(ctx, 5); err != nil || len(evs) != 0 {
		t.Errorf("no entry: %v %v", evs, err)
	}
	for name, out := range map[string]string{"not JSON": "seq 5\n", "no kind": `{"seq":5}` + "\n", "no seq": `{"kind":"boot.judged"}` + "\n"} {
		r.stdout = out
		if _, err := v.Events(ctx, 0); err == nil {
			t.Errorf("%s is taken", name)
		}
	}
	r.stdout, r.stderr, r.exit = "", "the host daemon does not answer", 1
	if _, err := v.Events(ctx, 0); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Errorf("a failed run: %v", err)
	}
}
