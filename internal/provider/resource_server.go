package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cerulean-works/terraform-provider-iic/internal/client"
)

var (
	_ resource.ResourceWithConfigure   = (*serverResource)(nil)
	_ resource.ResourceWithImportState = (*serverResource)(nil)
)

// NewServerResource is iic_server.
func NewServerResource() resource.Resource { return &serverResource{} }

type serverResource struct{ data *ProviderData }

type serverModel struct {
	ID               types.String   `tfsdk:"id"`
	Name             types.String   `tfsdk:"name"`
	Description      types.String   `tfsdk:"description"`
	FlavorID         types.String   `tfsdk:"flavor_id"`
	ImageID          types.String   `tfsdk:"image_id"`
	KeypairID        types.String   `tfsdk:"keypair_id"`
	NetworkID        types.String   `tfsdk:"network_id"`
	FixedIP          types.String   `tfsdk:"fixed_ip"`
	SecurityGroupIDs types.Set      `tfsdk:"security_group_ids"`
	BootScript       types.String   `tfsdk:"boot_script"`
	Password         types.String   `tfsdk:"password"`
	Status           types.String   `tfsdk:"status"`
	PrivateIP        types.String   `tfsdk:"private_ip"`
	NICID            types.String   `tfsdk:"nic_id"`
	MAC              types.String   `tfsdk:"mac"`
	RootDiskID       types.String   `tfsdk:"root_disk_id"`
	RootDiskSize     types.Int64    `tfsdk:"root_disk_size"`
	Timeouts         timeouts.Value `tfsdk:"timeouts"`
}

func (r *serverResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_server"
}

func (r *serverResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	rr := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		Description: "A virtual machine with exactly one NIC. Data disks are attached separately with " +
			"iic_volume_attachment; deleting a server detaches its data volumes (they are kept, status available) " +
			"and deletes its root disk and NIC.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Server ID.", PlanModifiers: keep},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Name; when managed_name_prefixes is set it must start with one of them. Changed in place.",
			},
			"description": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString(""),
				Description: "Description. Changed in place.",
			},
			"flavor_id": schema.StringAttribute{
				Required: true, PlanModifiers: rr,
				Description: "Flavor ID (data.iic_flavor). Changing it replaces the server (resizing needs tenant-admin approval).",
			},
			"image_id": schema.StringAttribute{
				Required: true, PlanModifiers: rr,
				Description: "Image (VRM tag) ID, from data.iic_image. Changing it replaces the server.",
			},
			"keypair_id": schema.StringAttribute{
				Optional: true, PlanModifiers: rr,
				Description: "Keypair ID (data.iic_keypair). Required by the API when no password is set.",
			},
			"network_id": schema.StringAttribute{
				Required: true, PlanModifiers: rr,
				Description: "Network of the server's single NIC (data.iic_network).",
			},
			"fixed_ip": schema.StringAttribute{
				Optional: true, Computed: true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown(), stringplanmodifier.RequiresReplace()},
				Description:   "Private IP of the NIC. Assigned by the network when unset. Changing it replaces the server.",
			},
			"security_group_ids": schema.SetAttribute{
				Required: true, ElementType: types.StringType,
				Description: "Security groups of the NIC. Changed in place.",
			},
			"boot_script": schema.StringAttribute{
				Optional:      true,
				PlanModifiers: []planmodifier.String{netRequiresReplaceUnlessImported()},
				Description:   "Plain-text boot script (cloud-init user data); the provider base64-encodes it. Changing it replaces the server.",
			},
			"password": schema.StringAttribute{
				Optional: true, Sensitive: true,
				PlanModifiers: []planmodifier.String{netRequiresReplaceUnlessImported()},
				Description: "Administrative password (plain text; the provider base64-encodes it). Write-only: the API never " +
					"returns it, so the configured value is kept in state and changes are not detected. Changing it replaces the server.",
			},
			"status": schema.StringAttribute{Computed: true, Description: "Server status, e.g. ACTIVE or SHUTOFF.", PlanModifiers: keep},
			"private_ip": schema.StringAttribute{
				Computed: true,
				Description: "Private IP of the NIC, as reported by the API. Known at plan time when fixed_ip is set " +
					"(also when the server is replaced); otherwise known after apply.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown(), privateIPFromFixedIP{}},
			},
			"nic_id":         schema.StringAttribute{Computed: true, Description: "ID of the NIC (port).", PlanModifiers: keep},
			"mac":            schema.StringAttribute{Computed: true, Description: "MAC address of the NIC.", PlanModifiers: keep},
			"root_disk_id":   schema.StringAttribute{Computed: true, Description: "ID of the root (system) disk.", PlanModifiers: keep},
			"root_disk_size": schema.Int64Attribute{Computed: true, Description: "Root disk size in GB.", PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
		},
	}
}

