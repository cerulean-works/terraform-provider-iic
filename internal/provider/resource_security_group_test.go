package provider

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// attrOf reads an attribute from state in a TestCheckFunc.
func attrOf(s *terraform.State, res, attr string) (string, error) {
	rs, ok := s.RootModule().Resources[res]
	if !ok {
		return "", fmt.Errorf("%s not in state", res)
	}
	return rs.Primary.Attributes[attr], nil
}

// captureAttr stores an attribute in *dst.
func captureAttr(res, attr string, dst *string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		v, err := attrOf(s, res, attr)
		*dst = v
		return err
	}
}

// sameAttr checks that an attribute still equals *want.
func sameAttr(res, attr string, want *string) resource.TestCheckFunc {
	return resource.TestCheckResourceAttrWith(res, attr, func(v string) error {
		if v != *want {
			return fmt.Errorf("%s.%s = %q, want %q (object was replaced?)", res, attr, v, *want)
		}
		return nil
	})
}

// errRe matches an error message that tofu may have wrapped over several
// lines: literal text, with every space matching any whitespace run.
func errRe(s string) *regexp.Regexp {
	parts := strings.Fields(s)
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile(strings.Join(parts, `\s+`))
}

// assertNoWritesTo fails if any write request addressed one of ids.
func assertNoWritesTo(t *testing.T, f *netFake, ids ...string) {
	t.Helper()
	for _, w := range f.srv.WriteRequests() {
		for _, id := range ids {
			if strings.Contains(w.Path, id) || strings.Contains(string(w.Body), id) {
				t.Errorf("write request reached non-owned object %s: %s %s %s", id, w.Method, w.Path, w.Body)
			}
		}
	}
}

func sgConfig(f *netFake, name, desc, sshCIDR string) string {
	return f.providerHCL() + fmt.Sprintf(`
resource "iic_security_group" "g" {
  name        = %q
  description = %q
}
resource "iic_security_group_rule" "ssh" {
  security_group_id = iic_security_group.g.id
  direction         = "ingress"
  protocol          = "tcp"
  port_min          = 22
  port_max          = 22
  remote_cidr       = %q
}
resource "iic_security_group_rule" "ping" {
  security_group_id = iic_security_group.g.id
  direction         = "ingress"
  protocol          = "icmp"
  remote_cidr       = "10.0.0.0/8"
}
`, name, desc, sshCIDR)
}

