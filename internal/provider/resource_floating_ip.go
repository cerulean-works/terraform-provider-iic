package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cerulean-works/terraform-provider-iic/internal/client"
)

var (
	_ resource.ResourceWithConfigure   = (*floatingIPResource)(nil)
	_ resource.ResourceWithImportState = (*floatingIPResource)(nil)
)

// NewFloatingIPResource is iic_floating_ip.
func NewFloatingIPResource() resource.Resource { return &floatingIPResource{} }

type floatingIPResource struct{ data *ProviderData }

type floatingIPModel struct {
	ID          types.String   `tfsdk:"id"`
	Name        types.String   `tfsdk:"name"`
	Description types.String   `tfsdk:"description"`
	Address     types.String   `tfsdk:"address"`
	Status      types.String   `tfsdk:"status"`
	Reserved    types.Bool     `tfsdk:"reserved"`
	ExtnetID    types.String   `tfsdk:"extnet_id"`
	Timeouts    timeouts.Value `tfsdk:"timeouts"`
}

func (r *floatingIPResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_floating_ip"
}

func (r *floatingIPResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		Description: "A floating (public) IP allocated to the project. Associate it with a server using " +
			"iic_floating_ip_association. The project quota is small (10), so allocate sparingly. " +
			"A new floating IP is usable at once when the API key belongs to a tenant admin; otherwise the " +
			"allocation waits for tenant-admin approval and create fails at its timeout with a message saying so.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Floating IP ID.", PlanModifiers: keep},
			"name": schema.StringAttribute{
				Required: true,
				Description: "Name. Required so that floating IPs created by this provider are recognisable (floating IPs allocated elsewhere " +
					"have empty names); when managed_name_prefixes is set it must start with one of them. Changed in place.",
			},
			"description": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString(""),
				Description: "Description. Changed in place.",
			},
			"address":   schema.StringAttribute{Computed: true, Description: "The public IPv4 address.", PlanModifiers: keep},
			"extnet_id": schema.StringAttribute{Computed: true, Description: "External network the address comes from.", PlanModifiers: keep},
			"status": schema.StringAttribute{
				Computed:    true,
				Description: "DOWN while unassociated, ACTIVE while associated with a server.",
			},
			"reserved": schema.BoolAttribute{
				Computed: true,
				Description: "Whether the address stays allocated to the project when it is not associated. " +
					"Allocated floating IPs are always reserved; the API refuses to unreserve an unused one, and an " +
					"unreserved one could be released with its server, so this provider does not change it.",
			},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
		},
	}
}

