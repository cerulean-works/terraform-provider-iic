package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func fipConfig(f *netFake, fipName, desc string, associate bool) string {
	cfg := f.providerHCL() + fmt.Sprintf(`
resource "iic_security_group" "a" { name = "example-test-a" }
resource "iic_server" "s" {
  name               = "example-test-fipsrv"
  flavor_id          = %q
  image_id           = %q
  keypair_id         = %q
  network_id         = %q
  security_group_ids = [iic_security_group.a.id]
}
resource "iic_floating_ip" "ip" {
  name        = %q
  description = %q
}
`, fixtureFlavorSmallID, fixtureImageID, fixtureKeypairID, fixtureNetworkID, fipName, desc)
	if associate {
		cfg += `
resource "iic_floating_ip_association" "a" {
  floating_ip_id = iic_floating_ip.ip.id
  server_id      = iic_server.s.id
}
`
	}
	return cfg
}

func TestFloatingIPAndAssociation(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	var fipID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fipConfig(f, "example-test-ip", "", false),
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("iic_floating_ip.ip", "id", &fipID),
					resource.TestCheckResourceAttr("iic_floating_ip.ip", "address", "203.0.113.1"),
					resource.TestCheckResourceAttr("iic_floating_ip.ip", "status", "DOWN"),
					resource.TestCheckResourceAttr("iic_floating_ip.ip", "reserved", "true"),
					resource.TestCheckResourceAttrSet("iic_floating_ip.ip", "extnet_id"),
				),
			},
			{
				Config: fipConfig(f, "example-test-ip2", "web", true),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_floating_ip.ip", plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					sameAttr("iic_floating_ip.ip", "id", &fipID),
					resource.TestCheckResourceAttr("iic_floating_ip.ip", "name", "example-test-ip2"),
					resource.TestCheckResourceAttr("iic_floating_ip.ip", "description", "web"),
					resource.TestCheckResourceAttrPair("iic_floating_ip_association.a", "id", "iic_floating_ip.ip", "id"),
					resource.TestCheckResourceAttrPair("iic_floating_ip_association.a", "nic_id", "iic_server.s", "nic_id"),
					resource.TestCheckResourceAttr("iic_floating_ip_association.a", "address", "203.0.113.1"),
				),
			},
			{ResourceName: "iic_floating_ip.ip", ImportState: true, ImportStateVerify: true,
				// status changed DOWN -> ACTIVE by the association after the FIP's own apply.
				ImportStateVerifyIgnore: []string{"timeouts", "status"}},
			{ResourceName: "iic_floating_ip_association.a", ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"timeouts"}},
			// Disassociated outside tofu: the association is re-created.
			{
				PreConfig: func() {
					f.fips.Update(fipID, func(m map[string]any) {
						m["device_id"], m["device_type"], m["port_id"], m["status"] = "", "", "", "DOWN"
					})
				},
				Config: fipConfig(f, "example-test-ip2", "web", true),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_floating_ip_association.a", plancheck.ResourceActionCreate),
				}},
			},
			// Removing the association disassociates (FIP and server stay).
			{
				Config: fipConfig(f, "example-test-ip2", "web", false),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_floating_ip_association.a", plancheck.ResourceActionDestroy),
					plancheck.ExpectResourceAction("iic_floating_ip.ip", plancheck.ResourceActionNoop),
				}},
				Check: func(*terraform.State) error {
					if d := f.fips.Get(fipID)["device_id"]; d != "" {
						return fmt.Errorf("floating IP still associated with %v", d)
					}
					return nil
				},
			},
			// Released outside tofu: re-allocated.
			{
				PreConfig: func() { f.fips.Delete(fipID) },
				Config:    fipConfig(f, "example-test-ip2", "web", false),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_floating_ip.ip", plancheck.ResourceActionCreate),
				}},
			},
		},
	})
	if n := len(f.fips.List()); n != 0 {
		t.Errorf("%d floating IPs left after destroy", n)
	}
	assertNoWritesTo(t, f, fixtureProdFIPID, fixtureProdServerID)
}

func TestFloatingIPGuard(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	srvID := f.seedServer("example-test-owned", "00000000-0000-4000-c000-000000000001")
	ownedFIP := "00000000-0000-4000-d000-000000000001"
	f.fips.Put(map[string]any{"id": ownedFIP, "name": "example-test-owned-ip", "status": "DOWN", "address": "203.0.113.9",
		"device_id": "", "device_type": "", "port_id": "", "reserved": true})
	assoc := func(fip, server string) string {
		return f.providerHCL() + fmt.Sprintf(`
resource "iic_floating_ip_association" "a" {
  floating_ip_id = %q
  server_id      = %q
}
`, fip, server)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      f.providerHCL() + `resource "iic_floating_ip" "ip" { name = "" }`,
				ExpectError: errRe(`refusing to create floating IP ""`),
			},
			{
				Config:        f.providerHCL() + `resource "iic_floating_ip" "ip" { name = "x" }`,
				ResourceName:  "iic_floating_ip.ip",
				ImportState:   true,
				ImportStateId: fixtureProdFIPID,
				ExpectError:   errRe(`refusing to import floating IP ` + fixtureProdFIPID + ` named ""`),
			},
			// Production (unnamed) FIP onto our server: refused on the FIP.
			{Config: assoc(fixtureProdFIPID, srvID), ExpectError: errRe(`refusing to modify or delete floating IP ` + fixtureProdFIPID)},
			// Our FIP onto a production server: refused on the server.
			{Config: assoc(ownedFIP, fixtureProdServerID), ExpectError: errRe(`refusing to modify or delete server ` + fixtureProdServerID + ` named "prod-app"`)},
			// Importing the production FIP's association is refused.
			{
				Config:        assoc(fixtureProdFIPID, "x"),
				ResourceName:  "iic_floating_ip_association.a",
				ImportState:   true,
				ImportStateId: fixtureProdFIPID,
				ExpectError:   errRe(`refusing to import floating IP ` + fixtureProdFIPID),
			},
		},
	})
	if w := f.srv.WriteRequests(); len(w) != 0 {
		t.Fatalf("guard must stop every write, saw %+v", w)
	}
}