func TestSecurityGroupAndRules(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	var sgID, sshID string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: sgConfig(f, "example-test-sg", "", "10.0.0.0/24"),
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("iic_security_group.g", "id", &sgID),
					captureAttr("iic_security_group_rule.ssh", "id", &sshID),
					resource.TestCheckResourceAttr("iic_security_group.g", "description", ""),
					resource.TestCheckResourceAttr("iic_security_group_rule.ssh", "port_min", "22"),
					resource.TestCheckResourceAttr("iic_security_group_rule.ping", "port_min", "0"),
					resource.TestCheckResourceAttr("iic_security_group_rule.ping", "port_max", "0"),
					resource.TestCheckResourceAttrPair("iic_security_group_rule.ssh", "security_group_id", "iic_security_group.g", "id"),
				),
			},
			// Rename and describe in place; rules untouched.
			{
				Config: sgConfig(f, "example-test-sg2", "hello", "10.0.0.0/24"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_security_group.g", plancheck.ResourceActionUpdate),
					plancheck.ExpectResourceAction("iic_security_group_rule.ssh", plancheck.ResourceActionNoop),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					sameAttr("iic_security_group.g", "id", &sgID),
					sameAttr("iic_security_group_rule.ssh", "id", &sshID),
					resource.TestCheckResourceAttr("iic_security_group.g", "name", "example-test-sg2"),
					resource.TestCheckResourceAttr("iic_security_group.g", "description", "hello"),
				),
			},
			{ResourceName: "iic_security_group.g", ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"timeouts"}},
			{
				ResourceName: "iic_security_group_rule.ssh", ImportState: true, ImportStateVerify: true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) { return sgID + "/" + sshID, nil },
			},
			// Changing a rule replaces it.
			{
				Config: sgConfig(f, "example-test-sg2", "hello", "10.0.0.0/16"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_security_group_rule.ssh", plancheck.ResourceActionReplace),
				}},
				Check: resource.TestCheckResourceAttr("iic_security_group_rule.ssh", "remote_cidr", "10.0.0.0/16"),
			},
			// A rule deleted outside tofu is planned for re-creation.
			{
				PreConfig: func() {
					sg := f.sgs.Get(sgID)
					for _, x := range sg["rules"].([]any) {
						if r := x.(map[string]any); r["protocol"] == "icmp" {
							f.removeRule(sgID, r["id"].(string))
						}
					}
				},
				Config: sgConfig(f, "example-test-sg2", "hello", "10.0.0.0/16"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_security_group_rule.ping", plancheck.ResourceActionCreate),
				}},
			},
			// A group deleted outside tofu is re-created (with its rules).
			{
				PreConfig: func() { f.sgs.Delete(sgID) },
				Config:    sgConfig(f, "example-test-sg2", "hello", "10.0.0.0/16"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_security_group.g", plancheck.ResourceActionCreate),
					plancheck.ExpectResourceAction("iic_security_group_rule.ssh", plancheck.ResourceActionCreate),
				}},
			},
		},
	})
	if n := len(f.sgs.List()); n != 0 {
		t.Errorf("%d security groups left after destroy", n)
	}
	assertNoWritesTo(t, f, fixtureProdSGID)
}

