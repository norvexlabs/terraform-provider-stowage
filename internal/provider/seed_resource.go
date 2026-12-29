package provider

import (
	"cmp"
	"context"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/norvexlabs/terraform-provider-stowage/internal/installer"
)

// seedTimeout is a seed's create, when the timeouts block leaves it out: the installer image is
// fetched and the registry read.
const seedTimeout = 10 * time.Minute

var diskType = map[string]attr.Type{"format": types.StringType, "image": types.StringType, "os_gib": types.Int64Type, "image_gib": types.Int64Type, "disk_gib": types.Int64Type, "cloud_image": types.StringType}

var nicType = map[string]attr.Type{"mac": types.StringType, "attach": types.StringType, "primary": types.BoolType, "bridge": types.StringType}

var diskFileType = map[string]attr.Type{"path": types.StringType, "format": types.StringType, "sha256": types.StringType, "image_gib": types.Int64Type, "disk_gib": types.Int64Type}

var netbootType = map[string]attr.Type{"base_url": types.StringType, "script_name": types.StringType, "boot_script": types.StringType, "config_url": types.StringType,
	"user_data_name": types.StringType, "kernel_name": types.StringType, "initrd_name": types.StringType, "rootfs_name": types.StringType,
	"ca_name": types.StringType, "ca_pem": types.StringType, "files": types.MapType{ElemType: types.StringType}}

var boundType = types.ObjectType{AttrTypes: map[string]attr.Type{"min": types.Int64Type, "recommended": types.Int64Type}}

var sizeType = map[string]attr.Type{"cpus": boundType, "memory_mib": boundType, "app_gib": boundType}

var portType = types.ObjectType{AttrTypes: map[string]attr.Type{"protocol": types.StringType, "port": types.Int64Type, "sources": types.ListType{ElemType: types.StringType}}}

var firewallType = map[string]attr.Type{"ssh_sources": types.ListType{ElemType: types.StringType}, "open_ports": types.ListType{ElemType: portType}}

type seedModel struct {
	ID             types.String   `tfsdk:"id"`
	Installer      types.String   `tfsdk:"installer"`
	Platform       types.String   `tfsdk:"platform"`
	Hostname       types.String   `tfsdk:"hostname"`
	User           types.String   `tfsdk:"user"`
	SSHPublicKey   types.String   `tfsdk:"ssh_public_key"`
	Channel        types.String   `tfsdk:"channel"`
	Network        types.String   `tfsdk:"network"`
	Address        types.String   `tfsdk:"address"`
	Gateway        types.String   `tfsdk:"gateway"`
	DNS            types.List     `tfsdk:"dns"`
	IPv6           types.Bool     `tfsdk:"ipv6"`
	StackIPv6      types.Bool     `tfsdk:"stack_ipv6"`
	Address6       types.String   `tfsdk:"address6"`
	Gateway6       types.String   `tfsdk:"gateway6"`
	TuneProfile    types.String   `tfsdk:"tune_profile"`
	SSHAllow       types.List     `tfsdk:"ssh_allow"`
	Timezone       types.String   `tfsdk:"timezone"`
	AddHosts       types.Map      `tfsdk:"add_hosts"`
	Interfaces     types.Map      `tfsdk:"interfaces"`
	Device         types.String   `tfsdk:"device"`
	BaseURL        types.String   `tfsdk:"base_url"`
	TLS            types.String   `tfsdk:"tls"`
	Domains        types.Map      `tfsdk:"domains"`
	HTTPPort       types.Int64    `tfsdk:"http_port"`
	HTTPSPort      types.Int64    `tfsdk:"https_port"`
	Inputs         types.Map      `tfsdk:"inputs"`
	AwaitSecrets   types.Bool     `tfsdk:"await_secrets"`
	DiskDir        types.String   `tfsdk:"disk_dir"`
	Name           types.String   `tfsdk:"name"`
	ShortName      types.String   `tfsdk:"short_name"`
	Version        types.String   `tfsdk:"version"`
	Revision       types.Int64    `tfsdk:"revision"`
	UserData       types.String   `tfsdk:"user_data"`
	KnownHostsLine types.String   `tfsdk:"known_hosts_line"`
	Fingerprint    types.String   `tfsdk:"fingerprint"`
	HostKeyPrivate types.String   `tfsdk:"host_key_private"`
	Disk           types.Map      `tfsdk:"disk"`
	Waiting        types.List     `tfsdk:"waiting"`
	MetaData       types.String   `tfsdk:"meta_data"`
	AppGiB         types.Int64    `tfsdk:"app_gib"`
	DiskFile       types.Object   `tfsdk:"disk_file"`
	Netboot        types.Object   `tfsdk:"netboot"`
	AwaitTLS       types.Bool     `tfsdk:"await_tls"`
	NICs           types.Map      `tfsdk:"nics"`
	CtlPath        types.String   `tfsdk:"ctl_path"`
	Size           types.Object   `tfsdk:"size"`
	Firewall       types.Object   `tfsdk:"firewall"`
	AwaitGiven     types.List     `tfsdk:"await_given"`
	StowageVersion types.String   `tfsdk:"stowage_version"`
	Capabilities   types.List     `tfsdk:"capabilities"`
	Timeouts       timeouts.Value `tfsdk:"timeouts"`
}

type seedResource struct{ data *Data }