// privateIPFromFixedIP plans private_ip as fixed_ip when a new server is
// planned (create or replacement) with fixed_ip set: the API assigns exactly
// that address, so dependents (e.g. security group rules built from
// private_ip) need not see an unknown value and be replaced too.
//
// It is an attribute plan modifier rather than part of ModifyPlan so that it
// sits next to UseStateForUnknown in the schema, runs after it (in-place
// updates keep the state value) and is listed in the attribute's plan
// modifiers. It only fills an unknown value and reads fixed_ip from the
// configuration, so it never adds a diff and leaves private_ip unknown when
// fixed_ip is unset (the network picks the address). Create and Read still
// set private_ip from the API's answer: if the API ever ignores fixed_ip,
// OpenTofu reports an inconsistent result after apply instead of storing the
// wrong address.
type privateIPFromFixedIP struct{}

func (privateIPFromFixedIP) Description(context.Context) string {
	return "When the value is unknown and fixed_ip is set, plans fixed_ip."
}

func (m privateIPFromFixedIP) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (privateIPFromFixedIP) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if !req.PlanValue.IsUnknown() {
		return
	}
	var fixed types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("fixed_ip"), &fixed)...)
	if fixed.IsNull() || fixed.IsUnknown() || fixed.ValueString() == "" {
		return
	}
	resp.PlanValue = fixed
}

