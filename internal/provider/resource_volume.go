package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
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

const defaultVolumeTimeout = 10 * time.Minute

var (
	_ resource.Resource                   = (*volumeResource)(nil)
	_ resource.ResourceWithConfigure      = (*volumeResource)(nil)
	_ resource.ResourceWithImportState    = (*volumeResource)(nil)
	_ resource.ResourceWithValidateConfig = (*volumeResource)(nil)
)

// NewVolumeResource is iic_volume.
func NewVolumeResource() resource.Resource { return &volumeResource{} }

type volumeResource struct{ data *ProviderData }

type volumeModel struct {
	ID                types.String   `tfsdk:"id"`
	Name              types.String   `tfsdk:"name"`
	Description       types.String   `tfsdk:"description"`
	Size              types.Int64    `tfsdk:"size"`
	Type              types.String   `tfsdk:"type"`
	Status            types.String   `tfsdk:"status"`
	AttachedServerIDs types.Set      `tfsdk:"attached_server_ids"`
	Timeouts          timeouts.Value `tfsdk:"timeouts"`
}

func (r *volumeResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_volume"
}

func (r *volumeResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A block-storage volume (data disk). Attach it to a server with iic_volume_attachment, so that " +
			"replacing the server never deletes the disk.\n\n" +
			"Deleting or replacing a volume DESTROYS ITS DATA. Consider `lifecycle { prevent_destroy = true }` on volumes " +
			"that hold data. The provider refuses to delete a volume that is still attached; destroy its " +
			"iic_volume_attachment first (OpenTofu does this automatically when both are in the same configuration).",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Volume ID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Volume name; when managed_name_prefixes is set it must start with one of them. Changed in place.",
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(""),
				Description: "Free-text description. Changed in place.",
			},
			"size": schema.Int64Attribute{
				Required: true,
				Description: "Size in GB. Increasing it grows the volume in place (extend action); grow the filesystem or LVM PV inside " +
					"the guest afterwards. Volumes cannot shrink: a smaller size REPLACES the volume, which DELETES ALL ITS DATA.",
				PlanModifiers: []planmodifier.Int64{volumeShrinkRequiresReplace()},
			},
			"type": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString("SSD"),
				Description: "Volume type. Default \"SSD\". Changing it REPLACES the volume, which DELETES ALL ITS DATA.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"status": schema.StringAttribute{
				Computed:    true,
				Description: "Volume status as last read: available, in-use, ...",
			},
			"attached_server_ids": schema.SetAttribute{
				Computed:    true,
				ElementType: types.StringType,
				Description: "IDs of the servers the volume is attached to, as last read.",
			},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
		},
	}
}

// volumeShrinkRequiresReplace plans a replacement when the configured size is
// smaller than the current one (the API can only grow volumes), and warns that
// the replacement deletes the data.
func volumeShrinkRequiresReplace() planmodifier.Int64 {
	return int64planmodifier.RequiresReplaceIf(
		func(ctx context.Context, req planmodifier.Int64Request, resp *int64planmodifier.RequiresReplaceIfFuncResponse) {
			if req.StateValue.IsNull() || req.PlanValue.IsUnknown() || req.PlanValue.IsNull() {
				return
			}
			if req.PlanValue.ValueInt64() < req.StateValue.ValueInt64() {
				resp.RequiresReplace = true
				resp.Diagnostics.AddAttributeWarning(req.Path, "Volume shrink replaces the volume: DATA LOSS",
					fmt.Sprintf("size goes from %d GB to %d GB. Volumes cannot shrink, so OpenTofu will DELETE this volume and all "+
						"its data, then create a new empty one. If that is not intended, set size back to %d or larger.",
						req.StateValue.ValueInt64(), req.PlanValue.ValueInt64(), req.StateValue.ValueInt64()))
			}
		},
		"Shrinking a volume replaces it (DATA LOSS); growing it is done in place.",
		"Shrinking a volume replaces it (**DATA LOSS**); growing it is done in place.",
	)
}