func (r *floatingIPResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (m *floatingIPModel) fill(f *client.FloatingIP) {
	m.ID = types.StringValue(f.ID)
	m.Name = types.StringValue(f.Name)
	m.Description = types.StringValue(f.Description)
	m.Address = types.StringValue(f.Address)
	m.Status = types.StringValue(f.Status)
	m.Reserved = types.BoolValue(f.Reserved)
	m.ExtnetID = types.StringValue(f.ExtnetID)
}

// fipAwaitingApproval reports whether a floating IP has not been approved
// yet. Live (2026-12-19) a new IP came back approved at once (approvedAt set,
// status DOWN); a tenant member's request presumably has no approvedAt and a
// pending-like status.
func fipAwaitingApproval(f *client.FloatingIP) bool {
	s := strings.ToUpper(f.Status)
	if strings.Contains(s, "PEND") || strings.Contains(s, "REVIEW") || strings.Contains(s, "APPROV") {
		return true
	}
	return f.ApprovedAt == "" && s != "ACTIVE" && s != "DOWN"
}

func fipRejected(f *client.FloatingIP) bool {
	s := strings.ToUpper(f.Status)
	return strings.Contains(s, "REJECT") || s == "ERROR"
}

func (r *floatingIPResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var plan floatingIPModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.data.Guard.CheckCreate("floating IP", plan.Name.ValueString()); err != nil {
		resp.Diagnostics.AddError("Refusing to create floating IP", err.Error())
		return
	}
	d, diags := plan.Timeouts.Create(ctx, 5*time.Minute)
	resp.Diagnostics.Append(diags...)
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	f, err := r.data.Client.CreateFloatingIP(ctx, client.FloatingIPCreateInput{
		Name:        plan.Name.ValueString(),
		Description: plan.Description.ValueString(),
	})
	if err != nil {
		resp.Diagnostics.AddError("Creating floating IP failed", err.Error())
		return
	}
	if f.ID == "" {
		resp.Diagnostics.AddError("Creating floating IP failed", "the API answered without an ID")
		return
	}
	// Track the allocation before waiting, so a failed wait cannot leak it.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), f.ID)...)

	last := f
	err = r.data.Client.WaitFor(ctx, "floating IP "+f.ID+" to be approved", func(ctx context.Context) (bool, error) {
		cur, err := r.data.Client.GetFloatingIP(ctx, f.ID)
		if err != nil {
			return false, err
		}
		last = cur
		if fipRejected(cur) {
			return false, fmt.Errorf("floating IP %s (%s) was rejected: status %s %s", cur.ID, cur.Address, cur.Status, cur.StatusReason)
		}
		return !fipAwaitingApproval(cur), nil
	})
	if err != nil {
		msg := err.Error()
		if fipAwaitingApproval(last) {
			msg += fmt.Sprintf("\n\nThe floating IP %s is still waiting for approval (status %q). A tenant admin must approve it "+
				"(POST /floatingips/%s/approve); this API key cannot. It is in state and tainted: the next apply releases it and asks again.",
				last.ID, last.Status, last.ID)
		}
		resp.Diagnostics.AddError("Floating IP not usable", msg)
		return
	}
	plan.fill(last)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *floatingIPResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state floatingIPModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	f, err := r.data.Client.GetFloatingIP(ctx, state.ID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading floating IP failed", err.Error())
		return
	}
	state.fill(f)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *floatingIPResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var plan, state floatingIPModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, diags := plan.Timeouts.Update(ctx, 5*time.Minute)
	resp.Diagnostics.Append(diags...)
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	id := state.ID.ValueString()
	live, err := r.data.Client.GetFloatingIP(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Reading floating IP failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckModify("floating IP", id, live.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to modify floating IP", err.Error())
		return
	}
	name, desc := plan.Name.ValueString(), plan.Description.ValueString()
	if name != live.Name {
		if err := r.data.Guard.CheckRename("floating IP", id, name); err != nil {
			resp.Diagnostics.AddError("Refusing to rename floating IP", err.Error())
			return
		}
	}
	f := live
	if name != live.Name || desc != live.Description {
		f, err = r.data.Client.UpdateFloatingIP(ctx, id, client.FloatingIPUpdateInput{Name: &name, Description: &desc})
		if err != nil {
			resp.Diagnostics.AddError("Updating floating IP failed", err.Error())
			return
		}
	}
	plan.fill(f)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *floatingIPResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state floatingIPModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, diags := state.Timeouts.Delete(ctx, 5*time.Minute)
	resp.Diagnostics.Append(diags...)
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	id := state.ID.ValueString()
	live, err := r.data.Client.GetFloatingIP(ctx, id)
	if client.IsNotFound(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading floating IP failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckModify("floating IP", id, live.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to release floating IP", err.Error())
		return
	}
	if err := r.data.Client.DeleteFloatingIP(ctx, id); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Releasing floating IP failed", err.Error())
		return
	}
	err = r.data.Client.WaitFor(ctx, "floating IP "+id+" to be released", func(ctx context.Context) (bool, error) {
		_, err := r.data.Client.GetFloatingIP(ctx, id)
		if client.IsNotFound(err) {
			return true, nil
		}
		return false, err
	})
	if err != nil {
		resp.Diagnostics.AddError("Releasing floating IP failed", err.Error())
	}
}

func (r *floatingIPResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	f, err := r.data.Client.GetFloatingIP(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Reading floating IP failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckImport("floating IP", req.ID, f.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to import floating IP", err.Error())
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

var _ resource.ResourceWithModifyPlan = (*floatingIPResource)(nil)

// ModifyPlan applies the ownership guard at plan time (see planNameGuard).
func (r *floatingIPResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	planNameGuard(ctx, r.data, "floating IP", req, resp)
}
