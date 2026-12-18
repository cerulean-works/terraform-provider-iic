package provider

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

const testServerPassword = "s3cret-Pa55-do-not-log"

type serverCfg struct {
	name, desc, flavor, extraSG, fixedIP string
	withPassword                         bool
}

func serverConfig(f *netFake, c serverCfg) string {
	sgs := "iic_security_group.a.id"
	if c.extraSG != "" {
		sgs += ", " + c.extraSG
	}
	flavor := c.flavor
	if flavor == "" {
		flavor = fixtureFlavorSmallID
	}
	opt := ""
	if c.fixedIP != "" {
		opt += fmt.Sprintf("  fixed_ip = %q\n", c.fixedIP)
	}
	if c.withPassword {
		opt += "  password = var.pw\n"
	}
	return f.providerHCL() + fmt.Sprintf(`
variable "pw" {
  type      = string
  sensitive = true
  default   = ""
}
resource "iic_security_group" "a" { name = "example-test-a" }
resource "iic_security_group" "b" { name = "example-test-b" }
resource "iic_server" "s" {
  name               = %q
  description        = %q
  flavor_id          = %q
  image_id           = %q
  keypair_id         = %q
  network_id         = %q
  security_group_ids = [%s]
  boot_script        = "#!/bin/sh\necho hi\n"
%s}
`, c.name, c.desc, flavor, fixtureImageID, fixtureKeypairID, fixtureNetworkID, sgs, opt)
}

func TestServer(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	logPath := filepath.Join(t.TempDir(), "tf.log")
	t.Setenv("TF_LOG", "TRACE")
	// Passed like in real use (never in the config text, which the test
	// harness logs).
	t.Setenv("TF_VAR_pw", testServerPassword)
	t.Setenv("TF_ACC_LOG_PATH", logPath)

	var id, nicID string
	base := serverCfg{name: "example-test-srv", withPassword: true}
	renamed := base
	renamed.name, renamed.desc, renamed.extraSG = "example-test-srv2", "described", "iic_security_group.b.id"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: serverConfig(f, base),
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("iic_server.s", "id", &id),
					captureAttr("iic_server.s", "nic_id", &nicID),
					resource.TestCheckResourceAttr("iic_server.s", "status", "ACTIVE"),
					resource.TestCheckResourceAttr("iic_server.s", "description", ""),
					resource.TestCheckResourceAttr("iic_server.s", "private_ip", "10.0.0.101"),
					resource.TestCheckResourceAttr("iic_server.s", "fixed_ip", "10.0.0.101"),
					resource.TestCheckResourceAttr("iic_server.s", "security_group_ids.#", "1"),
					resource.TestCheckResourceAttrPair("iic_server.s", "security_group_ids.0", "iic_security_group.a", "id"),
					resource.TestCheckResourceAttr("iic_server.s", "root_disk_size", "120"),
					resource.TestCheckResourceAttrSet("iic_server.s", "root_disk_id"),
					resource.TestCheckResourceAttrSet("iic_server.s", "mac"),
					resource.TestCheckResourceAttr("iic_server.s", "password", testServerPassword),
					resource.TestCheckResourceAttr("iic_server.s", "boot_script", "#!/bin/sh\necho hi\n"),
				),
			},
			// Rename, describe and add a second security group in place.
			{
				Config: serverConfig(f, renamed),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_server.s", plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					sameAttr("iic_server.s", "id", &id),
					sameAttr("iic_server.s", "nic_id", &nicID),
					resource.TestCheckResourceAttr("iic_server.s", "name", "example-test-srv2"),
					resource.TestCheckResourceAttr("iic_server.s", "description", "described"),
					resource.TestCheckResourceAttr("iic_server.s", "security_group_ids.#", "2"),
				),
			},
			{
				ResourceName: "iic_server.s", ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"password", "timeouts"},
			},
			// Flavor changed outside tofu (resize): the plan replaces the server.
			{
				PreConfig: func() {
					f.servers.Update(id, func(m map[string]any) { m["flavor_id"] = fixtureFlavorMediumID })
				},
				Config:             serverConfig(f, renamed),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				PreConfig: func() {
					f.servers.Update(id, func(m map[string]any) { m["flavor_id"] = fixtureFlavorSmallID })
				},
				Config: serverConfig(f, renamed),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			// Changing the image or setting fixed_ip replaces the server.
			{
				Config: serverConfig(f, serverCfg{name: "example-test-srv2", desc: "described", extraSG: "iic_security_group.b.id",
					fixedIP: "10.0.0.50", withPassword: true}),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_server.s", plancheck.ResourceActionReplace),
				}},
				Check: resource.TestCheckResourceAttr("iic_server.s", "private_ip", "10.0.0.50"),
			},
			// Deleted outside tofu: re-created.
			{
				PreConfig: func() {
					for _, s := range f.servers.List() {
						f.servers.Delete(s["id"].(string))
					}
				},
				Config: serverConfig(f, serverCfg{name: "example-test-srv2", desc: "described", extraSG: "iic_security_group.b.id",
					fixedIP: "10.0.0.50", withPassword: true}),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_server.s", plancheck.ResourceActionCreate),
				}},
			},
		},
	})
	if n := len(f.servers.List()); n != 0 {
		t.Errorf("%d servers left after destroy", n)
	}

	// The create request: one NIC, no volumes, base64 secrets.
	creates := 0
	for _, r := range f.srv.WriteRequests() {
		if strings.Contains(string(r.Body), testServerPassword) {
			t.Errorf("plain-text password sent to the API in %s %s", r.Method, r.Path)
		}
		if r.Method != "POST" || r.Path != "/servers" {
			continue
		}
		creates++
		var body map[string]any
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatal(err)
		}
		if _, ok := body["volumes"]; ok {
			t.Errorf("server create must not pass volumes: %s", r.Body)
		}
		if nics := body["nics"].([]any); len(nics) != 1 {
			t.Errorf("want exactly one NIC, got %v", nics)
		}
		if body["password"] != base64.StdEncoding.EncodeToString([]byte(testServerPassword)) {
			t.Errorf("password not base64-encoded in create body")
		}
		if body["boot_script"] != base64.StdEncoding.EncodeToString([]byte("#!/bin/sh\necho hi\n")) {
			t.Errorf("boot_script not base64-encoded: %v", body["boot_script"])
		}
	}
	if creates != 3 {
		t.Errorf("want 3 server creates (initial, replace, re-create), got %d", creates)
	}

	// The password must not appear in any log, plain or base64.
	logs, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("reading log: %v", err)
	}
	if !strings.Contains(string(logs), "iic: request") {
		t.Fatalf("log capture did not include provider logs (%d bytes); the password check would be vacuous", len(logs))
	}
	for _, needle := range []string{testServerPassword, base64.StdEncoding.EncodeToString([]byte(testServerPassword))} {
		if strings.Contains(string(logs), needle) {
			t.Errorf("password (%q form) found in TF_LOG output", needle[:4])
		}
	}
	assertNoWritesTo(t, f, fixtureProdServerID, fixtureProdSGID)
}

