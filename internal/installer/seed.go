package installer

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/norvexlabs/terraform-provider-stowage/internal/target"
)

// Seed is `vm seed --json`: a new VM's first-boot material.
type Seed struct {
	Format   *int   `json:"format"`
	Platform string `json:"platform"`
	// UserData is the cloud-config for Platform: no secret input, but the one-time host key's
	// private key.
	UserData string `json:"user_data"`
	// HostKeys is the one-time host key, as typed entries; KnownHostsLine and Fingerprint are the
	// entry ParseSeed picks (HostKeyTypes'), its known_hosts line and SHA256.
	HostKeys       []HostKeyEntry `json:"host_keys"`
	KnownHostsLine string         `json:"-"`
	Fingerprint    string         `json:"-"`
	HostKeyPrivate string         `json:"host_key_private"`
	// Disk is, per platform the registry holds a disk for, the disk that platform boots.
	Disk map[string]SeedDisk `json:"disk"`
	// Waiting are the required secret inputs nothing gives, which the first install waits for.
	Waiting []string `json:"waiting"`
	// MetaData is the NoCloud meta-data beside UserData (instance-id, local-hostname).
	MetaData string `json:"meta_data"`
	// AppGiB is the app's space the release recommends, which each disk's DiskGiB adds.
	AppGiB int64 `json:"app_gib"`
	// DiskFile is the platform's disk written as a file (--disk-dir); nil otherwise, and on a
	// netbooted machine, whose files Netboot names.
	DiskFile *SeedDiskFile `json:"disk_file"`
	// Netboot is what a netbooted machine (metal-ipxe) reads at its base URL; nil on another
	// platform, and from an installer made before Stowage 0.53.0.
	Netboot *SeedNetboot `json:"netboot"`
	// AwaitSecrets and AwaitTLS: the first install waits for a secrets export (--await-secrets),
	// or for a byo certificate (--tls byo), given over SSH.
	AwaitSecrets bool `json:"await_secrets"`
	AwaitTLS     bool `json:"await_tls"`
	// Interfaces are the NICs the VM is made with, sorted by role (Stowage 0.38.0 or later; nil
	// from an earlier installer, which names none).
	Interfaces *[]SeedInterface `json:"interfaces"`
	// AwaitGiven are the secret inputs the answers file holds, which the first install waits for
	// over SSH (never a value).
	AwaitGiven []string `json:"await_given"`
	// RegistryLogin is the host the VM's own login is for (--registry-login-file), never the
	// login.
	RegistryLogin string `json:"registry_login"`
	// Size is the VM's size the release takes (Stowage 0.40.0 or later; nil before).
	Size *SeedSize `json:"size"`
	// Firewall is what a platform's firewall in front of the VM lets through (Stowage 0.40.0 or
	// later; nil before).
	Firewall *SeedFirewall `json:"firewall"`
	// StowageVersion is the Stowage release that built the OS the VM runs once installed (the
	// release manifest's stowage_version), opaque: Stowage 0.57.0 or later; "" before.
	StowageVersion string `json:"stowage_version"`
	// Capabilities are what that Stowage offers, sorted names a program tests rather than ordering
	// versions: Stowage 0.58.0 or later; nil before, which tells nothing.
	Capabilities []string `json:"capabilities"`
}

// SeedSize is the VM's size the release takes: its CPUs, its memory in MiB and the app's space in
// GiB, each at least Min, by default Recommended.
type SeedSize struct {
	CPUs      SeedBound `json:"cpus"`
	MemoryMiB SeedBound `json:"memory_mib"`
	AppGiB    SeedBound `json:"app_gib"`
}

// SeedBound is a size's least and its default.
type SeedBound struct {
	Min         int64 `json:"min"`
	Recommended int64 `json:"recommended"`
}

// SeedFirewall is what the VM's own firewall opens: SSH from SSHSources, and each of OpenPorts.
type SeedFirewall struct {
	SSHSources []string   `json:"ssh_sources"`
	OpenPorts  []SeedPort `json:"open_ports"`
}

// SeedPort is a port the VM opens besides SSH, from its sources.
type SeedPort struct {
	Protocol string   `json:"protocol"`
	Port     int64    `json:"port"`
	Sources  []string `json:"sources"`
}

