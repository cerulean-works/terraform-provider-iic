package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

// exactlyOne turns a filtered list into one item, or an error diagnostic for
// zero or several matches.
func exactlyOne[T any](diags *diag.Diagnostics, kind, name string, items []T, id func(T) string) (T, bool) {
	var zero T
	switch len(items) {
	case 1:
		return items[0], true
	case 0:
		diags.AddError(fmt.Sprintf("No %s found", kind), fmt.Sprintf("No %s named %q exists in the project.", kind, name))
	default:
		ids := make([]string, len(items))
		for i, it := range items {
			ids[i] = id(it)
		}
		diags.AddError(fmt.Sprintf("Ambiguous %s name", kind),
			fmt.Sprintf("%d %ss are named %q (%s); names must be unique to be looked up.", len(items), kind, name, strings.Join(ids, ", ")))
	}
	return zero, false
}

// baseDataSource carries the provider data for every data source.
type baseDataSource struct {
	data *ProviderData
}

func (b *baseDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	b.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}