func (r *serverResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

// pickNIC returns the server's NIC: the one with wantID if given and present,
// else the first. Servers made by this resource have exactly one.
func pickNIC(nics []client.ServerNIC, wantID string, diags *diag.Diagnostics) *client.ServerNIC {
	if len(nics) == 0 {
		return nil
	}
	if len(nics) > 1 {
		diags.AddWarning("Server has several NICs", fmt.Sprintf(
			"iic_server manages one NIC but the server has %d; only %s is tracked.", len(nics), firstNonEmpty(wantID, nics[0].ID)))
	}
	for i := range nics {
		if nics[i].ID == wantID {
			return &nics[i]
		}
	}
	return &nics[0]
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// fill copies the live server and NIC into m. Write-only arguments
// (password; boot_script when the API returns none) keep their prior value.
func (m *serverModel) fill(s *client.Server, nic *client.ServerNIC, diags *diag.Diagnostics) {
	m.ID = types.StringValue(s.ID)
	m.Name = types.StringValue(s.Name)
	m.Description = types.StringValue(s.Description)
	m.FlavorID = types.StringValue(s.FlavorID)
	m.ImageID = types.StringValue(s.ImageID)
	m.KeypairID = netStringOrNull(m.KeypairID, s.KeypairID)
	m.Status = types.StringValue(s.Status)
	m.RootDiskID = types.StringValue(s.RootDiskID)
	m.RootDiskSize = types.Int64Value(s.RootDiskSize)
	if s.BootScript != "" {
		if plain, err := s.DecodedBootScript(); err == nil {
			m.BootScript = types.StringValue(plain)
		}
	}
	if m.BootScript.IsUnknown() {
		m.BootScript = types.StringNull()
	}

	ip := ""
	if len(s.PrivateIPs) > 0 {
		ip = s.PrivateIPs[0]
	}
	if nic != nil {
		if len(nic.Addresses) > 0 {
			ip = nic.Addresses[0]
		}
		m.NetworkID = types.StringValue(nic.NetworkID)
		m.NICID = types.StringValue(nic.ID)
		m.MAC = types.StringValue(nic.MAC)
		sgs := make([]attr.Value, 0, len(nic.SGIDs))
		for _, id := range nic.SGIDs {
			sgs = append(sgs, types.StringValue(id))
		}
		set, d := types.SetValue(types.StringType, sgs)
		diags.Append(d...)
		m.SecurityGroupIDs = set
	} else {
		m.NICID, m.MAC = types.StringValue(""), types.StringValue("")
		if m.NetworkID.IsUnknown() {
			m.NetworkID = types.StringValue("")
		}
		if m.SecurityGroupIDs.IsUnknown() || m.SecurityGroupIDs.IsNull() {
			m.SecurityGroupIDs = types.SetValueMust(types.StringType, nil)
		}
	}
	m.PrivateIP = types.StringValue(ip)
	m.FixedIP = types.StringValue(ip)
}

func (r *serverResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var plan serverModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.data.Guard.CheckCreate("server", plan.Name.ValueString()); err != nil {
		resp.Diagnostics.AddError("Refusing to create server", err.Error())
		return
	}
	d, diags := plan.Timeouts.Create(ctx, 20*time.Minute)
	resp.Diagnostics.Append(diags...)
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	var sgIDs []string
	resp.Diagnostics.Append(plan.SecurityGroupIDs.ElementsAs(ctx, &sgIDs, false)...)
	if resp.Diagnostics.HasError() {
		return
	}
	slices.Sort(sgIDs)
	if plan.KeypairID.ValueString() == "" && plan.Password.ValueString() == "" {
		resp.Diagnostics.AddError("Missing credentials", "Set keypair_id, password, or both: the API requires a keypair when no password is given.")
		return
	}
	in := client.ServerCreateInput{
		Name:        plan.Name.ValueString(),
		Description: plan.Description.ValueString(),
		FlavorID:    plan.FlavorID.ValueString(),
		ImageID:     plan.ImageID.ValueString(),
		KeypairID:   plan.KeypairID.ValueString(),
		Password:    plan.Password.ValueString(),
		BootScript:  plan.BootScript.ValueString(),
		// Exactly one NIC; data volumes are attached by iic_volume_attachment.
		NICs: []client.ServerNICInput{{
			NetworkID: plan.NetworkID.ValueString(),
			SGIDs:     sgIDs,
			FixedIP:   stringValueIfKnown(plan.FixedIP),
		}},
	}
	created, err := r.data.Client.CreateServer(ctx, in)
	if err != nil {
		resp.Diagnostics.AddError("Creating server failed", err.Error()+
			"\n\nThe create request may still have been accepted. Check the project for a server named "+
			fmt.Sprintf("%q before retrying, and import it if it exists.", plan.Name.ValueString()))
		return
	}
	if created.ID == "" {
		resp.Diagnostics.AddError("Creating server failed", "the API answered without a server ID")
		return
	}
	id := created.ID
	// Track the server before waiting: if the wait fails, the next run can
	// still destroy it (the resource is tainted).
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)

	s, err := r.data.Client.WaitServer(ctx, id, []string{"ACTIVE"}, false)
	if err != nil {
		resp.Diagnostics.AddError("Server did not become ACTIVE", err.Error())
		return
	}
	nics, err := r.data.Client.ListServerNICs(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Listing server NICs failed", err.Error())
		return
	}
	plan.fill(s, pickNIC(nics, "", &resp.Diagnostics), &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func stringValueIfKnown(v types.String) string {
	if v.IsNull() || v.IsUnknown() {
		return ""
	}
	return v.ValueString()
}

func (r *serverResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state serverModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	s, err := r.data.Client.GetServer(ctx, id)
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading server failed", err.Error())
		return
	}
	if st := strings.ToUpper(s.Status); st == "DELETED" || st == "SOFT_DELETED" {
		resp.State.RemoveResource(ctx)
		return
	}
	nics, err := r.data.Client.ListServerNICs(ctx, id)
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Listing server NICs failed", err.Error())
		return
	}
	state.fill(s, pickNIC(nics, state.NICID.ValueString(), &resp.Diagnostics), &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *serverResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var plan, state serverModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, diags := plan.Timeouts.Update(ctx, 10*time.Minute)
	resp.Diagnostics.Append(diags...)
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	id := state.ID.ValueString()
	live, err := r.data.Client.GetServer(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Reading server failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckModify("server", id, live.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to modify server", err.Error())
		return
	}
	name, desc := plan.Name.ValueString(), plan.Description.ValueString()
	if name != live.Name {
		if err := r.data.Guard.CheckRename("server", id, name); err != nil {
			resp.Diagnostics.AddError("Refusing to rename server", err.Error())
			return
		}
	}
	if name != live.Name || desc != live.Description {
		if _, err := r.data.Client.UpdateServer(ctx, id, client.NameDescriptionUpdate{Name: &name, Description: &desc}); err != nil {
			resp.Diagnostics.AddError("Updating server failed", err.Error())
			return
		}
	}

	nics, err := r.data.Client.ListServerNICs(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Listing server NICs failed", err.Error())
		return
	}
	nic := pickNIC(nics, state.NICID.ValueString(), &resp.Diagnostics)
	var want []string
	resp.Diagnostics.Append(plan.SecurityGroupIDs.ElementsAs(ctx, &want, false)...)
	if resp.Diagnostics.HasError() {
		return
	}
	slices.Sort(want)
	if nic != nil {
		have := slices.Clone(nic.SGIDs)
		slices.Sort(have)
		if !slices.Equal(have, want) {
			if err := r.data.Client.UpdateServerNICSecurityGroups(ctx, id, nic.ID, want); err != nil {
				resp.Diagnostics.AddError("Updating the server's security groups failed", err.Error())
				return
			}
		}
	} else {
		resp.Diagnostics.AddError("Server has no NIC", fmt.Sprintf("Cannot set security groups: server %s has no NIC.", id))
		return
	}

	s, err := r.data.Client.GetServer(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Reading server failed", err.Error())
		return
	}
	if nics, err = r.data.Client.ListServerNICs(ctx, id); err != nil {
		resp.Diagnostics.AddError("Listing server NICs failed", err.Error())
		return
	}
	// plan carries password/boot_script; they are adopted as configured
	// (the only in-place change to them is right after import).
	plan.fill(s, pickNIC(nics, nic.ID, &resp.Diagnostics), &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, netImportedKey, nil)...)
}

func (r *serverResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state serverModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, diags := state.Timeouts.Delete(ctx, 10*time.Minute)
	resp.Diagnostics.Append(diags...)
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	id := state.ID.ValueString()
	live, err := r.data.Client.GetServer(ctx, id)
	if client.IsNotFound(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading server failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckModify("server", id, live.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to delete server", err.Error())
		return
	}
	// Data volumes are not touched here: the API detaches them (they stay,
	// status available) and deletes the root disk and the NIC.
	if !strings.EqualFold(live.Status, "DELETING") {
		if err := r.data.Client.DeleteServer(ctx, id); err != nil && !client.IsNotFound(err) {
			resp.Diagnostics.AddError("Deleting server failed", err.Error())
			return
		}
	}
	if _, err := r.data.Client.WaitServer(ctx, id, nil, true); err != nil {
		resp.Diagnostics.AddError("Waiting for server deletion failed", err.Error())
	}
}

func (r *serverResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	s, err := r.data.Client.GetServer(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Reading server failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckImport("server", req.ID, s.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to import server", err.Error())
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
	// password (and boot_script if the API has none) cannot be read back:
	// let the next plan adopt the configured values in place.
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, netImportedKey, []byte("true"))...)
}

var _ resource.ResourceWithModifyPlan = (*serverResource)(nil)

// ModifyPlan applies the ownership guard at plan time (see planNameGuard).
func (r *serverResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	planNameGuard(ctx, r.data, "server", req, resp)
}