// SeedInterface is a NIC a seed's VM is made with: its role, the MAC its cloud-config names it by
// ("" for a VM of one NIC, named from the NIC it has, and on a cloud), the network it attaches to
// ("" the primary's), whether it is the primary, and the LAN (the release's bridge role) it is a port
// of ("" none, and from an installer made before Stowage 0.74.0).
type SeedInterface struct {
	Role    string `json:"role"`
	MAC     string `json:"mac"`
	Attach  string `json:"attach"`
	Primary bool   `json:"primary"`
	Bridge  string `json:"bridge"`
}

// SeedDisk is a disk image: its format, its reference by digest, what Kairos takes of a VM's
// disk of it (OSGiB), the image's own size, the least disk a VM of it is made with (ImageGiB; 0
// from an installer that does not give it) and the VM's disk size to create (DiskGiB), and on a
// cloud the release
// publishes to, the name its image is registered under there.
type SeedDisk struct {
	Format     string `json:"format"`
	Image      string `json:"image"`
	OSGiB      int64  `json:"os_gib"`
	ImageGiB   int64  `json:"image_gib"`
	DiskGiB    int64  `json:"disk_gib"`
	CloudImage string `json:"cloud_image"`
}

// SeedDiskFile is a disk written as a file: its absolute path, format, the SHA-256 of its bytes
// the image's own size (0 from an installer that does not give it) and the VM's disk size to create.
type SeedDiskFile struct {
	Path     string `json:"path"`
	Format   string `json:"format"`
	SHA256   string `json:"sha256"`
	ImageGiB int64  `json:"image_gib"`
	DiskGiB  int64  `json:"disk_gib"`
}

// SeedNetboot is what a netbooted machine reads at BaseURL, each file under its name there: the
// boot script its iPXE chains (BootScript, as ScriptName), the cloud-config (the seed's user_data,
// as UserDataName, at ConfigURL), the release's kernel, initrd and root filesystem (Files, by name,
// with --disk-dir), and with a registry CA, the CA the boot script gives the installer (CAPEM, as
// CAName).
type SeedNetboot struct {
	BaseURL      string            `json:"base_url"`
	ScriptName   string            `json:"script_name"`
	BootScript   string            `json:"boot_script"`
	ConfigURL    string            `json:"config_url"`
	UserDataName string            `json:"user_data_name"`
	KernelName   string            `json:"kernel_name"`
	InitrdName   string            `json:"initrd_name"`
	RootfsName   string            `json:"rootfs_name"`
	CAName       string            `json:"ca_name"`
	CAPEM        string            `json:"ca_pem"`
	Files        map[string]string `json:"files"`
}

// check refuses a netboot block a root could not serve: a base URL that is not https, a name or
// the boot script missing, a CA's name without its PEM (or the reverse), a file not by an absolute
// path.
func (n *SeedNetboot) check() error {
	if !strings.HasPrefix(n.BaseURL, "https://") {
		return fmt.Errorf("netboot.base_url %q is not an https URL", n.BaseURL)
	}
	for k, v := range map[string]string{"script_name": n.ScriptName, "boot_script": n.BootScript, "config_url": n.ConfigURL, "user_data_name": n.UserDataName,
		"kernel_name": n.KernelName, "initrd_name": n.InitrdName, "rootfs_name": n.RootfsName} {
		if v == "" {
			return fmt.Errorf("netboot has no %s", k)
		}
	}
	if (n.CAName == "") != (n.CAPEM == "") {
		return fmt.Errorf("netboot: ca_name and ca_pem go together")
	}
	for _, k := range slices.Sorted(maps.Keys(n.Files)) {
		if k == "" || !strings.HasPrefix(n.Files[k], "/") {
			return fmt.Errorf("netboot.files: %q is not a name by an absolute path (%q)", k, n.Files[k])
		}
	}
	return nil
}

