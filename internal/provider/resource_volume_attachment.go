package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cerulean-works/terraform-provider-iic/internal/client"
)

const defaultVolumeAttachmentTimeout = 10 * time.Minute

var (
	_ resource.Resource                = (*volumeAttachmentResource)(nil)
	_ resource.ResourceWithConfigure   = (*volumeAttachmentResource)(nil)
	_ resource.ResourceWithImportState = (*volumeAttachmentResource)(nil)
)

// NewVolumeAttachmentResource is iic_volume_attachment.
func NewVolumeAttachmentResource() resource.Resource { return &volumeAttachmentResource{} }

type volumeAttachmentResource struct{ data *ProviderData }

type volumeAttachmentModel struct {
	ID       types.String   `tfsdk:"id"`
	ServerID types.String   `tfsdk:"server_id"`
	VolumeID types.String   `tfsdk:"volume_id"`
	Device   types.String   `tfsdk:"device"`
	Timeouts timeouts.Value `tfsdk:"timeouts"`
}

func (r *volumeAttachmentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_volume_attachment"
}

func (r *volumeAttachmentResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	rr := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "Attaches an iic_volume to an iic_server. Destroying the attachment detaches the volume and never deletes it; " +
			"replacing the server replaces only the attachment, so the volume and its data survive.\n\n" +
			"When managed_name_prefixes is set, both the server and the volume must have names that start with one of them.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "\"<server_id>/<volume_id>\". Also the import ID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"server_id": schema.StringAttribute{
				Required:      true,
				Description:   "Server ID. Changing it detaches the volume and attaches it to the new server.",
				PlanModifiers: rr,
			},
			"volume_id": schema.StringAttribute{
				Required:      true,
				Description:   "Volume ID. Changing it detaches the old volume (which is kept) and attaches the new one.",
				PlanModifiers: rr,
			},
			"device": schema.StringAttribute{
				Computed: true,
				Description: "Device path the API reports for the volume, e.g. /dev/vdb (from GET /servers/{id}/volumes). The guest " +
					"kernel may name disks differently; inside the VM prefer /dev/disk/by-id/virtio-<first 20 characters of volume_id>.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Delete: true}),
		},
	}
}

func (r *volumeAttachmentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func volumeAttachmentID(serverID, volumeID string) string { return serverID + "/" + volumeID }

func parseVolumeAttachmentID(id string) (serverID, volumeID string, err error) {
	s, v, ok := strings.Cut(id, "/")
	if !ok || s == "" || v == "" || strings.Contains(v, "/") {
		return "", "", fmt.Errorf("expected \"<server_id>/<volume_id>\", got %q", id)
	}
	return s, v, nil
}

// checkBoth reads the server and the volume and runs check on both live
// names. It returns the objects; on a not-found error it returns the error
// untouched so callers can decide.
func (r *volumeAttachmentResource) checkBoth(ctx context.Context, serverID, volumeID string,
	check func(kind, id, name string) error, summary string, diags *diag.Diagnostics) (*client.Server, *client.Volume, error) {
	srv, err := r.data.Client.GetServer(ctx, serverID)
	if err != nil {
		return nil, nil, fmt.Errorf("reading server %s: %w", serverID, err)
	}
	vol, err := r.data.Client.GetVolume(ctx, volumeID)
	if err != nil {
		return srv, nil, fmt.Errorf("reading volume %s: %w", volumeID, err)
	}
	if err := check("server", serverID, srv.Name); err != nil {
		diags.AddError(summary, err.Error())
		return srv, vol, nil
	}
	if err := check("volume", volumeID, vol.Name); err != nil {
		diags.AddError(summary, err.Error())
	}
	return srv, vol, nil
}

func (r *volumeAttachmentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var plan volumeAttachmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, diags := plan.Timeouts.Create(ctx, defaultVolumeAttachmentTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	sid, vid := plan.ServerID.ValueString(), plan.VolumeID.ValueString()
	_, vol, err := r.checkBoth(ctx, sid, vid, r.data.Guard.CheckModify, "Refusing to attach volume", &resp.Diagnostics)
	if err != nil {
		resp.Diagnostics.AddError("Attaching volume failed", err.Error())
		return
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if len(vol.Attachments) > 0 || vol.Status != "available" {
		names := make([]string, 0, len(vol.Attachments))
		for _, a := range vol.Attachments {
			names = append(names, fmt.Sprintf("%s (%s)", a.Name, a.ID))
		}
		resp.Diagnostics.AddError("Volume is not available for attaching",
			fmt.Sprintf("Volume %s (%s) is %q and attached to [%s]. Detach it first; the provider does not move volumes implicitly. "+
				"If it is already attached to this server, import the attachment instead: tofu import <address> %s",
				vol.Name, vid, vol.Status, strings.Join(names, ", "), volumeAttachmentID(sid, vid)))
		return
	}

	if err := r.data.Client.AttachVolume(ctx, sid, vid); err != nil {
		resp.Diagnostics.AddError("Attaching volume failed", err.Error())
		return
	}
	// From here the attachment may exist: track it so a failed wait does not
	// leave an untracked attachment behind.
	plan.ID = types.StringValue(volumeAttachmentID(sid, vid))
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), plan.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("server_id"), plan.ServerID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("volume_id"), plan.VolumeID)...)

	disk, err := r.data.Client.WaitVolumeAttached(ctx, sid, vid, true)
	if err == nil {
		_, err = r.data.Client.WaitVolume(ctx, vid, []string{"in-use"})
	}
	if err != nil {
		resp.Diagnostics.AddError("Waiting for volume attachment failed", err.Error())
		return
	}
	plan.Device = types.StringValue(disk.Device)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *volumeAttachmentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state volumeAttachmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	sid, vid := state.ServerID.ValueString(), state.VolumeID.ValueString()
	disks, err := r.data.Client.ListServerVolumes(ctx, sid)
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx) // server gone
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading server volumes failed", err.Error())
		return
	}
	var disk *client.ServerDisk
	for i := range disks {
		if disks[i].VolumeID == vid && !disks[i].System {
			disk = &disks[i]
		}
	}
	if disk == nil {
		resp.State.RemoveResource(ctx) // detached outside tofu
		return
	}
	state.ID = types.StringValue(volumeAttachmentID(sid, vid))
	state.Device = types.StringValue(disk.Device)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update is never called: every argument requires replacement. It only
