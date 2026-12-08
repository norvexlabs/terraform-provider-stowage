package provider

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/norvexlabs/terraform-provider-stowage/internal/installer"
)

// powerTimeout is a run's --timeout when the timeouts block leaves the operation's out: the
// installer's own default, which bounds the guest's shutdown (shutdown_timeout) too.
const powerTimeout = 10 * time.Minute

// powerShutdownDefault is shutdown_timeout when left out.
const powerShutdownDefault = "5m"

// offMargin is how much longer than shutdown_timeout an off's --timeout must be: the installer
// refuses less (its login, its check and the forced power-off fit in it).
const offMargin = time.Minute

// maxTimeout is the longest timeout taken: the provider waits powerGrace past it, which must not
// wrap around.
const maxTimeout = time.Duration(math.MaxInt64) - powerGrace

// powerGrace is how much longer than --timeout the provider waits for a run: the installer's own
// timeout ends it first, with its message.
const powerGrace = 30 * time.Second

// powerPlatforms are the platforms stowage_vm_power takes.
var powerPlatforms = []string{"vmware"}

type vmPowerModel struct {
	ID              types.String   `tfsdk:"id"`
	CtlPath         types.String   `tfsdk:"ctl_path"`
	Platform        types.String   `tfsdk:"platform"`
	VM              types.String   `tfsdk:"vm"`
	VMUUID          types.String   `tfsdk:"vm_uuid"`
	Power           types.String   `tfsdk:"power"`
	ShutdownTimeout types.String   `tfsdk:"shutdown_timeout"`
	ForceOff        types.Bool     `tfsdk:"force_off"`
	PowerState      types.String   `tfsdk:"power_state"`
	Timeouts        timeouts.Value `tfsdk:"timeouts"`
}

// vmPowerResource is a VM's power, on or off, through the release's installer on this machine
// (`vm vsphere power`): for a platform whose own provider cannot power a VM off.
type vmPowerResource struct{ data *Data }

var (
	_ resource.Resource                   = (*vmPowerResource)(nil)
	_ resource.ResourceWithConfigure      = (*vmPowerResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*vmPowerResource)(nil)
	_ resource.ResourceWithValidateConfig = (*vmPowerResource)(nil)
)

func newVMPowerResource() resource.Resource { return &vmPowerResource{} }

func (r *vmPowerResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vm_power"
}

