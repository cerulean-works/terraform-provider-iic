package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cerulean-works/terraform-provider-iic/internal/client"
)

// NewKeypairDataSource is iic_keypair.
func NewKeypairDataSource() datasource.DataSource { return &keypairDataSource{} }

type keypairDataSource struct{ baseDataSource }

type keypairModel struct {
	Name        types.String `tfsdk:"name"`
	ID          types.String `tfsdk:"id"`
	Fingerprint types.String `tfsdk:"fingerprint"`
	PublicKey   types.String `tfsdk:"public_key"`
}

func (d *keypairDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_keypair"
}

func (d *keypairDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Looks up an SSH keypair by exact name.",
		Attributes: map[string]schema.Attribute{
			"name":        schema.StringAttribute{Required: true, Description: "Keypair name."},
			"id":          schema.StringAttribute{Computed: true, Description: "Keypair ID (server keypair_id)."},
			"fingerprint": schema.StringAttribute{Computed: true, Description: "MD5 fingerprint."},
			"public_key":  schema.StringAttribute{Computed: true, Description: "OpenSSH public key."},
		},
	}
}

func (d *keypairDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if unconfigured(d.data, &resp.Diagnostics) {
		return
	}
	var m keypairModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, err := d.data.Client.ListKeypairs(ctx, m.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Listing keypairs failed", err.Error())
		return
	}
	k, ok := exactlyOne(&resp.Diagnostics, "keypair", m.Name.ValueString(), items, func(x client.Keypair) string { return x.ID })
	if !ok {
		return
	}
	m.ID = types.StringValue(k.ID)
	m.Fingerprint = types.StringValue(k.Fingerprint)
	m.PublicKey = types.StringValue(k.PublicKey)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