// carries timeouts changes over.
func (r *volumeAttachmentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan volumeAttachmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *volumeAttachmentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state volumeAttachmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, diags := state.Timeouts.Delete(ctx, defaultVolumeAttachmentTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	sid, vid := state.ServerID.ValueString(), state.VolumeID.ValueString()
	_, _, err := r.checkBoth(ctx, sid, vid, r.data.Guard.CheckModify, "Refusing to detach volume", &resp.Diagnostics)
	if client.IsNotFound(err) {
		return // the server or the volume is gone, so the attachment is too
	}
	if err != nil {
		resp.Diagnostics.AddError("Detaching volume failed", err.Error())
		return
	}
	if resp.Diagnostics.HasError() {
		return
	}
	disks, err := r.data.Client.ListServerVolumes(ctx, sid)
	if client.IsNotFound(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading server volumes before detach failed", err.Error())
		return
	}
	attached := false
	for _, dk := range disks {
		attached = attached || (dk.VolumeID == vid && !dk.System)
	}
	if !attached {
		return
	}
	if err := r.data.Client.DetachVolume(ctx, sid, vid); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Detaching volume failed", err.Error())
		return
	}
	if _, err := r.data.Client.WaitVolumeAttached(ctx, sid, vid, false); err != nil {
		resp.Diagnostics.AddError("Waiting for volume detach failed", err.Error())
		return
	}
	if _, err := r.data.Client.WaitVolume(ctx, vid, []string{"available"}); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Waiting for volume to become available after detach failed", err.Error())
	}
}

func (r *volumeAttachmentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	sid, vid, err := parseVolumeAttachmentID(req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	_, _, err = r.checkBoth(ctx, sid, vid, r.data.Guard.CheckImport, "Refusing to import volume attachment", &resp.Diagnostics)
	if err != nil {
		resp.Diagnostics.AddError("Importing volume attachment failed", err.Error())
		return
	}
	if resp.Diagnostics.HasError() {
		return
	}
	disks, err := r.data.Client.ListServerVolumes(ctx, sid)
	if err != nil {
		resp.Diagnostics.AddError("Reading server volumes failed", err.Error())
		return
	}
	found := false
	for _, dk := range disks {
		found = found || (dk.VolumeID == vid && !dk.System)
	}
	if !found {
		resp.Diagnostics.AddError("Volume is not attached", fmt.Sprintf("Volume %s is not attached to server %s.", vid, sid))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), volumeAttachmentID(sid, vid))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("server_id"), sid)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("volume_id"), vid)...)
}
