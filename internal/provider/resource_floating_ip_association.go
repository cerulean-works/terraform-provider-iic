package provider

import (
	"context"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cerulean-works/terraform-provider-iic/internal/client"
)

var (
	_ resource.ResourceWithConfigure   = (*floatingIPAssociationResource)(nil)
	_ resource.ResourceWithImportState = (*floatingIPAssociationResource)(nil)
)

// NewFloatingIPAssociationResource is iic_floating_ip_association.
func NewFloatingIPAssociationResource() resource.Resource { return &floatingIPAssociationResource{} }

type floatingIPAssociationResource struct{ data *ProviderData }

type floatingIPAssociationModel struct {
	ID           types.String   `tfsdk:"id"`
	FloatingIPID types.String   `tfsdk:"floating_ip_id"`
	ServerID     types.String   `tfsdk:"server_id"`
	NICID        types.String   `tfsdk:"nic_id"`
	Address      types.String   `tfsdk:"address"`
	Timeouts     timeouts.Value `tfsdk:"timeouts"`
}

func (r *floatingIPAssociationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_floating_ip_association"
}

func (r *floatingIPAssociationResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	rr := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		Description: "Associates an existing floating IP with a server's (only) NIC. When managed_name_prefixes is set, both the " +
			"floating IP's and the server's names must start with one of them. Import with the floating IP ID.",
		Attributes: map[string]schema.Attribute{
			"id":             schema.StringAttribute{Computed: true, Description: "Same as floating_ip_id.", PlanModifiers: keep},
			"floating_ip_id": schema.StringAttribute{Required: true, Description: "Floating IP ID (iic_floating_ip.id).", PlanModifiers: rr},
			"server_id":      schema.StringAttribute{Required: true, Description: "Server ID (iic_server.id).", PlanModifiers: rr},
			"nic_id":         schema.StringAttribute{Computed: true, Description: "The server NIC (port) the address is bound to.", PlanModifiers: keep},
			"address":        schema.StringAttribute{Computed: true, Description: "The public address.", PlanModifiers: keep},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Delete: true}),
		},
	}
}

