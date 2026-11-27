package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/provider"
)

// Generates docs/ from the schemas and examples/ (needs terraform on PATH).
//go:generate go tool tfplugindocs generate --provider-name ortyx

// version is set by goreleaser.
var version = "dev"

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "run the provider with support for debuggers like delve")
	flag.Parse()

	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/artemis-digital-solutions/ortyx",
		Debug:   debug,
	})
	if err != nil {
		log.Fatal(err)
	}
}
