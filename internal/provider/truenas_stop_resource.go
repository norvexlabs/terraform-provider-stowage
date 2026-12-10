package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/norvexlabs/terraform-provider-stowage/internal/truenas"
)

// stopTimeout is the destroy's timeout when the timeouts block leaves it out.
const stopTimeout = 10 * time.Minute

// TrueNASDial connects to a TrueNAS host's API, logged in, reading its variables with getenv.
type TrueNASDial func(ctx context.Context, getenv func(string) string) (*truenas.Client, error)

// truenasFromEnv connects to the TrueNAS host getenv names: TRUENAS_ENDPOINT and TRUENAS_API_KEY,
// as truenas/truenas reads them, or TRUENAS_URL; the certificate checked as TRUENAS_CA_CERT or
// TRUENAS_INSECURE_SKIP_VERIFY says (this provider's own, as Stowage's).
func truenasFromEnv(ctx context.Context, getenv func(string) string) (*truenas.Client, error) {
	return truenas.FromEnv(ctx, getenv)
}

type truenasStopModel struct {
	ID       types.String   `tfsdk:"id"`
	VMID     types.Int64    `tfsdk:"vm_id"`
	Timeouts timeouts.Value `tfsdk:"timeouts"`
}

// truenasStopResource stops a TrueNAS VM when it is destroyed, before the VM's devices are deleted:
// TrueNAS refuses to delete a running VM's device, and truenas/truenas's truenas_vm_power leaves
// the VM running when it is destroyed. Its create, read and update reach nothing.
type truenasStopResource struct{ data *Data }

var (
	_ resource.Resource                   = (*truenasStopResource)(nil)
	_ resource.ResourceWithConfigure      = (*truenasStopResource)(nil)
	_ resource.ResourceWithValidateConfig = (*truenasStopResource)(nil)
)

func newTrueNASStopResource() resource.Resource { return &truenasStopResource{} }

func (r *truenasStopResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_truenas_vm_stop"
}

func (r *truenasStopResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *truenasStopResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Stops a TrueNAS VM when this resource is destroyed, before the VM's devices are deleted: TrueNAS refuses to delete a running VM's device, and `truenas/truenas`'s `truenas_vm_power` leaves the VM running when it is destroyed. The provider does it through TrueNAS's API (JSON-RPC over a WebSocket, `/api/current`), the host and its API key read from `TRUENAS_ENDPOINT` and `TRUENAS_API_KEY` as `truenas/truenas` reads them (or `TRUENAS_URL`), the certificate checked as `TRUENAS_CA_CERT` or `TRUENAS_INSECURE_SKIP_VERIFY` says, at the destroy alone: the create, a refresh and an update reach nothing. No installer, no release and no SSH to the guest take part. Make it depend on the VM's devices, so that a destroy runs it before them.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true,
				MarkdownDescription: "The VM's id (`vm_id`).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"vm_id": schema.Int64Attribute{Required: true,
				MarkdownDescription: "The VM's id on TrueNAS: `truenas_vm`'s `id`, a number past zero. A change replaces the resource: the VM it named is stopped first.",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
				Validators:          []validator.Int64{int64validator.AtLeast(1)}},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Delete: true}),
		},
	}
}

// ValidateConfig refuses a delete timeout not past zero.
func (r *truenasStopResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m truenasStopModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !known(m.Timeouts) {
		return
	}
	v, ok := m.Timeouts.Attributes()["delete"].(types.String)
	if !ok || !known(v) {
		return
	}
	if t, err := time.ParseDuration(v.ValueString()); err == nil && t <= 0 {
		resp.Diagnostics.AddAttributeError(path.Root("timeouts").AtName("delete"), "timeouts.delete is not past zero",
			fmt.Sprintf("%s: give a duration past zero, such as 15m, or leave it out (%s).", t, stopTimeout))
	}
}

func (r *truenasStopResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m truenasStopModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.ID = types.StringValue(strconv.FormatInt(m.VMID.ValueInt64(), 10))
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Read keeps the state as it is: the resource holds nothing TrueNAS gives.
func (r *truenasStopResource) Read(context.Context, resource.ReadRequest, *resource.ReadResponse) {}

// Update records the timeouts, the one change that is no replacement.
func (r *truenasStopResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, prior truenasStopModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.ID = prior.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Delete stops the VM (truenas.Client.Stop): a VM stopped or gone already is left as it is. A
// failure keeps the resource, so the destroy stops before the VM's devices and runs it again.
func (r *truenasStopResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m truenasStopModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, diags := m.Timeouts.Delete(ctx, stopTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := m.VMID.ValueInt64()
	what := fmt.Sprintf("Stopping TrueNAS VM %d", id)
	if r.data == nil || r.data.TrueNAS == nil {
		resp.Diagnostics.AddError("The provider is not configured", "stowage_truenas_vm_stop needs the provider's configuration.")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	api, err := r.data.TrueNAS(ctx, os.Getenv)
	if err != nil {
		// A host that never answers ends at the timeout: the variables may name the wrong one.
		err = fmt.Errorf("%w: the VM's devices cannot be deleted while it runs; %s", err, dialFix)
		resp.Diagnostics.AddError(what, stopCutOff(ctx, err, timeout).Error())
		return
	}
	defer api.Close()
	if err := api.Stop(ctx, id); err != nil {
		var still *truenas.NotStoppedError
		if !errors.As(err, &still) && ctx.Err() == nil {
			err = fmt.Errorf("%w: %s", err, stopFix)
		}
		resp.Diagnostics.AddError(what, stopCutOff(ctx, err, timeout).Error())
	}
}

// dialFix is the way out of a connection that failed: the variables, read at each run, so it
// works whether the stop runs in a destroy or in an apply that replaces the resource.
const dialFix = "check the TrueNAS host and its API key in TRUENAS_ENDPOINT (as truenas/truenas reads it) or TRUENAS_URL and TRUENAS_API_KEY, " +
	"and for its certificate TRUENAS_CA_CERT (its CA) or TRUENAS_INSECURE_SKIP_VERIFY=1 (this provider's: truenas/truenas's insecure is not read); " +
	"then run the apply or destroy again"

// stopFix is the way out of a call TrueNAS refused or a connection lost during the stop.
const stopFix = "check the API key's rights (vm.query, core.get_jobs, vm.stop, vm.poweroff) and the connection, or stop the VM on TrueNAS; then run the apply or destroy again"

// stopCutOff is err, naming the timeout when it is what ended the run: a run again waits anew (a
// VM that stopped meanwhile is left as it is).
func stopCutOff(ctx context.Context, err error, timeout time.Duration) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w (the timeout, %s, ran out: stop the VM on TrueNAS, then run the apply or destroy again; for a destroy, a timeouts.delete longer than the VM's shutdown_timeout on TrueNAS counts once a tofu apply has recorded it)", err, timeout)
	}
	return err
}
