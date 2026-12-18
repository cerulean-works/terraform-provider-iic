package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// planNameGuard runs the ownership guard while planning, so `tofu plan`
// fails for a name the provider would refuse at apply time, instead of
// promising "1 to add" and failing halfway through an apply. Create and
// rename keep their own apply-time checks; this only moves the error earlier.
// Destroy plans (no planned state) and unknown names are left alone.
func planNameGuard(ctx context.Context, data *ProviderData, kind string, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if data == nil || req.Plan.Raw.IsNull() {
		return
	}
	var name types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("name"), &name)...)
	if resp.Diagnostics.HasError() || name.IsUnknown() || name.IsNull() {
		return
	}
	var err error
	if req.State.Raw.IsNull() {
		err = data.Guard.CheckCreate(kind, name.ValueString())
	} else {
		var id types.String
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
		err = data.Guard.CheckRename(kind, id.ValueString(), name.ValueString())
	}
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Name is not managed by this provider", err.Error())
	}
}
