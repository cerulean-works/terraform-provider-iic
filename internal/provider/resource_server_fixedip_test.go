package provider

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// fixedIPConfig is a server (optionally with fixed_ip) and a firewall rule
// built from its private_ip, the pattern that motivated planning private_ip
// from fixed_ip.
func fixedIPConfig(f *netFake, fixedIP, bootScript string) string {
	opt := ""
	if fixedIP != "" {
		opt = fmt.Sprintf("  fixed_ip           = %q\n", fixedIP)
	}
	return f.providerHCL() + fmt.Sprintf(`
resource "iic_security_group" "a" { name = "example-test-a" }
resource "iic_server" "s" {
  name               = "example-test-fixed"
  flavor_id          = %q
  image_id           = %q
  keypair_id         = %q
  network_id         = %q
  security_group_ids = [iic_security_group.a.id]
  boot_script        = %q
%s}
resource "iic_security_group_rule" "from_s" {
  security_group_id = iic_security_group.a.id
  direction         = "ingress"
  protocol          = "tcp"
  port_min          = 5432
  port_max          = 5432
  remote_cidr       = "${iic_server.s.private_ip}/32"
}
`, fixtureFlavorSmallID, fixtureImageID, fixtureKeypairID, fixtureNetworkID, bootScript, opt)
}

func TestServerFixedIPPlansPrivateIP(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	var id, ruleID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			// Create: private_ip (and the rule's CIDR) are known in the plan.
			{
				Config: fixedIPConfig(f, "10.0.0.50", "#!/bin/sh\necho one\n"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("iic_server.s", plancheck.ResourceActionCreate),
						plancheck.ExpectKnownValue("iic_server.s", tfjsonpath.New("private_ip"), knownvalue.StringExact("10.0.0.50")),
						plancheck.ExpectKnownValue("iic_security_group_rule.from_s", tfjsonpath.New("remote_cidr"), knownvalue.StringExact("10.0.0.50/32")),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("iic_server.s", "id", &id),
					captureAttr("iic_security_group_rule.from_s", "id", &ruleID),
					resource.TestCheckResourceAttr("iic_server.s", "private_ip", "10.0.0.50"),
					resource.TestCheckResourceAttr("iic_server.s", "fixed_ip", "10.0.0.50"),
				),
			},
			// Replacement (boot_script changed): private_ip stays known and
			// the dependent rule is left alone.
			{
				Config: fixedIPConfig(f, "10.0.0.50", "#!/bin/sh\necho two\n"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("iic_server.s", plancheck.ResourceActionReplace),
						plancheck.ExpectKnownValue("iic_server.s", tfjsonpath.New("private_ip"), knownvalue.StringExact("10.0.0.50")),
						plancheck.ExpectResourceAction("iic_security_group_rule.from_s", plancheck.ResourceActionNoop),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					func(s *terraform.State) error {
						got, err := attrOf(s, "iic_server.s", "id")
						if err != nil {
							return err
						}
						if got == id {
							return fmt.Errorf("server was not replaced (id %s)", id)
						}
						return nil
					},
					sameAttr("iic_security_group_rule.from_s", "id", &ruleID),
					resource.TestCheckResourceAttr("iic_server.s", "private_ip", "10.0.0.50"),
				),
			},
			{
				ResourceName: "iic_server.s", ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"timeouts"},
			},
		},
	})
	if n := len(f.servers.List()); n != 0 {
		t.Errorf("%d servers left after destroy", n)
	}
}

// Without fixed_ip the network picks the address: unknown until apply.
func TestServerNoFixedIPPrivateIPUnknown(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fixedIPConfig(f, "", "#!/bin/sh\necho one\n"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectUnknownValue("iic_server.s", tfjsonpath.New("private_ip")),
						plancheck.ExpectUnknownValue("iic_server.s", tfjsonpath.New("fixed_ip")),
						plancheck.ExpectUnknownValue("iic_security_group_rule.from_s", tfjsonpath.New("remote_cidr")),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("iic_server.s", "private_ip", "10.0.0.101"),
					resource.TestCheckResourceAttr("iic_server.s", "fixed_ip", "10.0.0.101"),
				),
			},
			// The assigned address is kept for in-place changes, and a
			// replacement without fixed_ip leaves it unknown again.
			{
				Config: fixedIPConfig(f, "", "#!/bin/sh\necho two\n"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("iic_server.s", plancheck.ResourceActionReplace),
						plancheck.ExpectUnknownValue("iic_server.s", tfjsonpath.New("private_ip")),
					},
				},
			},
		},
	})
}

// If the API ignores fixed_ip, the apply fails instead of storing a private_ip
// different from the planned one.
func TestServerFixedIPMismatchIsReported(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	f.ignoreFixedIP = true
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      fixedIPConfig(f, "10.0.0.50", "#!/bin/sh\necho one\n"),
				ExpectError: regexp.MustCompile(`(?s)Provider produced inconsistent result after apply.*\.private_ip: was cty.StringVal\("10\.0\.0\.50"\)`),
			},
		},
	})
}

// A server imported with fixed_ip in the configuration plans clean.
func TestServerFixedIPImport(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	sg := "00000000-0000-4000-c000-000000000001"
	id := f.seedServer("example-test-imp", sg) // address 10.0.0.9
	cfg := f.providerHCL() + fmt.Sprintf(`
import {
  to = iic_server.s
  id = %q
}
resource "iic_server" "s" {
  name               = "example-test-imp"
  flavor_id          = %q
  image_id           = %q
  keypair_id         = %q
  network_id         = %q
  security_group_ids = [%q]
  fixed_ip           = "10.0.0.9"
}
`, id, fixtureFlavorSmallID, fixtureImageID, fixtureKeypairID, fixtureNetworkID, sg)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("iic_server.s", plancheck.ResourceActionNoop),
						plancheck.ExpectKnownValue("iic_server.s", tfjsonpath.New("private_ip"), knownvalue.StringExact("10.0.0.9")),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.TestCheckResourceAttr("iic_server.s", "fixed_ip", "10.0.0.9"),
			},
		},
	})
}