var (
	_ resource.ResourceWithConfigure      = (*seedResource)(nil)
	_ resource.ResourceWithValidateConfig = (*seedResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*seedResource)(nil)
)

func newSeedResource() resource.Resource { return &seedResource{} }

func (r *seedResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vm_seed"
}

func (r *seedResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	d, ok := req.ProviderData.(*Data)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("got %T", req.ProviderData))
		return
	}
	r.data = d
}

func (r *seedResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replaceS := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	str := func(desc string, v ...validator.String) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, MarkdownDescription: desc, PlanModifiers: replaceS, Validators: v}
	}
	out := func(desc string, sensitive bool) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, Sensitive: sensitive, MarkdownDescription: desc,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}}
	}
	list := func(desc string) schema.ListAttribute {
		return schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: desc,
			PlanModifiers: []planmodifier.List{listplanmodifier.RequiresReplace()}}
	}
	smap := func(desc string) schema.MapAttribute {
		return schema.MapAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: desc,
			PlanModifiers: []planmodifier.Map{mapplanmodifier.RequiresReplace()}}
	}
	port := func(desc string) schema.Int64Attribute {
		return schema.Int64Attribute{Optional: true, MarkdownDescription: desc,
			PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			Validators:    []validator.Int64{int64validator.Between(1, 65535)}}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A new Kairos VM's first-boot material, `vm seed --json` of the release an installer carries, run on the machine running OpenTofu: the installer image's entry for that machine's platform (linux/amd64, linux/arm64, darwin/amd64 or darwin/arm64), read from the registry and checked against the release's keys, kept in the provider's cache (`ctl_path`), with no Docker. " +
			"Generated once: its one-time SSH host key would change at every plan otherwise, so every change of an argument replaces it. " +
			"Feed `user_data` and `disk` to the resource that creates the VM (a hypervisor's or a cloud's own provider), and `known_hosts_line`, `short_name` and `version` to `stowage_vm_install`. " +
			"`user_data` and `host_key_private` hold the one-time host key's private key: they are in state, which should be encrypted.",
		Attributes: map[string]schema.Attribute{
			"id": out("The one-time host key's fingerprint.", false),
			"installer": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The installer image by digest, `<prefix>/<name>-installer@sha256:<64 hex>`, as `ship` prints it: its release is the VM's first.",
				Validators:          []validator.String{installerValidator{}},
				PlanModifiers:       replaceS,
			},
			"platform": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Where the VM runs (`--platform`): `truenas`, `proxmox`, `libvirt`, `vmware`, `hyperv`, `azure`, `gcp`, `aws`, `scaleway`, `metal` or `metal-ipxe` (bare metal booted from the network by iPXE: `netboot`). It decides the disk format and how the cloud-config reaches the VM; the installer refuses one the registry holds no disk for, naming those it offers.",
				PlanModifiers:       replaceS,
			},
			"hostname":       str("The VM's host name (`--hostname`); left out, the project's name."),
			"user":           str("The VM's administrator, who logs in over SSH (`--user`); left out, the installer's default."),
			"ssh_public_key": str("The administrator's SSH public key (`--ssh-key`, given as a file), e.g. `file(\"~/.ssh/id_ed25519.pub\")`; left out, the installer's default key of the machine running OpenTofu."),
			"channel":        str("The channel the VM's first install follows (`--channel`); left out, the release's."),
			"network":        str("`dhcp` (the default), `static` or `boot` (`--network`). `boot` (`metal-ipxe` alone, which the installer decides): the address the network boot gave the machine, kept static from then on; the installer refuses it with `address`, `gateway`, `dns` or `ipv6`.", stringvalidator.OneOf("dhcp", "static", "boot")),
			"address":        str("With `network = \"static\"`: the address with its prefix, e.g. `192.0.2.10/24` (`--address`)."),
			"gateway":        str("With `network = \"static\"`: the gateway (`--gateway`)."),
			"dns":            list("With `network = \"static\"`: the DNS servers (`--dns`)."),
			"ipv6": schema.BoolAttribute{Optional: true, MarkdownDescription: "Turn IPv6 on (`--ipv6`).",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()}},
			"stack_ipv6": schema.BoolAttribute{Optional: true, MarkdownDescription: "IPv6 on the stack's network apart from the VM link's (`--stack-ipv6`): `true` with `ipv6` left out gives the stack IPv6 alone, so the front serves a client that reaches the VM over an overlay interface (a mesh VPN) by its own IPv6 address while the link stays IPv4 (no router solicitation, no boot wait for an IPv6 route); `false` with `ipv6` gives the link's alone; null follows `ipv6`. Taken with `network = \"boot\"`. Refused before the seed is made when the installer does not name the capability `stack-ipv6` (a release built by Stowage before 0.67.0).",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()}},
			"address6":     str("With `ipv6`: a static IPv6 address with its prefix (`--address6`)."),
			"gateway6":     str("With `address6`: the IPv6 gateway (`--gateway6`)."),
			"tune_profile": str("The VM's tuning profile (`--tune-profile`): `default` or `network`.", stringvalidator.OneOf("default", "network")),
			"ssh_allow":    list("The sources SSH accepts at the VM's first boot, CIDR (`--ssh-allow`); left out, every source (a cloud's default: the public address of the machine running OpenTofu). The first boot's list alone: `stowage_vm_install`'s `ssh_allow` changes it afterwards, in place (an OS built by Stowage 0.50.0 or later)."),
			"timezone":     str("The VM's IANA time zone (`--timezone`); left out, UTC."),
			"add_hosts":    smap("Host records, name → IP (`--add-host NAME=IP`)."),
			"interfaces":   smap("NICs the release names, role → spec (`--interface ROLE=SPEC`)."),
			"device":       str("`metal` and `metal-ipxe`: the disk the OS installs on (`--device`), wiped."),
			"base_url":     str("`metal-ipxe`: the https URL of the directory the machine reads its files from (`--base-url`): the boot script, the cloud-config, the release's kernel, initrd and root filesystem and the CA, as `netboot` names them. The installer refuses it on another platform, and a URL that is not https, has a user, a query or a fragment, or holds a space, a quote, `$`, `;` or a backslash; a trailing `/` is dropped."),
			"tls":          str("The front's TLS mode (`--tls`): `acme`, `dns-cloudflare`, `internal` or `byo`. With `byo` the VM's first install waits for the certificate, its key and CA, given over SSH by `stowage_vm_install`'s `given_wo` (its `tls` section), or, with `await_secrets`, in the secrets export's `given` section; the seed carries none (`await_tls`).", stringvalidator.OneOf(TLSModes...)),
			"domains":      smap("Route → domain (`--domains route=host,…`)."),
			"http_port":    port("The VM's HTTP port in a TLS mode (`--http-port`)."),
			"https_port":   port("The VM's HTTPS port in a TLS mode (`--https-port`)."),
			"inputs":       smap("Non-secret inputs (`--set KEY=VALUE`), in the cloud-config and in state. A secret input is refused by the installer: give it to `stowage_vm_install`'s `secret_inputs_wo`, which goes over SSH once the VM answers."),
			"await_secrets": schema.BoolAttribute{Optional: true, PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()},
				MarkdownDescription: "The VM's first install waits for a decrypted `secrets export` (`--await-secrets`): a machine made again, given by `stowage_vm_install`'s `secrets_wo` over SSH once the VM answers. With `tls = \"byo\"` the export brings the certificate, its key and CA in its `given` section: an export an install of a release built with Stowage 0.59.0 or later wrote, the seeding release built with 0.59.0 or later too (an older installer refuses the seed). A new install's secrets file or an older export holds no certificate, and the first install refuses it: give the certificate by `stowage_vm_install`'s `given_wo` instead of `await_secrets`. A `given_wo` beside the export replaces its `given` section whole."},
			"disk_dir":   str("An existing directory on the machine running OpenTofu the `platform`'s disk is written into, decompressed (`--disk-dir`): `disk_file` names it, for a hypervisor resource that imports a local file. The file is the caller's: destroying the seed leaves it, and a file of that name already holding the disk is kept, but on `metal`. On `metal`, it is the machine's installer, `<hostname>-installer.iso`: the release's installer ISO with `user_data` written into it as its `/config.yaml` (Stowage 0.55.0 or later), 0600 as it holds the one-time host key, written again at each seed and replacing an earlier one of that name whole: the machine's one medium (a USB stick, a BMC's virtual media)."),
			"name":       out("The project's name (`describe`'s).", false),
			"short_name": out("The installer's short name: the VM runs `<short_name>-stow`. Give it to `stowage_vm_install`'s `short_name`.", false),
			"version":    out("The release the seed's disk boots first.", false),
			"revision": schema.Int64Attribute{Computed: true, MarkdownDescription: "That release's package revision.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
			"user_data":        out("The cloud-config for `platform`: a NoCloud seed's `user-data`, a cloud's user data, or, on `metal`, the installer's `/config.yaml` (`disk_dir`). It holds no secret input, but the one-time host key's private key.", true),
			"known_hosts_line": out("The one-time host key as a `known_hosts` line, under the name `vm-seed-host-key`: give it to `stowage_vm_install`'s `known_hosts_line`.", false),
			"fingerprint":      out("The one-time host key's SHA256 fingerprint, as ssh prints it.", false),
			"host_key_private": out("The one-time host key's OpenSSH private key, which the VM serves until its install and the reboot after it.", true),
			"disk": schema.MapAttribute{Computed: true, ElementType: types.ObjectType{AttrTypes: diskType},
				MarkdownDescription: "Per platform the registry holds a disk for, the disk it boots: `format`, `image` (by digest), `os_gib` (what Kairos takes of the VM's disk), `image_gib` (the least disk a VM of it is made with: an OVA's declared capacity, which the platform refuses to go under; `os_gib` for a format the platform grows; null from an installer made before Stowage 0.52.0), `disk_gib` (the VM's disk size to create: `os_gib` plus `app_gib`, never under `image_gib`) and, on a cloud the release publishes to, `cloud_image`, the name `ship --disks` registered its image under there (null otherwise; the ship registered it only when it had that cloud's settings: check it exists). On `metal`, the release's installer ISO without the cloud-config: the machine boots `disk_file`'s installer (`disk_dir`).",
				PlanModifiers:       []planmodifier.Map{mapplanmodifier.UseStateForUnknown()}},
			"meta_data": out("The NoCloud `meta-data` beside `user_data` (`instance-id`, `local-hostname`), for a hypervisor that builds its own seed ISO.", false),
			"app_gib": schema.Int64Attribute{Computed: true, MarkdownDescription: "The app's space the release recommends, which each disk's `disk_gib` adds to `os_gib`.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
			"disk_file": schema.ObjectAttribute{Computed: true, AttributeTypes: diskFileType,
				MarkdownDescription: "With `disk_dir`: the `platform`'s disk as a file — `path` (absolute), `format`, `sha256` of its bytes, `image_gib` and `disk_gib`, as `disk`'s; on `metal`, the machine's installer (the cloud-config in it), `sha256` that file's bytes; null otherwise, and on `metal-ipxe`, whose files `netboot` names.",
				PlanModifiers:       []planmodifier.Object{objectplanmodifier.UseStateForUnknown()}},
			"netboot": schema.ObjectAttribute{Computed: true, AttributeTypes: netbootType,
				MarkdownDescription: "On `metal-ipxe`: what the machine reads at `base_url`, each file under its name there — `base_url` (without its trailing `/`), `script_name` and `boot_script` (the boot script its iPXE chains: the hosting provider's iPXE script URL, or a DHCP server's boot file name, is `<base_url>/<script_name>`), `config_url` and `user_data_name` (`user_data`, served under that name at `config_url`), `kernel_name`, `initrd_name` and `rootfs_name` (the release's files), `ca_name` and `ca_pem` (with `registry_ca`: the CA the boot script gives the installer as its one CA, served under `ca_name`, so the files are then served with a certificate of that CA; null otherwise) and `files` (with `disk_dir`: each of the release's three files' absolute path, by its name, unpacked from the `netboot` disk, which is not kept; null otherwise). The served cloud-config holds the one-time host key's private key: its name and the boot script's carry a random token, so serve the directory with no index, and remove it once the first boot is done. Null on another platform.",
				PlanModifiers:       []planmodifier.Object{objectplanmodifier.UseStateForUnknown()}},
			"await_tls": schema.BoolAttribute{Computed: true, MarkdownDescription: "The VM's first install waits for a `byo` certificate (`tls = \"byo\"`): given over SSH by `stowage_vm_install`'s `given_wo`, or, with `await_secrets`, in the secrets export.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()}},
			"nics": schema.MapAttribute{Computed: true, ElementType: types.ObjectType{AttrTypes: nicType},
				MarkdownDescription: "The NICs the VM is made with, by role (the release's `host.interfaces`, as `interfaces` gives them): `mac`, the MAC its cloud-config names it by — given (`mac=`), else, on a hypervisor with several roles, generated at random (locally administered), each seed its own (state keeps it); null for a release's one role given no MAC (the VM names it by its original name and pins that name to the NIC's MAC at its first boot: give that NIC the platform's MAC, or one of the root's), and on a cloud, which gives its NICs their MACs —, `attach`, the network it attaches to (`attach=`; null: the primary's, or for a LAN's port a network of its own the root chooses), `primary`, and `bridge`, the LAN (the release's `kind: bridge` role) the NIC is a port of: attach it to no other NIC's network, as the VM leases addresses there; null for a NIC of no LAN, from an installer made before Stowage 0.74.0, and on a seed this provider made before 0.23.0 (a seed is generated once: nothing reads it again). " +
					"Give each NIC of the VM's resource its `mac`: a NIC of another MAC is not named, and the VM's network does not come up as the release expects. Empty when the release declares no NIC: the VM's one NIC keeps the kernel's name, its MAC the platform's or the root's; null from an installer made before Stowage 0.38.0, which names none (with a warning: give each NIC's `mac=` in `interfaces`).",
				PlanModifiers: []planmodifier.Map{mapplanmodifier.UseStateForUnknown()}},
			"waiting": schema.ListAttribute{Computed: true, ElementType: types.StringType,
				MarkdownDescription: "The required secret inputs nothing gives, sorted: the VM's first install waits for them, which `stowage_vm_install`'s `secret_inputs_wo` gives over SSH.",
				PlanModifiers:       []planmodifier.List{listplanmodifier.UseStateForUnknown()}},
			"await_given": schema.ListAttribute{Computed: true, ElementType: types.StringType,
				MarkdownDescription: "The secret inputs the release's answers would hold, sorted (never a value), which the first install waits for too: `stowage_vm_install`'s `given_wo` gives them over SSH. Empty when none.",
				PlanModifiers:       []planmodifier.List{listplanmodifier.UseStateForUnknown()}},
			"stowage_version": out("The Stowage release that built the OS the seed's VM runs once installed (`vm seed --json`'s `stowage_version`, the release manifest's): a root may gate on it what needs an OS of a given Stowage (`stowage_vm_install`'s `ssh_allow` needs no gate: the provider tests the VM's verb itself). The first install's OS: an upgrade of the VM installs the OS of its new release. Null from an installer made before Stowage 0.57.0, which does not give it, and on a seed this provider made before 0.12.0 (a seed is generated once: nothing reads it again).", false),
			"capabilities": schema.ListAttribute{Computed: true, ElementType: types.StringType,
				MarkdownDescription: "What the Stowage that built the seed's OS offers, sorted names (`vm seed --json`'s `capabilities`, as Stowage's machine interface lists them): a root tests a name (`contains(…, \"ssh-allow\")`) rather than ordering versions. `ssh-allow`: the VM keeps the SSH sources `ssh-allow set` gave over the seed's at every boot. The first install's OS, as `stowage_version`. Null from an installer made before Stowage 0.58.0, which does not give it (go by `stowage_version` there), and on a seed this provider made before 0.14.0 (a seed is generated once: nothing reads it again).",
				PlanModifiers:       []planmodifier.List{listplanmodifier.UseStateForUnknown()}},
			"ctl_path": out("The installer for the machine running OpenTofu, `<short_name>-stow` with the release's payload, kept in the provider's cache (the user's cache directory's `terraform-provider-stowage/installers/<index digest>/<os>-<arch>/`): the program a root's steps run (`vm truenas import-image|seed|stop`, `vm host-key`, `vm kit …`). Every plan names this machine's, `-refresh=false` included: a program gone, or state naming another machine's cache, is fetched into this machine's cache (checked against the provider's `public_keys`), written by a refresh, planned as an in-place update without one.", false),
			"size": schema.ObjectAttribute{Computed: true, AttributeTypes: sizeType,
				MarkdownDescription: "The VM's size the release takes: `cpus`, `memory_mib` and `app_gib` (the app's space, which each disk's `disk_gib` adds to `os_gib`), each `{min, recommended}`. A root refuses a VM under `min` and warns under `recommended`. Null from an installer made before Stowage 0.40.0.",
				PlanModifiers:       []planmodifier.Object{objectplanmodifier.UseStateForUnknown()}},
			"firewall": schema.ObjectAttribute{Computed: true, AttributeTypes: firewallType,
				MarkdownDescription: "What a platform's firewall in front of the VM (a cloud's security group) lets through, as the VM's own firewall opens it: `ssh_sources` (CIDRs) and `open_ports`, each `{protocol, port, sources}` (the front's HTTP and HTTPS ports, each L4 route's port and its allowed sources). Null from an installer made before Stowage 0.40.0.",
				PlanModifiers:       []planmodifier.Object{objectplanmodifier.UseStateForUnknown()}},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true}),
		},
	}
}

