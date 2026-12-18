package provider

// Helpers shared by iic_server, iic_security_group, iic_security_group_rule,
// iic_floating_ip and iic_floating_ip_association. Names carry a "net"
// prefix so they do not collide with helpers of other resource files in this
// package.

import (
	"context"
	"fmt"
	"net"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// netImportedKey is the private-state key set by ImportState on resources
// with write-only arguments (iic_server password/boot_script). It tells the
// plan modifier below that a null value in state means "unknown after
// import", not "created without it".
const netImportedKey = "imported"

// netStringOrNull keeps a null attribute null when the API returns "" for it
// (optional arguments the user left unset).
func netStringOrNull(prior types.String, live string) types.String {
	if live == "" && prior.IsNull() {
		return types.StringNull()
	}
	return types.StringValue(live)
}

// netRequiresReplaceUnlessImported is RequiresReplace for write-only
// arguments, except right after `tofu import`: the API cannot tell us the
// value the object was created with, so a configured value is then taken
// into state in place (no API call) instead of replacing the object.
func netRequiresReplaceUnlessImported() planmodifier.String {
	return stringplanmodifier.RequiresReplaceIf(
		func(ctx context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
			if req.StateValue.IsNull() && req.Private != nil {
				if b, _ := req.Private.GetKey(ctx, netImportedKey); string(b) == "true" {
					return
				}
			}
			resp.RequiresReplace = true
		},
		"Changing this forces a new object, except right after import, when the configured value is adopted.",
		"Changing this forces a new object, except right after import, when the configured value is adopted.",
	)
}

// netValidateIPv4CIDR checks that s is an IPv4 CIDR in canonical form (host
// bits zero), the only form the API stores unchanged.
func netValidateIPv4CIDR(s string) error {
	ip, n, err := net.ParseCIDR(s)
	if err != nil {
		return fmt.Errorf("%q is not a CIDR such as 10.0.0.0/8: %v", s, err)
	}
	if ip.To4() == nil {
		return fmt.Errorf("%q is not an IPv4 CIDR (the API supports IPv4 only)", s)
	}
	if n.String() != s {
		return fmt.Errorf("%q is not in canonical form; use %q", s, n.String())
	}
	return nil
}

// netSplitID splits "a/b" import IDs.
func netSplitID(id, want string) (string, string, error) {
	parts := strings.Split(id, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("expected an import ID of the form %s, got %q", want, id)
	}
	return parts[0], parts[1], nil
}
