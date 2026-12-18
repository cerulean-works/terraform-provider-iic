// Command terraform-provider-iic is the OpenTofu provider for the NCHC IIC
// AI-Cloud VPS API.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/cerulean-works/terraform-provider-iic/internal/provider"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "run the provider with support for debuggers like delve")
	flag.Parse()

	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.opentofu.org/cerulean-works/iic",
		Debug:   debug,
	})
	if err != nil {
		log.Fatal(err.Error())
	}
}
