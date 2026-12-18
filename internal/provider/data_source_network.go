package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cerulean-works/terraform-provider-iic/internal/client"
)

// NewNetworkDataSource is iic_network.
func NewNetworkDataSource() datasource.DataSource { return &networkDataSource{} }

type networkDataSource struct{ baseDataSource }

type networkModel struct {
	Name     types.String `tfsdk:"name"`
	ID       types.String `tfsdk:"id"`
	CIDR     types.String `tfsdk:"cidr"`
	Gateway  types.String `tfsdk:"gateway"`
	SubnetID types.String `tfsdk:"subnet_id"`
}

func (d *networkDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_network"
}

func (d *networkDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Looks up a private network by exact name.",
		Attributes: map[string]schema.Attribute{
			"name":      schema.StringAttribute{Required: true, Description: "Network name."},
			"id":        schema.StringAttribute{Computed: true, Description: "Network ID (server nic network_id)."},
			"cidr":      schema.StringAttribute{Computed: true, Description: "Subnet CIDR, e.g. 10.0.0.0/24."},
			"gateway":   schema.StringAttribute{Computed: true, Description: "Gateway address."},
			"subnet_id": schema.StringAttribute{Computed: true, Description: "Subnet ID."},
		},
	}
}

func (d *networkDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if unconfigured(d.data, &resp.Diagnostics) {
		return
	}
	var m networkModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, err := d.data.Client.ListNetworks(ctx, m.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Listing networks failed", err.Error())
		return
	}
	n, ok := exactlyOne(&resp.Diagnostics, "network", m.Name.ValueString(), items, func(x client.Network) string { return x.ID })
	if !ok {
		return
	}
	m.ID = types.StringValue(n.ID)
	m.CIDR = types.StringValue(n.CIDR)
	m.Gateway = types.StringValue(n.Gateway)
	m.SubnetID = types.StringValue(n.SubnetID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
