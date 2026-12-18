package provider

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cerulean-works/terraform-provider-iic/internal/client"
)

var (
	_ resource.ResourceWithConfigure      = (*securityGroupRuleResource)(nil)
	_ resource.ResourceWithImportState    = (*securityGroupRuleResource)(nil)
	_ resource.ResourceWithValidateConfig = (*securityGroupRuleResource)(nil)
)

// sgRuleProtocols are the protocol names the API accepts (lowercase, as it
// returns them). Numeric protocols are not accepted here because the API
// reads them back as names, which would show as a perpetual diff.
var sgRuleProtocols = []string{
	"any", "tcp", "udp", "icmp", "ah", "dccp", "egp", "esp", "gre", "icmpv6", "igmp", "ipip",
	"ipv6-encap", "ipv6-frag", "ipv6-icmp", "ipv6-nonxt", "ipv6-opts", "ipv6-route", "ospf",
	"pgm", "rsvp", "sctp", "udplite", "vrrp",
}

// sgRulePortProtocols take a port range.
var sgRulePortProtocols = map[string]bool{"tcp": true, "udp": true, "dccp": true, "sctp": true, "udplite": true}

// NewSecurityGroupRuleResource is iic_security_group_rule.
func NewSecurityGroupRuleResource() resource.Resource { return &securityGroupRuleResource{} }

type securityGroupRuleResource struct{ data *ProviderData }

type securityGroupRuleModel struct {
	ID              types.String `tfsdk:"id"`
	SecurityGroupID types.String `tfsdk:"security_group_id"`
	Direction       types.String `tfsdk:"direction"`
	Protocol        types.String `tfsdk:"protocol"`
	PortMin         types.Int64  `tfsdk:"port_min"`
	PortMax         types.Int64  `tfsdk:"port_max"`
	RemoteCIDR      types.String `tfsdk:"remote_cidr"`
}

func (r *securityGroupRuleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_security_group_rule"
}

func (r *securityGroupRuleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	rr := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	rrInt := []planmodifier.Int64{int64planmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "One rule of a security group. Rules are immutable: changing any argument replaces the rule. " +
			"Import with `<security_group_id>/<rule_id>`. The API refuses a rule identical to an existing one (HTTP 409).",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Rule ID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"security_group_id": schema.StringAttribute{
				Required:      true,
				Description:   "ID of the security group; when managed_name_prefixes is set, its name must start with one of them.",
				PlanModifiers: rr,
			},
			"direction": schema.StringAttribute{
				Required:      true,
				Description:   "ingress or egress.",
				PlanModifiers: rr,
			},
			"protocol": schema.StringAttribute{
				Required: true,
				Description: "Lowercase protocol name: tcp, udp, icmp, or any (all protocols); also " +
					strings.Join(sgRuleProtocols[4:], ", ") + ".",
				PlanModifiers: rr,
			},
			"port_min": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(0),
				Description: "First port (tcp, udp, dccp, sctp, udplite) or ICMP type (icmp). 0 together with port_max 0 " +
					"means all ports. Must be 0 (or unset) for any other protocol.",
				PlanModifiers: rrInt,
			},
			"port_max": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				Default:       int64default.StaticInt64(0),
				Description:   "Last port (>= port_min), or ICMP code (icmp). See port_min.",
				PlanModifiers: rrInt,
			},
			"remote_cidr": schema.StringAttribute{
				Required:      true,
				Description:   "IPv4 CIDR the rule applies to, in canonical form, e.g. 10.0.0.0/24 or 0.0.0.0/0.",
				PlanModifiers: rr,
			},
		},
	}
}