func (r *seedResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m seedModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if d := m.DiskDir.ValueString(); known(m.DiskDir) && (!strings.HasPrefix(d, "/") || pathpkg.Clean(d) != d) {
		resp.Diagnostics.AddAttributeError(path.Root("disk_dir"), "disk_dir is not an absolute, clean path",
			fmt.Sprintf("%q: give an existing directory as an absolute path (the installer runs in a private directory removed afterwards, which a relative one would name).", d))
	}
	// By key: a value may not be known yet (a variable at validate, another resource's).
	for _, k := range mapKeys(m.Inputs) {
		if !installer.ValidInputKey(k) {
			resp.Diagnostics.AddAttributeError(path.Root("inputs").AtMapKey(k), "not an input key",
				fmt.Sprintf("%q: an input key is a letter or _, then letters, digits or _ (and not tls).", k))
		}
	}
}

func (r *seedResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m seedModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if r.data == nil {
		resp.Diagnostics.AddError("The provider is not configured", "stowage_vm_seed needs the provider's configuration.")
		return
	}
	timeout, diags := m.Timeouts.Create(ctx, seedTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ref := m.Installer.ValueString()
	name, host, err := parseInstaller(ref)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("installer"), "installer is not pinned by digest", err.Error())
		return
	}
	args := r.seedArgs(ctx, &m, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// The installer runs here, in a private directory of its own.
	work, err := r.data.runDir("stowage-seed-")
	if err != nil {
		resp.Diagnostics.AddError("A directory for the installer", err.Error())
		return
	}
	defer os.RemoveAll(work)
	run, err := r.data.NewRunner(Connection{})
	if err != nil {
		resp.Diagnostics.AddError("Running the installer here", err.Error())
		return
	}
	d := installer.Docker{Runner: busyRunner{Runner: run, dir: work}, WorkDir: work, Name: name, Mirror: r.data.mirrorLogin()}
	prog, err := r.data.source().Program(ctx, r.data, Want{Ref: ref, Configured: []string{ref}}, work)
	if err != nil {
		addInstallerError(&resp.Diagnostics, "Fetching the installer", err)
		return
	}
	ctl := prog.Path
	if prog.Kept != "" {
		m.CtlPath = types.StringValue(prog.Kept)
	} else {
		resp.Diagnostics.AddWarning("No cache for ctl_path",
			"The provider has no cache directory on this machine (the user's cache directory), so the installer is not kept: ctl_path is null, and a root's steps need another program.")
		m.CtlPath = types.StringNull()
	}
	if err := wrapper(work, name, ctl); err != nil {
		resp.Diagnostics.AddError("Writing the installer's script", err.Error())
		return
	}
	desc, err := d.Describe(ctx)
	if err != nil {
		addInstallerError(&resp.Diagnostics, "Reading the installer", err)
		return
	}
	if desc.Name != name {
		resp.Diagnostics.AddAttributeError(path.Root("installer"), "installer of another project",
			fmt.Sprintf("%s describes the project %q, not %q its image is named after.", ref, desc.Name, name))
		return
	}
	if len(desc.Shapes) > 0 && !slices.Contains(desc.Shapes, "kairos") {
		resp.Diagnostics.AddError("No Kairos shape", fmt.Sprintf("%s %s offers %v, not kairos: it has no VM to seed.", desc.Name, desc.Release.Version, desc.Shapes))
		return
	}
	// A flag the installer would refuse as unknown is refused here, naming the release that takes it.
	if args.StackIPv6 != nil && !slices.Contains(desc.Capabilities, installer.CapStackIPv6) {
		resp.Diagnostics.AddAttributeError(path.Root("stack_ipv6"), "stack_ipv6 needs a newer release",
			fmt.Sprintf("%s %s was built by Stowage %s, whose installer does not name the capability %s: stack_ipv6 needs a release built by Stowage %s or later. Leave stack_ipv6 out, or seed a newer release.",
				desc.Name, desc.Release.Version, cmp.Or(desc.StowageVersion, "(unrecorded)"), installer.CapStackIPv6, installer.StackIPv6MinStowage))
		return
	}
	seed, err := d.Seed(ctx, args, r.seedLogin(host))
	if err != nil {
		addInstallerError(&resp.Diagnostics, "Seeding a VM of "+desc.Name, err)
		return
	}
	m.ID = types.StringValue(seed.Fingerprint)
	m.Name = types.StringValue(desc.Name)
	m.ShortName = types.StringValue(desc.ShortName)
	m.Version = types.StringValue(desc.Release.Version)
	m.Revision = types.Int64Value(desc.Release.Revision)
	m.UserData = types.StringValue(seed.UserData)
	m.KnownHostsLine = types.StringValue(seed.KnownHostsLine)
	m.Fingerprint = types.StringValue(seed.Fingerprint)
	m.HostKeyPrivate = types.StringValue(seed.HostKeyPrivate)
	disks := map[string]attr.Value{}
	for p, dk := range seed.Disk {
		cloud := types.StringNull()
		if dk.CloudImage != "" {
			cloud = types.StringValue(dk.CloudImage)
		}
		disks[p] = types.ObjectValueMust(diskType, map[string]attr.Value{"format": types.StringValue(dk.Format), "image": types.StringValue(dk.Image),
			"os_gib": types.Int64Value(dk.OSGiB), "image_gib": gibOrNull(dk.ImageGiB), "disk_gib": types.Int64Value(dk.DiskGiB), "cloud_image": cloud})
	}
	m.Disk = types.MapValueMust(types.ObjectType{AttrTypes: diskType}, disks)
	m.MetaData = types.StringValue(seed.MetaData)
	m.AppGiB = types.Int64Value(seed.AppGiB)
	m.AwaitTLS = types.BoolValue(seed.AwaitTLS)
	m.DiskFile = types.ObjectNull(diskFileType)
	if f := seed.DiskFile; f != nil {
		m.DiskFile = types.ObjectValueMust(diskFileType, map[string]attr.Value{"path": types.StringValue(f.Path), "format": types.StringValue(f.Format),
			"sha256": types.StringValue(f.SHA256), "image_gib": gibOrNull(f.ImageGiB), "disk_gib": types.Int64Value(f.DiskGiB)})
	}
	m.Netboot = seedNetboot(seed.Netboot)
	m.NICs = types.MapNull(types.ObjectType{AttrTypes: nicType})
	if seed.Interfaces == nil {
		resp.Diagnostics.AddWarning("The seed names no NIC",
			fmt.Sprintf("%s %s's installer predates Stowage 0.38.0: its seed does not name the MACs it gives the VM's NICs, so nics is null. When the release names more than one NIC (host.interfaces), give each one's mac= in interfaces and those MACs to the VM's NICs.", desc.Name, desc.Release.Version))
	} else {
		nics := map[string]attr.Value{}
		for _, i := range *seed.Interfaces {
			mac, attach, bridge := types.StringNull(), types.StringNull(), types.StringNull()
			if i.MAC != "" {
				mac = types.StringValue(i.MAC)
			}
			if i.Attach != "" {
				attach = types.StringValue(i.Attach)
			}
			if i.Bridge != "" {
				bridge = types.StringValue(i.Bridge)
			}
			nics[i.Role] = types.ObjectValueMust(nicType, map[string]attr.Value{"mac": mac, "attach": attach, "primary": types.BoolValue(i.Primary), "bridge": bridge})
		}
		m.NICs = types.MapValueMust(types.ObjectType{AttrTypes: nicType}, nics)
	}
	waiting, d2 := types.ListValueFrom(ctx, types.StringType, seed.Waiting)
	resp.Diagnostics.Append(d2...)
	m.Waiting = waiting
	given, d3 := types.ListValueFrom(ctx, types.StringType, seed.AwaitGiven)
	resp.Diagnostics.Append(d3...)
	m.AwaitGiven = given
	m.Size, m.Firewall = seedSize(seed.Size), seedFirewall(ctx, seed.Firewall, &resp.Diagnostics)
	m.StowageVersion = types.StringNull()
	if seed.StowageVersion != "" {
		m.StowageVersion = types.StringValue(seed.StowageVersion)
	}
	// A seed giving no capabilities key (nil) is null; one giving [] is empty.
	caps, d4 := types.ListValueFrom(ctx, types.StringType, seed.Capabilities)
	resp.Diagnostics.Append(d4...)
	m.Capabilities = caps
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// seedNetboot is the seed's netboot block as its attribute: null without one; ca_name and ca_pem
// null without a CA, files null without a file.
func seedNetboot(n *installer.SeedNetboot) types.Object {
	if n == nil {
		return types.ObjectNull(netbootType)
	}
	opt := func(v string) types.String {
		if v == "" {
			return types.StringNull()
		}
		return types.StringValue(v)
	}
	files := types.MapNull(types.StringType)
	if len(n.Files) > 0 {
		vs := map[string]attr.Value{}
		for k, v := range n.Files {
			vs[k] = types.StringValue(v)
		}
		files = types.MapValueMust(types.StringType, vs)
	}
	return types.ObjectValueMust(netbootType, map[string]attr.Value{"base_url": types.StringValue(n.BaseURL), "script_name": types.StringValue(n.ScriptName),
		"boot_script": types.StringValue(n.BootScript), "config_url": types.StringValue(n.ConfigURL), "user_data_name": types.StringValue(n.UserDataName),
		"kernel_name": types.StringValue(n.KernelName), "initrd_name": types.StringValue(n.InitrdName), "rootfs_name": types.StringValue(n.RootfsName),
		"ca_name": opt(n.CAName), "ca_pem": opt(n.CAPEM), "files": files})
}

// seedSize is the seed's size as its attribute: null without one.
func seedSize(z *installer.SeedSize) types.Object {
	if z == nil {
		return types.ObjectNull(sizeType)
	}
	b := func(v installer.SeedBound) attr.Value {
		return types.ObjectValueMust(boundType.AttrTypes, map[string]attr.Value{"min": types.Int64Value(v.Min), "recommended": types.Int64Value(v.Recommended)})
	}
	return types.ObjectValueMust(sizeType, map[string]attr.Value{"cpus": b(z.CPUs), "memory_mib": b(z.MemoryMiB), "app_gib": b(z.AppGiB)})
}

// seedFirewall is the seed's firewall as its attribute: null without one.
func seedFirewall(ctx context.Context, f *installer.SeedFirewall, diags *diag.Diagnostics) types.Object {
	if f == nil {
		return types.ObjectNull(firewallType)
	}
	list := func(l []string) attr.Value {
		v, d := types.ListValueFrom(ctx, types.StringType, append([]string{}, l...))
		diags.Append(d...)
		return v
	}
	ports := make([]attr.Value, 0, len(f.OpenPorts))
	for _, p := range f.OpenPorts {
		ports = append(ports, types.ObjectValueMust(portType.AttrTypes, map[string]attr.Value{
			"protocol": types.StringValue(p.Protocol), "port": types.Int64Value(p.Port), "sources": list(p.Sources)}))
	}
	return types.ObjectValueMust(firewallType, map[string]attr.Value{"ssh_sources": list(f.SSHSources), "open_ports": types.ListValueMust(portType, ports)})
}

// seedLogin is the provider's pull account for the seed's own reads of the registry (its disks),
// when that registry is the installer's: the account is the installer registry's (refHost), as
// the fetch's. A provider registry on another host (a mirror) is read with the machine's own
// Docker login, as no login is given then (the pull account is not that registry's: a mirror
// refuses another's credentials); nil without an account.
func (r *seedResource) seedLogin(refHost string) *installer.Login {
	if r.data.Username == "" {
		return nil
	}
	if m := r.data.mirrorLogin(); m != nil && strings.EqualFold(m.Host, refHost) {
		return nil // that host is the mirror's: its own login, which the run gets (Docker.Mirror)
	}
	if r.data.Registry != "" && !strings.EqualFold(registryHostOf(r.data.Registry), refHost) {
		return nil
	}
	return &installer.Login{Host: refHost, Username: r.data.Username, Password: r.data.Password}
}

// seedArgs is m as vm seed's flags, with the provider's registry and its CA.
func (r *seedResource) seedArgs(ctx context.Context, m *seedModel, diags *diag.Diagnostics) installer.SeedArgs {
	list := func(l types.List) []string {
		if !known(l) {
			return nil
		}
		var out []string
		diags.Append(l.ElementsAs(ctx, &out, false)...)
		return out
	}
	return installer.SeedArgs{
		Platform: m.Platform.ValueString(), Hostname: m.Hostname.ValueString(), User: m.User.ValueString(),
		Channel: m.Channel.ValueString(), Network: m.Network.ValueString(), Address: m.Address.ValueString(),
		Gateway: m.Gateway.ValueString(), Address6: m.Address6.ValueString(), Gateway6: m.Gateway6.ValueString(),
		TuneProfile: m.TuneProfile.ValueString(), Timezone: m.Timezone.ValueString(), Device: m.Device.ValueString(), BaseURL: m.BaseURL.ValueString(),
		TLS: m.TLS.ValueString(), IPv6: m.IPv6.ValueBool(), StackIPv6: m.StackIPv6.ValueBoolPointer(), HTTPPort: m.HTTPPort.ValueInt64(), HTTPSPort: m.HTTPSPort.ValueInt64(),
		DNS: list(m.DNS), SSHAllow: list(m.SSHAllow),
		Hosts: stringMap(ctx, m.AddHosts, diags), Interfaces: stringMap(ctx, m.Interfaces, diags),
		Domains: stringMap(ctx, m.Domains, diags), Inputs: stringMap(ctx, m.Inputs, diags),
		SSHPublicKey: m.SSHPublicKey.ValueString(),
		Registry:     r.data.Registry, RegistryCA: r.data.RegistryCA,
		AwaitSecrets: m.AwaitSecrets.ValueBool(), DiskDir: m.DiskDir.ValueString(),
	}
}

// Read keeps state — a seed is generated once, and nothing remote holds it — but ctl_path, which
// names this machine's program (localCtl).
func (r *seedResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m seedModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if ctl := r.localCtl(ctx, &m, &resp.Diagnostics); !ctl.Equal(m.CtlPath) {
		m.CtlPath = ctl
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

// localCtl is the ctl_path of m on this machine: the one m names when it is the program this
// machine's cache keeps for m's installer (its checksum checked, no registry read); else that
// program fetched into this machine's cache as a create fetches it (checked against the trust) —
// m naming another machine's cache, a program gone, or none. m's own, with a warning, when it
// cannot be fetched or kept; m's own, silently, when the provider is not configured, and on a
// machine without a cache when m names a program that is there or none.
func (r *seedResource) localCtl(ctx context.Context, m *seedModel, diags *diag.Diagnostics) types.String {
	recorded := m.CtlPath
	if r.data == nil || !known(m.Installer) {
		return recorded
	}
	ref := m.Installer.ValueString()
	src := r.data.source()
	if p, ok := src.Kept(r.data, ref); ok && known(recorded) && p == recorded.ValueString() {
		return recorded
	}
	gone := func(why string) types.String {
		title, what := "ctl_path is not on this machine", "is not on this machine"
		switch {
		case !known(recorded):
			what = "is not kept"
		case regularFile(recorded.ValueString()) && filepath.Dir(recorded.ValueString()) == cacheEntry(r.data, ref):
			title, what = "ctl_path is not this machine's kept installer", "fails its check in this machine's cache"
		case regularFile(recorded.ValueString()):
			title, what = "ctl_path is not this machine's kept installer", "is not the one this machine's cache keeps for it"
		}
		diags.AddWarning(title,
			fmt.Sprintf("The installer for this seed (ctl_path %s) %s, and could not be fetched into this machine's cache: %s. A root's steps running it fail until it is there.", recorded.String(), what, why))
		return recorded
	}
	if r.data.CacheDir == "" {
		if !known(recorded) || regularFile(recorded.ValueString()) {
			return recorded
		}
		return gone("this machine has no cache directory")
	}
	ctx, cancel := context.WithTimeout(ctx, seedTimeout)
	defer cancel()
	work, err := r.data.runDir("stowage-seed-")
	if err != nil {
		return gone(err.Error())
	}
	defer os.RemoveAll(work)
	prog, err := src.Program(ctx, r.data, Want{Ref: ref, Configured: []string{ref}}, work)
	switch {
	case err != nil:
		return gone(err.Error())
	case prog.Kept == "":
		return gone("this machine's cache could not keep it")
	}
	return types.StringValue(prog.Kept)
}

// regularFile is whether p is a regular file on this machine.
func regularFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// ModifyPlan warns, at a create's plan, that without the provider's public_keys the installer is
// trusted by its digest alone. At a plan keeping the seed, it plans ctl_path as this machine's
// (localCtl), so that a plan without a refresh (-refresh=false) names this machine's program too:
// an in-place update, which Update records. A destroy, or a replacement for a changed argument,
// fetches nothing.
func (r *seedResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	if req.State.Raw.IsNull() {
		digestTrustWarning(r.data, &resp.Diagnostics)
		return
	}
	if changesAnArgument(req.State.Raw, req.Plan.Raw, &resp.Diagnostics) {
		return
	}
	var state, plan seedModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || plan.CtlPath.IsUnknown() {
		return
	}
	if ctl := r.localCtl(ctx, &state, &resp.Diagnostics); !ctl.Equal(plan.CtlPath) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("ctl_path"), ctl)...)
	}
}