func (r *floatingIPAssociationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (m *floatingIPAssociationModel) fill(f *client.FloatingIP) {
	m.ID = types.StringValue(f.ID)
	m.FloatingIPID = types.StringValue(f.ID)
	m.ServerID = types.StringValue(f.DeviceID)
	m.NICID = types.StringValue(f.PortID)
	m.Address = types.StringValue(f.Address)
}

// guardBoth runs check on the floating IP's and the server's live names.
// A missing server is skipped when allowMissingServer is set (it cannot be
// harmed any more).
func (r *floatingIPAssociationResource) guardBoth(ctx context.Context, f *client.FloatingIP, serverID string, allowMissingServer bool,
	check func(kind, id, name string) error) (*client.Server, error) {
	if err := check("floating IP", f.ID, f.Name); err != nil {
		return nil, err
	}
	s, err := r.data.Client.GetServer(ctx, serverID)
	if err != nil {
		if allowMissingServer && client.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading server %s: %w", serverID, err)
	}
	if err := check("server", s.ID, s.Name); err != nil {
		return nil, err
	}
	return s, nil
}

func (r *floatingIPAssociationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var plan floatingIPAssociationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, diags := plan.Timeouts.Create(ctx, 5*time.Minute)
	resp.Diagnostics.Append(diags...)
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	fipID, serverID := plan.FloatingIPID.ValueString(), plan.ServerID.ValueString()
	if fipID == "" {
		// An empty fip_id would make the API allocate a NEW floating IP.
		resp.Diagnostics.AddError("Invalid floating_ip_id", "floating_ip_id must not be empty.")
		return
	}
	f, err := r.data.Client.GetFloatingIP(ctx, fipID)
	if err != nil {
		resp.Diagnostics.AddError("Reading floating IP failed", err.Error())
		return
	}
	if _, err := r.guardBoth(ctx, f, serverID, false, r.data.Guard.CheckModify); err != nil {
		resp.Diagnostics.AddError("Refusing to associate floating IP", err.Error())
		return
	}
	if f.DeviceID != "" && f.DeviceID != serverID {
		resp.Diagnostics.AddError("Floating IP already associated",
			fmt.Sprintf("Floating IP %s (%s) is associated with %s %s (%s). Remove that association first.",
				f.ID, f.Address, f.DeviceType, f.DeviceID, f.DeviceName))
		return
	}
	nics, err := r.data.Client.ListServerNICs(ctx, serverID)
	if err != nil {
		resp.Diagnostics.AddError("Listing server NICs failed", err.Error())
		return
	}
	if len(nics) != 1 {
		resp.Diagnostics.AddError("Cannot pick a NIC",
			fmt.Sprintf("Server %s has %d NICs; iic_floating_ip_association supports servers with exactly one.", serverID, len(nics)))
		return
	}
	nicID := nics[0].ID
	if f.DeviceID != serverID {
		if _, err := r.data.Client.AssociateFloatingIP(ctx, serverID, nicID, fipID); err != nil {
			resp.Diagnostics.AddError("Associating floating IP failed", err.Error())
			return
		}
	}
	var last *client.FloatingIP
	err = r.data.Client.WaitFor(ctx, fmt.Sprintf("floating IP %s to be associated with server %s", fipID, serverID), func(ctx context.Context) (bool, error) {
		cur, err := r.data.Client.GetFloatingIP(ctx, fipID)
		if err != nil {
			return false, err
		}
		last = cur
		return cur.DeviceID == serverID && cur.PortID != "" && cur.Status == "ACTIVE", nil
	})
	if err != nil {
		if last != nil && last.DeviceID == serverID {
			plan.fill(last)
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		}
		resp.Diagnostics.AddError("Associating floating IP failed", err.Error())
		return
	}
	plan.fill(last)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *floatingIPAssociationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state floatingIPAssociationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	f, err := r.data.Client.GetFloatingIP(ctx, state.FloatingIPID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading floating IP failed", err.Error())
		return
	}
	if f.DeviceID == "" || f.DeviceID != state.ServerID.ValueString() {
		// Disassociated or moved outside tofu: plan re-creates it.
		resp.State.RemoveResource(ctx)
		return
	}
	state.fill(f)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update only stores the plan; every argument forces replacement.
func (r *floatingIPAssociationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan floatingIPAssociationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *floatingIPAssociationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state floatingIPAssociationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, diags := state.Timeouts.Delete(ctx, 5*time.Minute)
	resp.Diagnostics.Append(diags...)
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	fipID, serverID := state.FloatingIPID.ValueString(), state.ServerID.ValueString()
	f, err := r.data.Client.GetFloatingIP(ctx, fipID)
	if client.IsNotFound(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading floating IP failed", err.Error())
		return
	}
	if f.DeviceID == "" || f.DeviceID != serverID {
		return // already disassociated (or moved by someone else: not ours to undo)
	}
	if _, err := r.guardBoth(ctx, f, serverID, true, r.data.Guard.CheckModify); err != nil {
		resp.Diagnostics.AddError("Refusing to disassociate floating IP", err.Error())
		return
	}
	if err := r.data.Client.DisassociateFloatingIP(ctx, fipID); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Disassociating floating IP failed", err.Error())
		return
	}
	err = r.data.Client.WaitFor(ctx, "floating IP "+fipID+" to be disassociated", func(ctx context.Context) (bool, error) {
		cur, err := r.data.Client.GetFloatingIP(ctx, fipID)
		if client.IsNotFound(err) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		return cur.DeviceID == "", nil
	})
	if err != nil {
		resp.Diagnostics.AddError("Disassociating floating IP failed", err.Error())
	}
}

func (r *floatingIPAssociationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	f, err := r.data.Client.GetFloatingIP(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Reading floating IP failed", err.Error())
		return
	}
	if f.DeviceID == "" || f.DeviceType != "server" {
		resp.Diagnostics.AddError("Floating IP not associated with a server",
			fmt.Sprintf("Floating IP %s is not associated with a server (device_type %q).", f.ID, f.DeviceType))
		return
	}
	if _, err := r.guardBoth(ctx, f, f.DeviceID, false, r.data.Guard.CheckImport); err != nil {
		resp.Diagnostics.AddError("Refusing to import floating IP association", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), f.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("floating_ip_id"), f.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("server_id"), f.DeviceID)...)
}