func (r *securityGroupRuleResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m securityGroupRuleModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if v := m.Direction; !v.IsNull() && !v.IsUnknown() && v.ValueString() != "ingress" && v.ValueString() != "egress" {
		resp.Diagnostics.AddAttributeError(path.Root("direction"), "Invalid direction", fmt.Sprintf("direction must be \"ingress\" or \"egress\", got %q.", v.ValueString()))
	}
	if v := m.RemoteCIDR; !v.IsNull() && !v.IsUnknown() {
		if err := netValidateIPv4CIDR(v.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("remote_cidr"), "Invalid remote_cidr", err.Error())
		}
	}
	for _, p := range []struct {
		name string
		v    types.Int64
	}{{"port_min", m.PortMin}, {"port_max", m.PortMax}} {
		if !p.v.IsNull() && !p.v.IsUnknown() && (p.v.ValueInt64() < 0 || p.v.ValueInt64() > 65535) {
			resp.Diagnostics.AddAttributeError(path.Root(p.name), "Invalid port", fmt.Sprintf("%s must be between 0 and 65535.", p.name))
		}
	}
	if m.Protocol.IsNull() || m.Protocol.IsUnknown() || m.PortMin.IsUnknown() || m.PortMax.IsUnknown() {
		return
	}
	proto := m.Protocol.ValueString()
	known := false
	for _, p := range sgRuleProtocols {
		known = known || p == proto
	}
	if !known {
		resp.Diagnostics.AddAttributeError(path.Root("protocol"), "Invalid protocol",
			fmt.Sprintf("protocol must be one of %s (lowercase names only), got %q.", strings.Join(sgRuleProtocols, ", "), proto))
		return
	}
	pmin, pmax := m.PortMin.ValueInt64(), m.PortMax.ValueInt64() // null -> 0
	switch {
	case sgRulePortProtocols[proto]:
		if pmin > pmax {
			resp.Diagnostics.AddAttributeError(path.Root("port_max"), "Invalid port range", fmt.Sprintf("port_max (%d) must be >= port_min (%d).", pmax, pmin))
		}
		if (pmin == 0) != (pmax == 0) {
			resp.Diagnostics.AddAttributeError(path.Root("port_min"), "Invalid port range",
				"Set both port_min and port_max (a range), or neither (all ports).")
		}
	case proto == "icmp":
		if pmin > 255 || pmax > 255 {
			resp.Diagnostics.AddAttributeError(path.Root("port_min"), "Invalid ICMP type/code", "For icmp, port_min is the ICMP type and port_max the code; both must be 0-255.")
		}
	default:
		if pmin != 0 || pmax != 0 {
			resp.Diagnostics.AddAttributeError(path.Root("port_min"), "Ports not allowed",
				fmt.Sprintf("Protocol %q takes no ports; leave port_min and port_max unset.", proto))
		}
	}
}

func (r *securityGroupRuleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics)
}

func (m *securityGroupRuleModel) fill(sgID string, rule *client.SecurityGroupRule) {
	m.ID = types.StringValue(rule.ID)
	m.SecurityGroupID = types.StringValue(sgID)
	m.Direction = types.StringValue(strings.ToLower(rule.Direction))
	m.Protocol = types.StringValue(strings.ToLower(rule.Protocol))
	m.PortMin = types.Int64Value(rule.PortMin)
	m.PortMax = types.Int64Value(rule.PortMax)
	m.RemoteCIDR = types.StringValue(rule.RemoteCIDR)
}

func (r *securityGroupRuleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var plan securityGroupRuleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	sgID := plan.SecurityGroupID.ValueString()
	sg, err := r.data.Client.GetSecurityGroup(ctx, sgID)
	if err != nil {
		resp.Diagnostics.AddError("Reading security group failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckModify("security group", sgID, sg.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to add a rule to security group", err.Error())
		return
	}
	rule, err := r.data.Client.CreateSecurityGroupRule(ctx, sgID, client.SecurityGroupRuleInput{
		Direction:  plan.Direction.ValueString(),
		Protocol:   plan.Protocol.ValueString(),
		PortMin:    plan.PortMin.ValueInt64(),
		PortMax:    plan.PortMax.ValueInt64(),
		RemoteCIDR: plan.RemoteCIDR.ValueString(),
	})
	if err != nil {
		msg := err.Error()
		if client.StatusCode(err) == http.StatusConflict {
			msg += fmt.Sprintf("\n\nAn identical rule already exists in the group. Import it with "+
				"`tofu import <address> %s/<rule id from the message above>` or remove the duplicate from the configuration.", sgID)
		}
		resp.Diagnostics.AddError("Creating security group rule failed", msg)
		return
	}
	plan.fill(sgID, rule)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *securityGroupRuleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state securityGroupRuleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	sgID := state.SecurityGroupID.ValueString()
	_, rule, err := r.data.Client.FindSecurityGroupRule(ctx, sgID, state.ID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading security group rule failed", err.Error())
		return
	}
	state.fill(sgID, rule)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update is never called with a change (every argument forces replacement);
// it just stores the plan.
func (r *securityGroupRuleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan securityGroupRuleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *securityGroupRuleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	var state securityGroupRuleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	sgID, ruleID := state.SecurityGroupID.ValueString(), state.ID.ValueString()
	sg, _, err := r.data.Client.FindSecurityGroupRule(ctx, sgID, ruleID)
	if client.IsNotFound(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading security group rule failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckModify("security group", sgID, sg.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to delete a rule of security group", err.Error())
		return
	}
	if err := r.data.Client.DeleteSecurityGroupRule(ctx, sgID, ruleID); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Deleting security group rule failed", err.Error())
	}
}

func (r *securityGroupRuleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if unconfigured(r.data, &resp.Diagnostics) {
		return
	}
	sgID, ruleID, err := netSplitID(req.ID, "<security_group_id>/<rule_id>")
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	sg, _, err := r.data.Client.FindSecurityGroupRule(ctx, sgID, ruleID)
	if err != nil {
		resp.Diagnostics.AddError("Reading security group rule failed", err.Error())
		return
	}
	if err := r.data.Guard.CheckImport("security group rule (security group)", sgID, sg.Name); err != nil {
		resp.Diagnostics.AddError("Refusing to import security group rule", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), ruleID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("security_group_id"), sgID)...)
}