// changesAnArgument is whether plan changes an argument of the seed, state's — a replacement, as
// every argument replaces it — rather than timeouts alone: its computed attributes are state's
// (UseStateForUnknown) in a plan keeping it.
func changesAnArgument(state, plan tftypes.Value, diags *diag.Diagnostics) bool {
	diffs, err := state.Diff(plan)
	if err != nil {
		diags.AddError("Comparing the plan with state", err.Error())
		return true
	}
	for _, d := range diffs {
		if steps := d.Path.Steps(); len(steps) > 0 && steps[0] != tftypes.AttributeName("timeouts") {
			return true
		}
	}
	return false
}

// Update is reached by a change of timeouts, and of ctl_path a plan names on this machine
// (ModifyPlan): every argument replaces the seed. The planned ctl_path is recorded; a program
// gone since the plan is fetched again, at that path when this machine's cache is the one it
// names.
func (r *seedResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state seedModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.Timeouts = plan.Timeouts
	if !plan.CtlPath.Equal(state.CtlPath) {
		state.CtlPath = plan.CtlPath
		if known(plan.CtlPath) && !regularFile(plan.CtlPath.ValueString()) {
			if ctl := r.localCtl(ctx, &plan, &resp.Diagnostics); !ctl.Equal(plan.CtlPath) {
				resp.Diagnostics.AddWarning("ctl_path is not on this machine",
					fmt.Sprintf("The installer the plan named (ctl_path %s) is gone, and this machine's cache keeps it at %s: run tofu apply on this machine again, which records that path.", plan.CtlPath.String(), ctl.String()))
			}
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Delete forgets the seed: it created nothing.
func (r *seedResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {}

// gibOrNull is a size the seed gives, null when it gives none (0: an installer that does not know
// the field; no image is 0 GiB).
func gibOrNull(n int64) types.Int64 {
	if n == 0 {
		return types.Int64Null()
	}
	return types.Int64Value(n)
}