func (r *vmPowerResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *vmPowerResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A VM's power, on or off, kept by the release's installer on the machine running OpenTofu (`<short_name>-stow vm vsphere power`, the program `stowage_vm_seed`'s `ctl_path` names): for a platform whose own provider cannot power a VM off. `vmware` alone: `vmware/vsphere`'s `vsphere_virtual_machine` keeps its VM on. Needs an installer of a release built by Stowage 0.61.0 or later.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true,
				MarkdownDescription: "The VM's moid (`vm`).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"ctl_path": schema.StringAttribute{Required: true,
				MarkdownDescription: "The installer run on this machine: an installer of a release built by Stowage 0.61.0 or later, which has `vm vsphere power` (any release's: the command does not depend on the release). Usually `stowage_vm_seed`'s `ctl_path` — null when the provider has no user cache directory to keep it in, which this required attribute then refuses: set `XDG_CACHE_HOME` or `HOME`. A seed is made once and keeps its first release's installer: for a VM seeded from a release built before Stowage 0.61.0, give the `ctl_path` of a newer release's `stowage_vm_seed`, or a path of your own. A change is an update in place (the seed's `ctl_path` names each machine's own cache), which runs the power command with the new program",
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)}},
			"platform": schema.StringAttribute{Required: true, PlanModifiers: replace,
				MarkdownDescription: "The VM's platform: `vmware` (vSphere, through vCenter), the one taken. A change replaces the resource.",
				Validators:          []validator.String{stringvalidator.OneOf(powerPlatforms...)}},
			"vm": schema.StringAttribute{Required: true, PlanModifiers: replace,
				MarkdownDescription: "The VM's managed object id, `vm-<number>`: `vsphere_virtual_machine`'s `moid`. Its form is the installer's to check: another is refused at the apply (exit 3), naming it. A change replaces the resource."},
			"vm_uuid": schema.StringAttribute{Required: true, PlanModifiers: replace,
				MarkdownDescription: "The VM's BIOS UUID, 8-4-4-4-12 hexadecimal digits in any case: `vsphere_virtual_machine`'s `id`. The installer acts on the VM `vm` names only when its BIOS UUID is this one: a VM removed, or a moid that now names another VM, is never powered on or off. Its form is the installer's to check: another is refused at the apply (exit 3), naming it. A change replaces the resource."},
			"power": schema.StringAttribute{Required: true,
				MarkdownDescription: "`on` or `off`. A change is an update in place: `on` starts a VM that is off and resumes one suspended; `off` gives a running VM's guest `shutdown_timeout` to shut down, and forces the VM off when that time runs out (`force_off`), a suspended VM at once. Give `stowage_vm_install`'s `power` this value (`stowage_vm_power.<name>.power`), and make the install depend on this resource.",
				Validators:          []validator.String{stringvalidator.OneOf("on", "off")}},
			"shutdown_timeout": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(powerShutdownDefault),
				MarkdownDescription: "How long a running VM's guest is given to shut down at `off`: it is asked once its VMware Tools take the request (a guest still booting is asked when its Tools are up; one shutting down already is waited for, not asked again); still on when the time runs out — the guest never took the shutdown, or did not end it — the VM is forced off (`force_off`). A Go duration past zero (`90s`, `5m`, `1h`), default `5m`; passed as `--shutdown-timeout`. The create and update timeouts (`timeouts`, default `10m`), which the provider passes as `--timeout`, must each be at least `1m` longer: a check of the provider's own command line (it passes `--timeout` itself), mirroring the installer's refusal of less so that a plan refuses what an apply would, made at validation once the values are known (values not known until the apply are checked by the apply's validation, before anything runs)."},
			"force_off": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				MarkdownDescription: "Whether `off` forces the VM off (as by its power button held) when `shutdown_timeout` runs out with the guest still on (it never took the shutdown, or did not end it), and a suspended VM at once (default `true`, with a warning when this run forced it). `false` (`--force=false`) fails the apply instead, the VM left as it is: power it off in vSphere, or apply again with `true`."},
			"power_state": schema.StringAttribute{Computed: true,
				MarkdownDescription: "The VM's power state as last read: `on`, `off` or `suspended`. A plan with `power` known plans it as `power`, so a plan changing `power` alone has nothing unknown; a refresh reading another state than `power` (the VM powered on or off outside OpenTofu) plans the update that brings it back."},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Read: true, Update: true}),
		},
	}
}

// ValidateConfig refuses a timeout not past zero or past maxTimeout, a shutdown_timeout that is no
// duration past zero, and one (powerShutdownDefault when left out) a create or update timeout does
// not exceed by offMargin. That last is about the provider's own command line — it passes
// --timeout itself — and mirrors the installer's refusal of it, so a plan refuses what an apply
// would: the provider's own
// check of the --timeout it passes. A value not known yet (a variable at validate, another
// resource's) is skipped: OpenTofu validates the configuration again, known, at the apply's plan.
func (r *vmPowerResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m vmPowerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	positive := map[string]bool{}
	for _, op := range []string{"create", "read", "update"} {
		t, ok := knownTimeout(m.Timeouts, op)
		positive[op] = ok && t > 0 && t <= maxTimeout
		switch {
		case ok && t <= 0:
			resp.Diagnostics.AddAttributeError(path.Root("timeouts").AtName(op), "timeouts."+op+" is not past zero",
				fmt.Sprintf("%s: give a duration past zero, such as 15m, or leave it out (%s).", t, powerTimeout))
		case ok && t > maxTimeout:
			resp.Diagnostics.AddAttributeError(path.Root("timeouts").AtName(op), "timeouts."+op+" is too long",
				fmt.Sprintf("%s: give %s or less (the provider waits %s past it), such as 15m, or leave it out (%s).", t, maxTimeout, powerGrace, powerTimeout))
		}
	}
	// Left out, shutdown_timeout is its default (which the plan alone sets).
	s := powerShutdownDefault
	switch {
	case m.ShutdownTimeout.IsUnknown():
		return
	case !m.ShutdownTimeout.IsNull():
		s = m.ShutdownTimeout.ValueString()
	}
	d, err := time.ParseDuration(s)
	switch {
	case err != nil:
		resp.Diagnostics.AddAttributeError(path.Root("shutdown_timeout"), "shutdown_timeout is not a duration",
			fmt.Sprintf("%q: give a Go duration such as 90s, 5m or 1h (%v).", s, err))
	case d <= 0:
		resp.Diagnostics.AddAttributeError(path.Root("shutdown_timeout"), "shutdown_timeout is not past zero",
			fmt.Sprintf("%q: give a duration past zero, such as 90s, 5m or 1h.", s))
	default:
		for _, op := range []string{"create", "update"} {
			if !positive[op] {
				continue // refused above, or not known yet
			}
			// t-offMargin (t is past zero), never d+offMargin: a shutdown_timeout near the largest
			// duration does not wrap around.
			if t, _ := knownTimeout(m.Timeouts, op); t-offMargin < d {
				resp.Diagnostics.AddAttributeError(path.Root("shutdown_timeout"), "shutdown_timeout leaves no time to force the VM off",
					fmt.Sprintf("The %s timeout (timeouts.%s, default %s) is %s, and an off needs it at least %s longer than shutdown_timeout %q: %s.",
						op, op, powerTimeout, t, offMargin, s, marginFix(op, t, d)))
			}
		}
	}
}