// ParseSeed reads `vm seed --json`.
func ParseSeed(b []byte) (*Seed, error) {
	const doc = "vm seed --json"
	var s Seed
	if err := decodeOne(doc, b, &s); err != nil {
		return nil, err
	}
	if err := checkHostKeysFormat(doc, s.Format); err != nil {
		return nil, err
	}
	k, err := pickHostKey(doc, s.HostKeys)
	if err != nil {
		return nil, err
	}
	s.KnownHostsLine, s.Fingerprint = k.KnownHostsLine, k.Fingerprint
	switch {
	case s.Platform == "":
		return nil, fmt.Errorf("%s: no platform", doc)
	case s.UserData == "":
		return nil, fmt.Errorf("%s: no user_data", doc)
	case s.HostKeyPrivate == "":
		return nil, fmt.Errorf("%s: no host_key_private", doc)
	case s.Fingerprint == "":
		return nil, fmt.Errorf("%s: no fingerprint", doc)
	}
	if hk, err := target.ParseKnownHostsLine(s.KnownHostsLine); err != nil {
		return nil, fmt.Errorf("%s: %w", doc, err)
	} else if hk.Type+" "+hk.Key != k.PublicKey {
		return nil, fmt.Errorf("%s: host_keys: known_hosts_line %q is not public_key %q's line", doc, s.KnownHostsLine, k.PublicKey)
	}
	for p, d := range s.Disk {
		if d.Format == "" || d.Image == "" {
			return nil, fmt.Errorf("%s: disk %s has no format or image", doc, p)
		}
	}
	if f := s.DiskFile; f != nil && (!strings.HasPrefix(f.Path, "/") || f.Format == "" || f.SHA256 == "") {
		return nil, fmt.Errorf("%s: disk_file has no absolute path, format or sha256", doc)
	}
	if n := s.Netboot; n != nil {
		if err := n.check(); err != nil {
			return nil, fmt.Errorf("%s: %w", doc, err)
		}
	}
	if s.Interfaces != nil {
		roles := map[string]bool{}
		for _, i := range *s.Interfaces {
			if i.Role == "" || roles[i.Role] {
				return nil, fmt.Errorf("%s: interfaces: a NIC with no role, or a role named twice (%q)", doc, i.Role)
			}
			roles[i.Role] = true
		}
	}
	if z := s.Size; z != nil {
		for n, b := range map[string]SeedBound{"cpus": z.CPUs, "memory_mib": z.MemoryMiB, "app_gib": z.AppGiB} {
			if b.Min < 1 || b.Recommended < b.Min {
				return nil, fmt.Errorf("%s: size.%s: min %d and recommended %d are not a size", doc, n, b.Min, b.Recommended)
			}
		}
	}
	if f := s.Firewall; f != nil {
		for _, p := range f.OpenPorts {
			if (p.Protocol != "tcp" && p.Protocol != "udp") || p.Port < 1 || p.Port > 65535 {
				return nil, fmt.Errorf("%s: firewall.open_ports: %s/%d is not a port", doc, p.Protocol, p.Port)
			}
		}
	}
	s.Waiting = sortedUnique(s.Waiting)
	s.AwaitGiven = sortedUnique(s.AwaitGiven)
	return &s, nil
}

// CapStackIPv6 is the capability of an installer whose `vm seed` takes --stack-ipv6; the
// provider passes stack_ipv6 to no other. StackIPv6MinStowage is the Stowage release that brings
// it, named in the refusal alone.
const (
	CapStackIPv6        = "stack-ipv6"
	StackIPv6MinStowage = "0.67.0"
)

// SeedArgs are `vm seed`'s flags. Strings left empty and zero ports are not given.
type SeedArgs struct {
	Platform, Hostname, User, Channel             string
	Network, Address, Gateway, Address6, Gateway6 string
	TuneProfile, Timezone, Device, TLS            string
	// BaseURL is where a netbooted machine reads its files (--base-url).
	BaseURL string
	IPv6    bool
	// StackIPv6 is the stack's IPv6 apart from the link's (--stack-ipv6=<v>); nil follows IPv6.
	StackIPv6                          *bool
	HTTPPort, HTTPSPort                int64
	DNS, SSHAllow                      []string
	Hosts, Interfaces, Domains, Inputs map[string]string
	// SSHPublicKey is the administrator's key, a file on standard input (--ssh-key).
	SSHPublicKey string
	Registry     string
	RegistryCA   string // a file on standard input (--registry-ca)
	// AwaitSecrets: the first install waits for a secrets export given over SSH.
	AwaitSecrets bool
	// DiskDir is an existing directory the platform's disk is written into (--disk-dir).
	DiskDir string
}

