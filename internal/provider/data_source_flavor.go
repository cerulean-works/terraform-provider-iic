package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cerulean-works/terraform-provider-iic/internal/client"
)

// NewFlavorDataSource is iic_flavor.
func NewFlavorDataSource() datasource.DataSource { return &flavorDataSource{} }

type flavorDataSource struct{ baseDataSource }

type flavorModel struct {
	Name  types.String `tfsdk:"name"`
	ID    types.String `tfsdk:"id"`
	VCPUs types.Int64  `tfsdk:"vcpus"`
	RAM   types.Int64  `tfsdk:"ram"`
	Disk  types.Int64  `tfsdk:"disk"`
}

func (d *flavorDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_flavor"
}

func (d *flavorDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Looks up a flavor (instance size) by exact name.",
		Attributes: map[string]schema.Attribute{
			"name":  schema.StringAttribute{Required: true, Description: "Flavor name, e.g. Basic.medium."},
			"id":    schema.StringAttribute{Computed: true, Description: "Flavor ID (server flavor_id)."},
			"vcpus": schema.Int64Attribute{Computed: true, Description: "Number of vCPUs."},
			"ram":   schema.Int64Attribute{Computed: true, Description: "Memory in MiB."},
			"disk":  schema.Int64Attribute{Computed: true, Description: "Root disk size in GB."},
		},
	}
}

func (d *flavorDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if unconfigured(d.data, &resp.Diagnostics) {
		return
	}
	var m flavorModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, err := d.data.Client.ListFlavors(ctx, m.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Listing flavors failed", err.Error())
		return
	}
	f, ok := exactlyOne(&resp.Diagnostics, "flavor", m.Name.ValueString(), items, func(x client.Flavor) string { return x.ID })
	if !ok {
		return
	}
	m.ID = types.StringValue(f.ID)
	m.VCPUs = types.Int64Value(f.VCPU)
	m.RAM = types.Int64Value(f.Memory)
	m.Disk = types.Int64Value(f.Disk)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