// marginFix is the way out of an op timeout t that does not exceed shutdown_timeout d by
// offMargin: a longer timeout, when one can be; a shorter shutdown_timeout, when t leaves one past
// zero.
func marginFix(op string, t, d time.Duration) string {
	var fixes []string
	if d <= maxTimeout-offMargin {
		fixes = append(fixes, fmt.Sprintf("set timeouts.%s to %s or more", op, d+offMargin))
	}
	if t > offMargin {
		fixes = append(fixes, fmt.Sprintf("lower shutdown_timeout to %s or less", t-offMargin))
	}
	if len(fixes) == 0 {
		// Neither alone fits: a timeout of 1m or less, and a shutdown_timeout no timeout exceeds.
		fixes = append(fixes, fmt.Sprintf("lower shutdown_timeout and set timeouts.%s to at least %s more (shutdown_timeout %s and timeouts.%s %s, say)",
			op, offMargin, powerShutdownDefault, op, powerTimeout))
	}
	return strings.Join(fixes, ", or ")
}

// knownTimeout is the timeouts block's op timeout, powerTimeout when left out, and whether it is
// known: false when the block or the value is not known yet, or is no duration (the framework
// refuses that at the run).
func knownTimeout(t timeouts.Value, op string) (time.Duration, bool) {
	if t.IsUnknown() {
		return 0, false
	}
	if t.IsNull() {
		return powerTimeout, true
	}
	v, ok := t.Attributes()[op].(types.String)
	switch {
	case !ok || v.IsNull():
		return powerTimeout, true
	case v.IsUnknown():
		return 0, false
	}
	d, err := time.ParseDuration(v.ValueString())
	return d, err == nil
}

// ModifyPlan plans power_state as power, when power is known: what the apply leaves (a plan
// changing power alone, or bringing back a state read outside OpenTofu, has nothing unknown). An
// unknown power leaves it unknown.
func (r *vmPowerResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan vmPowerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if known(plan.Power) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("power_state"), plan.Power)...)
	}
}

// args is m's run: power ("" to read the state), with off's settings, bounded by timeout.
func (m *vmPowerModel) args(power string, timeout time.Duration) installer.VSphereArgs {
	return installer.VSphereArgs{Power: power, VM: m.VM.ValueString(), UUID: m.VMUUID.ValueString(),
		ShutdownTimeout: m.ShutdownTimeout.ValueString(), Force: m.ForceOff.IsNull() || m.ForceOff.ValueBool(), Timeout: timeout}
}

// run runs a with m's installer on this machine, its environment passed on whole (the vCenter's
// VSPHERE_* variables): the object, nil on an error added to diags.
func (r *vmPowerResource) run(ctx context.Context, m *vmPowerModel, a installer.VSphereArgs, diags *diag.Diagnostics) *installer.VSpherePower {
	if r.data == nil {
		diags.AddError("The provider is not configured", "stowage_vm_power needs the provider's configuration.")
		return nil
	}
	run, err := r.data.NewRunner(Connection{})
	if err != nil {
		diags.AddError("Running the installer here", err.Error())
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, a.Timeout+powerGrace)
	defer cancel()
	p, err := installer.RunVSpherePower(ctx, run, m.CtlPath.ValueString(), a)
	if err != nil {
		what := "Reading the VM's power state"
		if a.Power != "" {
			what = "Powering the VM " + a.Power
		}
		detail := fmt.Sprintf("%s (%s), with %s: %v", m.VM.ValueString(), m.VMUUID.ValueString(), m.CtlPath.ValueString(), err)
		if a.Power == "" && notRunnable(err) {
			detail += refreshFix
		}
		diags.AddError(what, detail)
		return nil
	}
	return p
}