// argv is a's flags after `vm seed --json`, and the files they name.
func (a SeedArgs) argv() ([]string, map[string]string, error) {
	args := []string{"vm", "seed", "--json"}
	for _, f := range []struct{ flag, v string }{
		{"--platform", a.Platform}, {"--hostname", a.Hostname}, {"--user", a.User}, {"--channel", a.Channel},
		{"--network", a.Network}, {"--address", a.Address}, {"--gateway", a.Gateway},
		{"--address6", a.Address6}, {"--gateway6", a.Gateway6}, {"--tune-profile", a.TuneProfile},
		{"--timezone", a.Timezone}, {"--device", a.Device}, {"--tls", a.TLS}, {"--base-url", a.BaseURL}, {"--registry", a.Registry},
		{"--disk-dir", a.DiskDir},
	} {
		if f.v == "" {
			continue
		}
		if strings.ContainsAny(f.v, "\r\n") {
			return nil, nil, fmt.Errorf("%s %q: one line", f.flag, f.v)
		}
		args = append(args, f.flag+"="+f.v)
	}
	if a.IPv6 {
		args = append(args, "--ipv6")
	}
	if a.StackIPv6 != nil {
		args = append(args, "--stack-ipv6="+strconv.FormatBool(*a.StackIPv6))
	}
	if a.AwaitSecrets {
		args = append(args, "--await-secrets")
	}
	for flag, p := range map[string]int64{"--http-port": a.HTTPPort, "--https-port": a.HTTPSPort} {
		if p != 0 {
			args = append(args, flag+"="+strconv.FormatInt(p, 10))
		}
	}
	for _, f := range []struct {
		flag string
		vs   []string
	}{{"--dns", a.DNS}, {"--ssh-allow", a.SSHAllow}} {
		for _, v := range f.vs {
			if v == "" || strings.ContainsAny(v, ", \t\r\n") {
				return nil, nil, fmt.Errorf("%s %q: one value", f.flag, v)
			}
			args = append(args, f.flag+"="+v)
		}
	}
	for _, f := range []struct {
		flag string
		m    map[string]string
	}{{"--add-host", a.Hosts}, {"--interface", a.Interfaces}} {
		for _, k := range slices.Sorted(maps.Keys(f.m)) {
			if k == "" || strings.ContainsAny(k, "= \t\r\n") || strings.ContainsAny(f.m[k], "\r\n") {
				return nil, nil, fmt.Errorf("%s %q: NAME=VALUE on one line", f.flag, k)
			}
			args = append(args, f.flag+"="+k+"="+f.m[k])
		}
	}
	if v, err := routeList("domains", a.Domains); err != nil {
		return nil, nil, err
	} else if v != "" {
		args = append(args, "--domains="+v)
	}
	for _, k := range slices.Sorted(maps.Keys(a.Inputs)) {
		if !ValidInputKey(k) {
			return nil, nil, fmt.Errorf("inputs: %q is not an input key", k)
		}
		args = append(args, "--set", k+"="+a.Inputs[k])
	}
	files := map[string]string{}
	if a.SSHPublicKey != "" {
		files["ssh-key"] = strings.TrimSpace(a.SSHPublicKey) + "\n"
	}
	if a.RegistryCA != "" {
		files["registry-ca"] = a.RegistryCA
	}
	return args, files, nil
}

// Seed runs the fetched bootstrap script's `vm seed --json` with a: d is the machine running
// OpenTofu, its work directory a private one; with login, the run reads the registry (its disks)
// with that login, in a Docker configuration of its own (RunLoginScript). A refusal (exit 3) is a
// *RefusedError, read from the refusal object on standard output.
func (d Docker) Seed(ctx context.Context, a SeedArgs, login *Login) (*Seed, error) {
	args, files, err := a.argv()
	if err != nil {
		return nil, err
	}
	if d.Mirror != nil && !(login != nil && strings.EqualFold(login.Host, d.Mirror.Host)) {
		if files, err = MirrorFiles(files, d.Mirror); err != nil {
			return nil, err
		}
	}
	names, host, user, stdin, err := loginInput(files, login)
	if err != nil {
		return nil, err
	}
	argv := append([]string{"sh", "-c", RunLoginScript, "sh", d.WorkDir, names, host, user, "sh", "./" + d.Name + ".sh"}, args...)
	stdout, stderr, exit, err := d.Runner.Run(ctx, argv, stdin)
	if err != nil {
		return nil, fmt.Errorf("vm seed: %w", err)
	}
	switch exit {
	case 0:
		return ParseSeed(stdout)
	case 3:
		r, err := ParseRefused("vm seed --json", stdout, stderr)
		if err != nil {
			return nil, err
		}
		return nil, r
	}
	return nil, &FailedError{Verb: "vm seed", Exit: exit, Stderr: tail(stderr)}
}
