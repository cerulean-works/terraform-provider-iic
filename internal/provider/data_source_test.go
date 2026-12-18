package provider

import (
	"net/http"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"

	"github.com/cerulean-works/terraform-provider-iic/internal/fakeapi"
)

func TestDataSources(t *testing.T) {
	requireTofu(t)
	srv := fakeapi.New(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: srv.ProviderBlock() + `
data "iic_flavor" "m" { name = "Basic.medium" }
data "iic_network" "n" { name = "prod-app" }
data "iic_keypair" "k" { name = "example-key" }
data "iic_image" "own" {
  repository = "example-debian"
  tag        = "13.1-20260101"
}
data "iic_image" "global" {
  repository = "Ubuntu"
  tag        = "24.04"
}
`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.iic_flavor.m", "id", "b1820794-3e63-4022-8cfe-c9303c17ba16"),
				resource.TestCheckResourceAttr("data.iic_flavor.m", "vcpus", "4"),
				resource.TestCheckResourceAttr("data.iic_flavor.m", "ram", "16384"),
				resource.TestCheckResourceAttr("data.iic_flavor.m", "disk", "120"),
				resource.TestCheckResourceAttr("data.iic_network.n", "id", "1d7b9763-e078-4356-b98e-d39f3ea6f349"),
				resource.TestCheckResourceAttr("data.iic_network.n", "cidr", "10.0.0.0/24"),
				resource.TestCheckResourceAttr("data.iic_network.n", "gateway", "10.0.0.254"),
				resource.TestCheckResourceAttr("data.iic_keypair.k", "id", "e5f0901f-ca9a-4918-a709-ce8a2fdd4094"),
				resource.TestCheckResourceAttrSet("data.iic_keypair.k", "public_key"),
				resource.TestCheckResourceAttr("data.iic_image.own", "id", "1d66d928-928d-4d4d-adb5-765dd3cf258d"),
				resource.TestCheckResourceAttr("data.iic_image.own", "repository_id", "c32e7ddb-87a4-45f1-a14c-6a07c777228a"),
				resource.TestCheckResourceAttr("data.iic_image.own", "global", "false"),
				resource.TestCheckResourceAttr("data.iic_image.global", "id", "1f22e43c-aece-4299-952c-b735a05223b8"),
				resource.TestCheckResourceAttr("data.iic_image.global", "global", "true"),
			),
		}},
	})
	if w := srv.WriteRequests(); len(w) != 0 {
		t.Fatalf("data sources must only GET, saw %+v", w)
	}
}

func TestDataSourceErrors(t *testing.T) {
	requireTofu(t)
	srv := fakeapi.New(t)
	// Two networks with the same name.
	srv.HandleVPS("GET /networks", func(w http.ResponseWriter, r *http.Request) {
		fakeapi.JSON(w, 200, map[string]any{"networks": []any{
			map[string]any{"id": "n1", "name": "dup"}, map[string]any{"id": "n2", "name": "dup"},
		}})
	})
	cases := map[string]string{
		`data "iic_flavor" "x" { name = "Nope.huge" }`:                                           `No flavor found`,
		`data "iic_keypair" "x" { name = "nope" }`:                                               `No keypair found`,
		`data "iic_network" "x" { name = "dup" }`:                                                `Ambiguous network name(.|\n)*n1, n2`,
		`data "iic_image" "x" {` + "\n" + `repository = "Ubuntu"` + "\n" + `tag = "1.0"` + "\n}": `no image "Ubuntu":"1.0"`,
	}
	for cfg, want := range cases {
		t.Run(want, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{{
					Config:      srv.ProviderBlock() + cfg,
					ExpectError: regexp.MustCompile(want),
				}},
			})
		})
	}
}

func TestProviderConfigErrors(t *testing.T) {
	requireTofu(t)
	srv := fakeapi.New(t)
	cases := map[string]string{
		`provider "iic" {
  endpoint = "` + srv.Endpoint() + `"
  project_id = "p"
}`: `Missing api_key`,
		`provider "iic" {
  endpoint = "` + srv.Endpoint() + `"
  project_id = "p"
  api_key = "k"
  managed_name_prefixes = ["example-", ""]
}`: `must not contain an empty prefix`,
		`provider "iic" {
  endpoint = "` + srv.Endpoint() + `"
  project_id = "p"
  api_key = "k"
  managed_name_prefixes = []
}`: `must not be an empty list`,
		`provider "iic" {
  project_id = "p"
  api_key = "k"
  poll_interval = "soon"
}`: `Invalid poll_interval`,
	}
	for cfg, want := range cases {
		t.Run(want, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{{
					Config:      cfg + "\n" + `data "iic_flavor" "x" { name = "Basic.medium" }`,
					ExpectError: regexp.MustCompile(want),
				}},
			})
		})
	}
}
