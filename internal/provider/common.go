package provider

import (
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
)

// providerDataFrom unpacks req.ProviderData in a resource or data source
// Configure method. It returns nil without error when the provider has not
// been configured yet (the framework calls Configure early during validation);
// callers must then return and leave their fields nil.
//
//	func (r *fooResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
//		r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
//	}
func providerDataFrom(v any, diags *diag.Diagnostics) *ProviderData {
	if v == nil {
		return nil
	}
	d, ok := v.(*ProviderData)
	if !ok {
		diags.AddError("Unexpected provider data", fmt.Sprintf("expected *provider.ProviderData, got %T; this is a provider bug", v))
		return nil
	}
	return d
}

// unconfigured adds an error when a CRUD method runs before Configure gave
// the resource its ProviderData. Returns true if the caller must stop.
func unconfigured(d *ProviderData, diags *diag.Diagnostics) bool {
	if d == nil {
		diags.AddError("Provider not configured", "The iic provider was not configured before use; this is a provider bug.")
		return true
	}
	return false
}
