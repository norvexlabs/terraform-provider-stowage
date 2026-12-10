package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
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

	"github.com/norvexlabs/terraform-provider-stowage/internal/vsphere"
)

// powerTimeout is an operation's timeout when the timeouts block leaves it out; it bounds the
// guest's shutdown (shutdown_timeout) too.
const powerTimeout = 10 * time.Minute

// powerShutdownDefault is shutdown_timeout when left out.
const powerShutdownDefault = "5m"

// offMargin is how much longer than shutdown_timeout an off's timeout must be: the login, the VM's
// check and the forced power-off fit in it.
const offMargin = time.Minute

// maxDuration is the longest duration a timeout or shutdown_timeout can be.
const maxDuration = time.Duration(math.MaxInt64)

// powerPlatforms are the platforms stowage_vm_power takes.
var powerPlatforms = []string{"vmware"}

// VSphereLogin opens a session with a vCenter.
type VSphereLogin func(context.Context) (*vsphere.Client, error)

// vsphereFromEnv logs in to the vCenter the environment names, as vmware/vsphere reads it
// (VSPHERE_SERVER, VSPHERE_USER, VSPHERE_PASSWORD, VSPHERE_ALLOW_UNVERIFIED_SSL).
func vsphereFromEnv(ctx context.Context) (*vsphere.Client, error) {
	s, err := vsphere.FromEnv(os.Getenv)
	if err != nil {
		return nil, fmt.Errorf("%w: set %s, %s and %s (and %s for a certificate not checked) as for vmware/vsphere",
			err, vsphere.ServerVar, vsphere.UserVar, vsphere.PasswordVar, vsphere.InsecureVar)
	}
	return s.Login(ctx)
}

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

// vmPowerResource is a VM's power, on or off, kept through vCenter's API by the provider itself:
// for a platform whose own provider cannot power a VM off. It needs no installer and no release.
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
		MarkdownDescription: "A VM's power, on or off, kept by the provider through vCenter's API (the vSphere Automation API, vCenter 7.0 Update 2 or later), the vCenter and its account read from the `VSPHERE_*` variables as `vmware/vsphere` reads them: for a platform whose own provider cannot power a VM off. `vmware` alone: `vmware/vsphere`'s `vsphere_virtual_machine` keeps its VM on. No installer, no release and no SSH to the guest take part.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true,
				MarkdownDescription: "The VM's moid (`vm`).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"ctl_path": schema.StringAttribute{Optional: true,
				DeprecationMessage:  "ctl_path is ignored: the provider powers the VM itself. Remove it.",
				MarkdownDescription: "Ignored, and deprecated: the provider powers the VM itself, with no installer. A change of it alone changes nothing on the VM. Remove it."},
			"platform": schema.StringAttribute{Required: true, PlanModifiers: replace,
				MarkdownDescription: "The VM's platform: `vmware` (vSphere, through vCenter), the one taken. A change replaces the resource.",
				Validators:          []validator.String{stringvalidator.OneOf(powerPlatforms...)}},
			"vm": schema.StringAttribute{Required: true, PlanModifiers: replace,
				MarkdownDescription: "The VM's managed object id, `vm-<number>`: `vsphere_virtual_machine`'s `moid`. Another form is refused at validation once known. A change replaces the resource."},
			"vm_uuid": schema.StringAttribute{Required: true, PlanModifiers: replace,
				MarkdownDescription: "The VM's BIOS UUID, 8-4-4-4-12 hexadecimal digits in any case: `vsphere_virtual_machine`'s `id`. The provider acts on the VM `vm` names only when its BIOS UUID is this one: a VM removed, or a moid that now names another VM, is never powered on or off. Another form is refused at validation once known. A change replaces the resource."},
			"power": schema.StringAttribute{Required: true,
				MarkdownDescription: "`on` or `off`. A change is an update in place: `on` starts a VM that is off and resumes one suspended; `off` gives a running VM's guest `shutdown_timeout` to shut down, and forces the VM off when that time runs out (`force_off`), a suspended VM at once. Give `stowage_vm_install`'s `power` this value (`stowage_vm_power.<name>.power`), and make the install depend on this resource.",
				Validators:          []validator.String{stringvalidator.OneOf("on", "off")}},
			"shutdown_timeout": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(powerShutdownDefault),
				MarkdownDescription: "How long a running VM's guest is given to shut down at `off`: it is asked once its VMware Tools take the request (a guest still booting is asked when its Tools are up; one shutting down already is waited for, not asked again); still on when the time runs out — the guest never took the shutdown, or did not end it — the VM is forced off (`force_off`). A Go duration past zero (`90s`, `5m`, `1h`), default `5m`. The create and update timeouts (`timeouts`, default `10m`), which bound the whole operation, must each be at least `1m` longer (the login, the VM's check and the forced power-off fit in that minute): checked at validation once the values are known (values not known until the apply are checked by the apply's validation, before anything runs)."},
			"force_off": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				MarkdownDescription: "Whether `off` forces the VM off (as by its power button held) when `shutdown_timeout` runs out with the guest still on (it never took the shutdown, or did not end it), and a suspended VM at once (default `true`, with a warning when this run forced it). `false` fails the apply instead, the VM left as it is: power it off in vSphere, or apply again with `true`."},
			"power_state": schema.StringAttribute{Computed: true,
				MarkdownDescription: "The VM's power state as last read: `on`, `off` or `suspended`. A plan with `power` known plans it as `power`, so a plan changing `power` alone has nothing unknown; a refresh reading another state than `power` (the VM powered on or off outside OpenTofu) plans the update that brings it back."},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Read: true, Update: true}),
		},
	}
}

