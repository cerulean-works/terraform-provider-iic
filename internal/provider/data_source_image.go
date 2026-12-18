package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewImageDataSource is iic_image.
func NewImageDataSource() datasource.DataSource { return &imageDataSource{} }

type imageDataSource struct{ baseDataSource }

type imageModel struct {
	Repository   types.String `tfsdk:"repository"`
	Tag          types.String `tfsdk:"tag"`
	ID           types.String `tfsdk:"id"`
	RepositoryID types.String `tfsdk:"repository_id"`
	Status       types.String `tfsdk:"status"`
	Global       types.Bool   `tfsdk:"global"`
}

func (d *imageDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_image"
}

func (d *imageDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Looks up an image in the VRM registry by repository name and tag name. " +
			"Covers the project's own repositories and the global ones (Ubuntu, Rocky, Windows).",
		Attributes: map[string]schema.Attribute{
			"repository":    schema.StringAttribute{Required: true, Description: "Repository name, e.g. Ubuntu or the name of one of the project's own repositories."},
			"tag":           schema.StringAttribute{Required: true, Description: "Tag name, e.g. 24.04."},
			"id":            schema.StringAttribute{Computed: true, Description: "Tag ID: the value for a server's image_id."},
			"repository_id": schema.StringAttribute{Computed: true, Description: "Repository ID."},
			"status":        schema.StringAttribute{Computed: true, Description: "Tag status (active, available, ...)."},
			"global":        schema.BoolAttribute{Computed: true, Description: "True for platform-provided images."},
		},
	}
}

func (d *imageDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if unconfigured(d.data, &resp.Diagnostics) {
		return
	}
	var m imageModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	t, err := d.data.Client.FindImage(ctx, m.Repository.ValueString(), m.Tag.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Image lookup failed", err.Error())
		return
	}
	m.ID = types.StringValue(t.ID)
	m.RepositoryID = types.StringValue(t.Repository.ID)
	m.Status = types.StringValue(t.Status)
	m.Global = types.BoolValue(t.Global)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