func (r *volumeResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var size types.Int64
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("size"), &size)...)
	if !size.IsNull() && !size.IsUnknown() && size.ValueInt64() < 1 {
		resp.Diagnostics.AddAttributeError(path.Root("size"), "Invalid volume size", "size must be at least 1 GB.")
	}
}

func (r *volumeResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

// setFromAPI copies the API object into the model (timeouts untouched).
func (m *volumeModel) setFromAPI(v *client.Volume) {
	m.ID = types.StringValue(v.ID)
	m.Name = types.StringValue(v.Name)
	m.Description = types.StringValue(v.Description)
	m.Size = types.Int64Value(v.Size)
	m.Type = types.StringValue(v.Type)
	m.Status = types.StringValue(v.Status)
	ids := make([]string, 0, len(v.Attachments))
	for _, a := range v.Attachments {
		ids = append(ids, a.ID)
	}
	m.AttachedServerIDs = volumeStringSet(ids)
}

func (r *volumeResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var plan volumeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.data.Guard.CheckCreate("volume", plan.Name.ValueString()); err != nil {
		resp.Diagnostics.AddError("Refusing to create volume", err.Error())
		return
	}
	d, diags := plan.Timeouts.Create(ctx, defaultVolumeTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	v, err := r.data.Client.CreateVolume(ctx, client.VolumeCreateInput{
		Name:        plan.Name.ValueString(),
		Description: plan.Description.ValueString(),
		Type:        plan.Type.ValueString(),
		Size:        plan.Size.ValueInt64(),
	})
	if err != nil {
		resp.Diagnostics.AddError("Creating volume failed", err.Error())
		return
	}
	// Track the volume from here on so a failed wait does not leak it.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), v.ID)...)

	v, err = r.data.Client.WaitVolume(ctx, v.ID, []string{"available"})
	if err != nil {
		resp.Diagnostics.AddError("Waiting for volume to become available failed",
			fmt.Sprintf("The volume was created and is tracked in state; the next apply will replace it if it is broken. %v", err))
		return
	}
	plan.setFromAPI(v)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *volumeResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state volumeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	v, err := r.data.Client.GetVolume(ctx, state.ID.ValueString())
	if client.IsNotFound(err) || (err == nil && strings.EqualFold(v.Status, "deleted")) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading volume failed", err.Error())
		return
	}
	state.setFromAPI(v)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *volumeResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var plan, state volumeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, diags := plan.Timeouts.Update(ctx, defaultVolumeTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	id := state.ID.ValueString()
	live, err := r.data.Client.GetVolume(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Reading volume before update failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckModify("volume", id, live.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to modify volume", err.Error())
		return
	}
	newName := plan.Name.ValueString()
	if newName != live.Name {
		if err := r.data.Guard.CheckRename("volume", id, newName); err != nil {
			resp.Diagnostics.AddError("Refusing to rename volume", err.Error())
			return
		}
	}

	if newName != live.Name || plan.Description.ValueString() != live.Description {
		in := client.NameDescriptionUpdate{}
		if newName != live.Name {
			in.Name = &newName
		}
		if desc := plan.Description.ValueString(); desc != live.Description {
			in.Description = &desc
		}
		if _, err := r.data.Client.UpdateVolume(ctx, id, in); err != nil {
			resp.Diagnostics.AddError("Updating volume name/description failed", err.Error())
			return
		}
	}

	if want := plan.Size.ValueInt64(); want > live.Size {
		if err := r.extend(ctx, live, want); err != nil {
			resp.Diagnostics.AddError("Extending volume failed", err.Error())
			return
		}
	} else if want < live.Size {
		// The plan modifier replaces on shrink against state; this only
		// happens if the volume grew between refresh and apply.
		resp.Diagnostics.AddError("Volume is larger than the configured size",
			fmt.Sprintf("Volume %s is %d GB but size is %d GB. Volumes cannot shrink; run plan again.", id, live.Size, want))
		return
	}

	v, err := r.data.Client.GetVolume(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Reading volume after update failed", err.Error())
		return
	}
	plan.setFromAPI(v)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// extend grows the volume to want GB and waits until the API reports the new
// size with the volume back in its previous state (available or in-use).
func (r *volumeResource) extend(ctx context.Context, live *client.Volume, want int64) error {
	before := live.Status
	if before != "available" && before != "in-use" {
		return fmt.Errorf("volume %s (%s) is %q; it can only be extended while available or in-use. Wait for the current operation to finish and apply again",
			live.Name, live.ID, before)
	}
	if err := r.data.Client.ExtendVolume(ctx, live.ID, want); err != nil {
		return err
	}
	return r.data.Client.WaitFor(ctx, fmt.Sprintf("volume %s to be extended to %d GB", live.ID, want), func(ctx context.Context) (bool, error) {
		v, err := r.data.Client.GetVolume(ctx, live.ID)
		if err != nil {
			return false, err
		}
		if strings.HasPrefix(strings.ToLower(v.Status), "error") {
			return false, fmt.Errorf("volume %s (%s) entered %s while extending: %s", v.Name, v.ID, v.Status, v.StatusReason)
		}
		return v.Size >= want && slices.Contains([]string{"available", "in-use"}, v.Status), nil
	})
}

func (r *volumeResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state volumeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, diags := state.Timeouts.Delete(ctx, defaultVolumeTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	id := state.ID.ValueString()
	live, err := r.data.Client.GetVolume(ctx, id)
	if client.IsNotFound(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading volume before delete failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckModify("volume", id, live.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to delete volume", err.Error())
		return
	}
	// A detach or extend that is still finishing is waited out. Live, a
	// detach drops the attachment after ~6s but stays "detaching" until ~11s.
	if live.Status == "detaching" || live.Status == "extending" {
		if live, err = r.data.Client.WaitVolume(ctx, id, []string{"available", "in-use"}); err != nil {
			resp.Diagnostics.AddError("Waiting for volume to settle before delete failed", err.Error())
			return
		}
	}
	// Anything attached or being attached is refused. Live attach goes
	// reserved -> attaching -> in-use.
	if slices.Contains([]string{"in-use", "reserved", "attaching"}, live.Status) || len(live.Attachments) > 0 {
		ids := make([]string, 0, len(live.Attachments))
		for _, a := range live.Attachments {
			ids = append(ids, fmt.Sprintf("%s (%s)", a.Name, a.ID))
		}
		resp.Diagnostics.AddError("Refusing to delete an attached volume",
			fmt.Sprintf("Volume %s (%s) is %s and attached to %s. The provider never detaches a volume as part of deleting it. "+
				"Destroy its iic_volume_attachment first (or detach it deliberately), then destroy the volume. "+
				"Deleting the volume deletes all its data.", live.Name, id, live.Status, strings.Join(ids, ", ")))
		return
	}
	if err := r.data.Client.DeleteVolume(ctx, id); err != nil {
		if client.IsNotFound(err) {
			return
		}
		resp.Diagnostics.AddError("Deleting volume failed", err.Error())
		return
	}
	if err := r.data.Client.WaitVolumeDeleted(ctx, id); err != nil {
		resp.Diagnostics.AddError("Waiting for volume deletion failed", err.Error())
	}
}

func (r *volumeResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	v, err := r.data.Client.GetVolume(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Reading volume to import failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckImport("volume", req.ID, v.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to import volume", err.Error())
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// volumeStringSet builds a types.Set of strings (empty, not null, for no items).
func volumeStringSet(items []string) types.Set {
	vals := make([]attr.Value, len(items))
	for i, s := range items {
		vals[i] = types.StringValue(s)
	}
	return types.SetValueMust(types.StringType, vals)
}

var _ resource.ResourceWithModifyPlan = (*volumeResource)(nil)

// ModifyPlan applies the ownership guard at plan time (see planNameGuard).
func (r *volumeResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	planNameGuard(ctx, r.data, "volume", req, resp)
}