// ValidateConfig refuses a vm or vm_uuid not in its form, a timeout not past zero, a
// shutdown_timeout that is no duration past zero, and one (powerShutdownDefault when left out) a
// create or update timeout does not exceed by offMargin: the off it bounds could end before the VM
// is forced off. A value not known yet (a variable at validate, another resource's) is skipped:
// OpenTofu validates the configuration again, known, at the apply's plan.
func (r *vmPowerResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m vmPowerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if known(m.VM) {
		if err := vsphere.CheckVM(m.VM.ValueString(), powerCheckUUID); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("vm"), "vm is not a VM's managed object id", err.Error())
		}
	}
	if known(m.VMUUID) {
		if err := vsphere.CheckVM(powerCheckVM, m.VMUUID.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("vm_uuid"), "vm_uuid is not a BIOS UUID", err.Error())
		}
	}
	positive := map[string]bool{}
	for _, op := range []string{"create", "read", "update"} {
		t, ok := knownTimeout(m.Timeouts, op)
		positive[op] = ok && t > 0
		if ok && t <= 0 {
			resp.Diagnostics.AddAttributeError(path.Root("timeouts").AtName(op), "timeouts."+op+" is not past zero",
				fmt.Sprintf("%s: give a duration past zero, such as 15m, or leave it out (%s).", t, powerTimeout))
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
	if d <= maxDuration-offMargin {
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

// powerCheckVM and powerCheckUUID stand for the other half of vsphere.CheckVM's pair when
// ValidateConfig checks one alone.
const (
	powerCheckVM   = "vm-1"
	powerCheckUUID = "00000000-0000-0000-0000-000000000000"
)

// session opens a session with the vCenter, bounded by timeout: the client and the context its
// calls run under, with what ends both; nil on an error added to diags.
func (r *vmPowerResource) session(ctx context.Context, timeout time.Duration, what string, diags *diag.Diagnostics) (*vsphere.Client, context.Context, func()) {
	if r.data == nil || r.data.VSphere == nil {
		diags.AddError("The provider is not configured", "stowage_vm_power needs the provider's configuration.")
		return nil, nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	api, err := r.data.VSphere(ctx)
	if err != nil {
		cancel()
		diags.AddError(what, cutOff(ctx, err, timeout).Error())
		return nil, nil, nil
	}
	return api, ctx, func() { api.Close(); cancel() }
}

// cutOff is err, naming the timeout when it is what ended the run.
func cutOff(ctx context.Context, err error, timeout time.Duration) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w (the timeout, %s, ran out: apply again, or give a longer one in timeouts)", err, timeout)
	}
	return err
}

// apply powers the VM as m says and records the state it is left in: the one asked, as the
// action's wait reads it.
func (r *vmPowerResource) apply(ctx context.Context, m *vmPowerModel, timeout time.Duration, diags *diag.Diagnostics) {
	power := m.Power.ValueString()
	what := "Powering the VM " + power
	api, ctx, done := r.session(ctx, timeout, what, diags)
	if api == nil {
		return
	}
	defer done()
	moid, uuid := m.VM.ValueString(), m.VMUUID.ValueString()
	var err error
	var forced bool
	var log bytes.Buffer
	switch power {
	case "on":
		err = api.On(ctx, moid, uuid)
	default:
		var wait time.Duration
		if wait, err = time.ParseDuration(m.ShutdownTimeout.ValueString()); err == nil {
			forced, err = api.Off(ctx, moid, uuid, wait, m.ForceOff.IsNull() || m.ForceOff.ValueBool(), &log)
		}
	}
	if errors.Is(err, vsphere.ErrGone) {
		diags.AddError(what, fmt.Sprintf("%v: make the VM again, or give vm the moid the vCenter now gives the VM of BIOS UUID %s (vsphere_virtual_machine reads it again at a refresh).", err, uuid))
		return
	}
	if err != nil {
		diags.AddError(what, fmt.Sprintf("%s (%s): %v", moid, uuid, cutOff(ctx, err, timeout)))
		return
	}
	if forced {
		detail := fmt.Sprintf("This run forced %s off: its guest was still on when shutdown_timeout %s ran out (it never took the shutdown, or did not end it), or the VM was suspended. Set force_off = false to fail instead.", moid, m.ShutdownTimeout.ValueString())
		if l := strings.TrimSpace(log.String()); l != "" {
			detail += "\n" + l
		}
		diags.AddWarning("The VM was forced off", detail)
	}
	m.PowerState = types.StringValue(power)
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

// Read reads the VM's power state into power_state; a VM gone (its moid names no VM of its BIOS
// UUID) removes the resource.
func (r *vmPowerResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m vmPowerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, diags := m.Timeouts.Read(ctx, powerTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	const what = "Reading the VM's power state"
	api, ctx, done := r.session(ctx, timeout, what, &resp.Diagnostics)
	if api == nil {
		return
	}
	defer done()
	s, err := api.Read(ctx, m.VM.ValueString(), m.VMUUID.ValueString())
	switch {
	case errors.Is(err, vsphere.ErrGone):
		resp.State.RemoveResource(ctx)
		return
	case err != nil:
		resp.Diagnostics.AddError(what, fmt.Sprintf("%s (%s): %v", m.VM.ValueString(), m.VMUUID.ValueString(), cutOff(ctx, err, timeout)))
		return
	}
	m.PowerState = types.StringValue(s)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Update powers the VM when power changes or the state's power_state is not power (a refresh read
// it changed outside OpenTofu, or none read it): a VM in that state already is left as it is. A
// plan changing the rest alone (ctl_path, shutdown_timeout, force_off, timeouts) records it and
// reaches no vCenter.
func (r *vmPowerResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, prior vmPowerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if m.Power.Equal(prior.Power) && prior.PowerState.Equal(m.Power) {
		m.PowerState = prior.PowerState
		m.ID = prior.ID
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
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

// Delete forgets the resource and reaches no vCenter: the VM is left in its power state (the VM's
// own resource's destroy powers it off).
func (r *vmPowerResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {}