// After `tofu import`, the configured password is adopted in place (the API
// cannot return it), not treated as a change that replaces the server.
func TestServerImportAdoptsPassword(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	t.Setenv("TF_VAR_pw", testServerPassword)
	id := f.seedServer("example-test-imp", "00000000-0000-4000-c000-000000000001")
	cfg := f.providerHCL() + fmt.Sprintf(`
variable "pw" {
  type      = string
  sensitive = true
}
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
  security_group_ids = ["00000000-0000-4000-c000-000000000001"]
  password           = var.pw
}
`, id, fixtureFlavorSmallID, fixtureImageID, fixtureKeypairID, fixtureNetworkID)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_server.s", plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("iic_server.s", "id", id),
					resource.TestCheckResourceAttr("iic_server.s", "password", testServerPassword),
				),
			},
			{
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			// Once adopted, changing the password replaces the server again.
			{
				Config: strings.Replace(cfg, "password           = var.pw", `password           = "other"`, 1),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_server.s", plancheck.ResourceActionReplace),
				}},
			},
		},
	})
	for _, r := range f.srv.WriteRequests() {
		if r.Method == "PUT" {
			t.Errorf("adopting the password must not call the API, saw %s %s", r.Method, r.Path)
		}
	}
}

func TestServerGuard(t *testing.T) {
	requireTofu(t)
	f := newNetFake(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      serverConfig(f, serverCfg{name: "prod-srv"}),
				ExpectError: errRe(`refusing to create server "prod-srv"`),
			},
			{
				Config:        serverConfig(f, serverCfg{name: "prod-app"}),
				ResourceName:  "iic_server.s",
				ImportState:   true,
				ImportStateId: fixtureProdServerID,
				ExpectError:   errRe(`refusing to import server ` + fixtureProdServerID + ` named "prod-app"`),
			},
			{Config: serverConfig(f, serverCfg{name: "example-test-g"})},
			{
				Config:      serverConfig(f, serverCfg{name: "prod-g"}),
				ExpectError: errRe(`refusing to rename server`),
			},
		},
	})
	assertNoWritesTo(t, f, fixtureProdServerID)
}