// refreshFix is the way out of a refresh that cannot run state's ctl_path: the update the plan
// makes without a refresh runs the configuration's and records it.
const refreshFix = ". Set ctl_path to the installer (stowage_vm_seed's ctl_path) and apply with -refresh=false: the update runs it and records it."

// notRunnable is whether err is the program not starting: not executable (EACCES), not a program
// (ENOEXEC).
func notRunnable(err error) bool {
	return errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.ENOEXEC)
}

// apply powers the VM as m says and records the state it is left in: power_state must be power.
func (r *vmPowerResource) apply(ctx context.Context, m *vmPowerModel, timeout time.Duration, diags *diag.Diagnostics) {
	power := m.Power.ValueString()
	p := r.run(ctx, m, m.args(power, timeout), diags)
	if p == nil {
		return
	}
	if *p.Forced {
		detail := fmt.Sprintf("This run forced %s off: its guest was still on when shutdown_timeout %s ran out (it never took the shutdown, or did not end it), or the VM was suspended. Set force_off = false to fail instead.", m.VM.ValueString(), m.ShutdownTimeout.ValueString())
		if p.Log != "" {
			detail += "\n" + p.Log
		}
		diags.AddWarning("The VM was forced off", detail)
	}
	if p.PowerState != power {
		diags.AddError("The VM is not "+power,
			fmt.Sprintf("%s reads %s after power %s: apply again, or look at the VM in vSphere.", m.VM.ValueString(), p.PowerState, power))
		return
	}
	m.PowerState = types.StringValue(p.PowerState)
	m.ID = m.VM
}

func (r *vmPowerResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m vmPowerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, diags := m.Timeouts.Create(ctx, powerTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.apply(ctx, &m, timeout, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Read reads the VM's power state into power_state; a VM gone (absent) removes the resource. An
// installer state names that does not exist on this machine (the seed's ctl_path of another
// machine's cache) reads nothing, with a warning: the plan's ctl_path, this machine's, runs at the
// update; so does one this user cannot reach (another user's home) or whose path runs through a
// file. One that cannot be read otherwise, or is not a regular file, is an error naming the way
// out (the right ctl_path, applied without a refresh).
func (r *vmPowerResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m vmPowerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	switch fi, err := os.Stat(m.CtlPath.ValueString()); {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.ENOTDIR):
		// Another machine's path (its cache, under a home this user cannot enter): this one runs
		// the plan's.
		resp.Diagnostics.AddWarning("ctl_path is not this machine's installer",
			fmt.Sprintf("The installer state names (%s) cannot be run here (%v), so the power state of %s was not read: the plan's ctl_path (stowage_vm_seed's, of this machine) runs at the update, which records it.", m.CtlPath.ValueString(), err, m.VM.ValueString()))
		// Not read: power_state null, so the plan updates and the update runs the plan's ctl_path
		// (failing then if it cannot either), never hiding a state changed outside OpenTofu.
		m.PowerState = types.StringNull()
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		return
	case err != nil:
		resp.Diagnostics.AddAttributeError(path.Root("ctl_path"), "ctl_path cannot be read",
			fmt.Sprintf("%v: the power state of %s was not read%s", err, m.VM.ValueString(), refreshFix))
		return
	case !fi.Mode().IsRegular():
		what := "not a regular file"
		if fi.IsDir() {
			what = "a directory"
		}
		resp.Diagnostics.AddAttributeError(path.Root("ctl_path"), "ctl_path is not a program",
			fmt.Sprintf("%s is %s, not the installer%s", m.CtlPath.ValueString(), what, refreshFix))
		return
	}
	timeout, diags := m.Timeouts.Read(ctx, powerTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	p := r.run(ctx, &m, m.args("", timeout), &resp.Diagnostics)
	if p == nil {
		return
	}
	if p.PowerState == "absent" {
		resp.State.RemoveResource(ctx)
		return
	}
	m.PowerState = types.StringValue(p.PowerState)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Update runs the power command for the planned power whatever changed (power, ctl_path,
// shutdown_timeout, force_off, timeouts), never trusting state's power_state (a plan made with
// -refresh=false): a VM in that state already is left as it is.
func (r *vmPowerResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m vmPowerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, diags := m.Timeouts.Update(ctx, powerTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.apply(ctx, &m, timeout, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return // the response holds state as it was: the next plan plans the change again
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Delete forgets the resource and runs nothing: the VM is left in its power state (the VM's own
// resource's destroy powers it off).
func (r *vmPowerResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {}
