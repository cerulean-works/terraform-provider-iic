// Package provider implements the OpenTofu provider for the NCHC IIC
// AI-Cloud VPS API.
package provider

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cerulean-works/terraform-provider-iic/internal/client"
	"github.com/cerulean-works/terraform-provider-iic/internal/guard"
)

// Environment variables read when the matching provider setting is unset.
const (
	EnvProjectID = "IIC_PROJECT_ID"
	EnvAPIKey    = "AIC_API_KEY"
	EnvEndpoint  = "IIC_ENDPOINT"
)

var _ provider.Provider = (*iicProvider)(nil)

type iicProvider struct {
	version string
}

// New returns the provider factory used by main and by tests.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &iicProvider{version: version} }
}

// ProviderData is what every resource and data source receives in
// Configure (req.ProviderData). Use providerDataFrom to unpack it.
type ProviderData struct {
	Client *client.Client
	Guard  *guard.Guard
}

type providerModel struct {
	Endpoint            types.String `tfsdk:"endpoint"`
	VRMEndpoint         types.String `tfsdk:"vrm_endpoint"`
	ProjectID           types.String `tfsdk:"project_id"`
	APIKey              types.String `tfsdk:"api_key"`
	ManagedNamePrefixes types.List   `tfsdk:"managed_name_prefixes"`
	PollInterval        types.String `tfsdk:"poll_interval"`
}

func (p *iicProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "iic"
	resp.Version = p.version
}

func (p *iicProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages servers, volumes, security groups and floating IPs on the NCHC IIC VPS service. " +
			"Set managed_name_prefixes to restrict which objects the provider may change.",
		Attributes: map[string]schema.Attribute{
			"endpoint": schema.StringAttribute{
				Optional:    true,
				Description: "VPS API base URL, without /project/{id}. Default " + client.DefaultEndpoint + " (env " + EnvEndpoint + ").",
			},
			"vrm_endpoint": schema.StringAttribute{
				Optional: true,
				Description: "VRM (image registry) API base URL. Default: endpoint with /vps/ replaced by /vrm/, i.e. " +
					client.DefaultVRMEndpoint + ".",
			},
			"project_id": schema.StringAttribute{
				Optional:    true,
				Description: "IIC project ID (env " + EnvProjectID + ").",
			},
			"api_key": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "AI-Cloud API key (env " + EnvAPIKey + ").",
			},
			"managed_name_prefixes": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "Optional ownership guard for shared projects. When set, the provider only creates, modifies, " +
					"deletes or imports objects whose names start with one of these prefixes; every other object in the project " +
					"stays read-only to it, and plans that would create or rename an object outside the prefixes fail. " +
					"When unset (the default), the guard is disabled and all objects can be managed. " +
					"An empty list and empty prefixes are rejected.",
			},
			"poll_interval": schema.StringAttribute{
				Optional:    true,
				Description: "Delay between status polls for asynchronous operations, as a Go duration (e.g. \"5s\"). Default 5s.",
			},
		},
	}
}

func (p *iicProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	for name, v := range map[string]types.String{"endpoint": cfg.Endpoint, "vrm_endpoint": cfg.VRMEndpoint, "project_id": cfg.ProjectID, "api_key": cfg.APIKey, "poll_interval": cfg.PollInterval} {
		if v.IsUnknown() {
			resp.Diagnostics.AddError("Unknown provider setting", fmt.Sprintf("%s must be known at plan time.", name))
		}
	}
	if cfg.ManagedNamePrefixes.IsUnknown() {
		resp.Diagnostics.AddError("Unknown provider setting", "managed_name_prefixes must be known at plan time.")
	}
	if resp.Diagnostics.HasError() {
		return
	}

	endpoint := stringOr(cfg.Endpoint, os.Getenv(EnvEndpoint))
	projectID := stringOr(cfg.ProjectID, os.Getenv(EnvProjectID))
	apiKey := stringOr(cfg.APIKey, os.Getenv(EnvAPIKey))
	if projectID == "" {
		resp.Diagnostics.AddError("Missing project_id", "Set project_id in the provider block or the "+EnvProjectID+" environment variable.")
	}
	if apiKey == "" {
		resp.Diagnostics.AddError("Missing api_key", "Set api_key in the provider block or the "+EnvAPIKey+" environment variable.")
	}

	poll := client.DefaultPollInterval
	if s := cfg.PollInterval.ValueString(); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			resp.Diagnostics.AddError("Invalid poll_interval", fmt.Sprintf("%q is not a positive Go duration such as \"5s\".", s))
		} else {
			poll = d
		}
	}

	g := guard.Disabled()
	if !cfg.ManagedNamePrefixes.IsNull() {
		var prefixes []string
		resp.Diagnostics.Append(cfg.ManagedNamePrefixes.ElementsAs(ctx, &prefixes, false)...)
		if !resp.Diagnostics.HasError() {
			var err error
			if g, err = guard.New(prefixes); err != nil {
				resp.Diagnostics.AddError("Invalid managed_name_prefixes", err.Error())
			}
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	c, err := client.New(client.Config{
		Endpoint:     endpoint,
		VRMEndpoint:  cfg.VRMEndpoint.ValueString(),
		ProjectID:    projectID,
		APIKey:       apiKey,
		PollInterval: poll,
		Version:      p.version,
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot configure the IIC client", err.Error())
		return
	}
	data := &ProviderData{Client: c, Guard: g}
	resp.DataSourceData = data
	resp.ResourceData = data
}

func (p *iicProvider) Resources(_ context.Context) []func() resource.Resource {
	return resourceFactories
}

func (p *iicProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return dataSourceFactories
}

func stringOr(v types.String, fallback string) string {
	if !v.IsNull() && v.ValueString() != "" {
		return v.ValueString()
	}
	return fallback
}