func TestSecurityGroupGuard(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	cases := []struct{ name, cfg, want string }{
		{"create", `resource "iic_security_group" "g" { name = "prod-sg" }`, `refusing to create security group "prod-sg"`},
		{"rule on non-owned group", `
resource "iic_security_group_rule" "r" {
  security_group_id = "` + fixtureProdSGID + `"
  direction         = "ingress"
  protocol          = "tcp"
  port_min          = 1
  port_max          = 2
  remote_cidr       = "10.0.0.0/8"
}`, `refusing to modify or delete security group ` + fixtureProdSGID + ` named "prod-app"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps:                    []resource.TestStep{{Config: f.providerHCL() + c.cfg, ExpectError: errRe(c.want)}},
			})
		})
	}
	t.Run("import", func(t *testing.T) {
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testProviderFactories,
			Steps: []resource.TestStep{
				{
					Config:        f.providerHCL() + `resource "iic_security_group" "g" { name = "prod-app" }`,
					ResourceName:  "iic_security_group.g",
					ImportState:   true,
					ImportStateId: fixtureProdSGID,
					ExpectError:   errRe(`refusing to import security group ` + fixtureProdSGID + ` named "prod-app"`),
				},
				{
					Config: f.providerHCL() + `
resource "iic_security_group_rule" "r" {
  security_group_id = "x"
  direction         = "egress"
  protocol          = "any"
  remote_cidr       = "0.0.0.0/0"
}`,
					ResourceName:  "iic_security_group_rule.r",
					ImportState:   true,
					ImportStateId: fixtureProdSGID + "/7e57a8e4-0000-0000-0000-000000000000",
					ExpectError:   regexp.MustCompile(`not found`),
				},
			},
		})
	})
	if w := f.srv.WriteRequests(); len(w) != 0 {
		t.Fatalf("guard must stop every write, saw %+v", w)
	}
}

func TestSecurityGroupRuleValidation(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	rule := func(body string) string {
		return f.providerHCL() + `resource "iic_security_group_rule" "r" {
  security_group_id = "x"
` + body + "\n}"
	}
	cases := map[string]string{
		`direction = "in"` + "\n" + `protocol = "tcp"` + "\n" + `remote_cidr = "0.0.0.0/0"`:                                                          `direction must be`,
		`direction = "ingress"` + "\n" + `protocol = "TCP"` + "\n" + `remote_cidr = "0.0.0.0/0"`:                                                     `lowercase names only`,
		`direction = "ingress"` + "\n" + `protocol = "tcp"` + "\n" + `remote_cidr = "10.0.0.1/8"`:                                                    `canonical form; use "10.0.0.0/8"`,
		`direction = "ingress"` + "\n" + `protocol = "tcp"` + "\n" + `remote_cidr = "fd00::/8"`:                                                      `not an IPv4 CIDR`,
		`direction = "ingress"` + "\n" + `protocol = "tcp"` + "\n" + `remote_cidr = "nope"`:                                                          `is not a CIDR`,
		`direction = "ingress"` + "\n" + `protocol = "tcp"` + "\n" + `port_min = 30` + "\n" + `port_max = 20` + "\n" + `remote_cidr = "0.0.0.0/0"`:   `must be >= port_min`,
		`direction = "ingress"` + "\n" + `protocol = "tcp"` + "\n" + `port_min = 30` + "\n" + `remote_cidr = "0.0.0.0/0"`:                            `or neither`,
		`direction = "ingress"` + "\n" + `protocol = "udp"` + "\n" + `port_min = 1` + "\n" + `port_max = 70000` + "\n" + `remote_cidr = "0.0.0.0/0"`: `between 0 and 65535`,
		`direction = "ingress"` + "\n" + `protocol = "any"` + "\n" + `port_min = 1` + "\n" + `port_max = 2` + "\n" + `remote_cidr = "0.0.0.0/0"`:     `takes no ports`,
		`direction = "ingress"` + "\n" + `protocol = "icmp"` + "\n" + `port_min = 300` + "\n" + `remote_cidr = "0.0.0.0/0"`:                          `ICMP type`,
	}
	for body, want := range cases {
		t.Run(want, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps:                    []resource.TestStep{{Config: rule(body), PlanOnly: true, ExpectError: errRe(want)}},
			})
		})
	}
	if w := f.srv.Requests(); len(w) != 0 {
		t.Fatalf("validation must fail before any API call, saw %+v", w)
	}
}

func TestSecurityGroupRuleDuplicate(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	cfg := f.providerHCL() + `
resource "iic_security_group" "g" { name = "example-test-dup" }
resource "iic_security_group_rule" "a" {
  security_group_id = iic_security_group.g.id
  direction         = "egress"
  protocol          = "udp"
  port_min          = 67
  port_max          = 68
  remote_cidr       = "0.0.0.0/0"
}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		// The platform's default DHCP egress rule already exists.
		Steps: []resource.TestStep{{Config: cfg, ExpectError: errRe(`An identical rule already exists in the group`)}},
	})
}

// Without managed_name_prefixes the guard is disabled: any name can be
// created, renamed, imported and destroyed.
func TestSecurityGroupGuardDisabled(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	unguarded := func(name string) string {
		return strings.Replace(sgConfig(f, name, "", "10.0.0.0/24"), f.srv.ProviderBlock(), f.srv.ProviderBlockUnguarded(), 1)
	}
	if cfg := unguarded("prod-sg"); strings.Contains(cfg, "managed_name_prefixes") {
		t.Fatalf("unguarded config still sets managed_name_prefixes:\n%s", cfg)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: unguarded("prod-sg"),
				Check:  resource.TestCheckResourceAttr("iic_security_group.g", "name", "prod-sg"),
			},
			{
				Config: unguarded("legacy-sg"),
				Check:  resource.TestCheckResourceAttr("iic_security_group.g", "name", "legacy-sg"),
			},
			{
				Config:        unguarded("legacy-sg"),
				ResourceName:  "iic_security_group.g",
				ImportState:   true,
				ImportStateId: fixtureProdSGID,
			},
		},
	})
	if n := len(f.sgs.List()); n != 0 {
		t.Errorf("%d security groups left after destroy", n)
	}
}
