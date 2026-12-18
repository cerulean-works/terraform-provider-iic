package provider

import (
	"context"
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
	_ resource.ResourceWithConfigure   = (*securityGroupResource)(nil)
	_ resource.ResourceWithImportState = (*securityGroupResource)(nil)
)

// NewSecurityGroupResource is iic_security_group.
func NewSecurityGroupResource() resource.Resource { return &securityGroupResource{} }

type securityGroupResource struct{ data *ProviderData }

type securityGroupModel struct {
	ID          types.String   `tfsdk:"id"`
	Name        types.String   `tfsdk:"name"`
	Description types.String   `tfsdk:"description"`
	Timeouts    timeouts.Value `tfsdk:"timeouts"`
}

func (r *securityGroupResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_security_group"
}

func (r *securityGroupResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A security group. Rules are managed separately with iic_security_group_rule; this resource " +
			"never adds or removes rules. Note: the platform gives every new group two egress rules " +
			"(udp 67-68 to 0.0.0.0/0 for DHCP, tcp 80 to 169.254.169.254/32 for metadata) and NO general egress rule; " +
			"add an egress rule (protocol \"any\", 0.0.0.0/0) if the servers need outbound traffic.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Security group ID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Name; when managed_name_prefixes is set it must start with one of them. Changed in place.",
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(""),
				Description: "Description. Changed in place.",
			},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
		},
	}
}

func (r *securityGroupResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (m *securityGroupModel) fill(sg *client.SecurityGroup) {
	m.ID = types.StringValue(sg.ID)
	m.Name = types.StringValue(sg.Name)
	m.Description = types.StringValue(sg.Description)
}

func (r *securityGroupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var plan securityGroupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.data.Guard.CheckCreate("security group", plan.Name.ValueString()); err != nil {
		resp.Diagnostics.AddError("Refusing to create security group", err.Error())
		return
	}
	d, diags := plan.Timeouts.Create(ctx, 5*time.Minute)
	resp.Diagnostics.Append(diags...)
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	sg, err := r.data.Client.CreateSecurityGroup(ctx, client.SecurityGroupCreateInput{
		Name:        plan.Name.ValueString(),
		Description: plan.Description.ValueString(),
	})
	if err != nil {
		resp.Diagnostics.AddError("Creating security group failed", err.Error())
		return
	}
	plan.fill(sg)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *securityGroupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state securityGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	sg, err := r.data.Client.GetSecurityGroup(ctx, state.ID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading security group failed", err.Error())
		return
	}
	state.fill(sg)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *securityGroupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var plan, state securityGroupModel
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
	live, err := r.data.Client.GetSecurityGroup(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Reading security group failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckModify("security group", id, live.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to modify security group", err.Error())
		return
	}
	name, desc := plan.Name.ValueString(), plan.Description.ValueString()
	if name != live.Name {
		if err := r.data.Guard.CheckRename("security group", id, name); err != nil {
			resp.Diagnostics.AddError("Refusing to rename security group", err.Error())
			return
		}
	}
	sg := live
	if name != live.Name || desc != live.Description {
		sg, err = r.data.Client.UpdateSecurityGroup(ctx, id, client.NameDescriptionUpdate{Name: &name, Description: &desc})
		if err != nil {
			resp.Diagnostics.AddError("Updating security group failed", err.Error())
			return
		}
	}
	plan.fill(sg)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *securityGroupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state securityGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, diags := state.Timeouts.Delete(ctx, 5*time.Minute)
	resp.Diagnostics.Append(diags...)
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	id := state.ID.ValueString()
	live, err := r.data.Client.GetSecurityGroup(ctx, id)
	if client.IsNotFound(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading security group failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckModify("security group", id, live.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to delete security group", err.Error())
		return
	}
	if err := r.data.Client.DeleteSecurityGroup(ctx, id); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Deleting security group failed", err.Error()+
			"\n\nA security group cannot be deleted while a server's NIC still uses it.")
	}
}

func (r *securityGroupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	sg, err := r.data.Client.GetSecurityGroup(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Reading security group failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckImport("security group", req.ID, sg.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to import security group", err.Error())
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

var _ resource.ResourceWithModifyPlan = (*securityGroupResource)(nil)

// ModifyPlan applies the ownership guard at plan time (see planNameGuard).
func (r *securityGroupResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	planNameGuard(ctx, r.data, "security group", req, resp)
}
