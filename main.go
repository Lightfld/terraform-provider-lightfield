package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/Lightfld/terraform-provider-lightfield/internal/provider"
)

// set by goreleaser
var version = "dev"

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "run with support for debuggers like delve")
	flag.Parse()

	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/lightfld/lightfield",
		Debug:   debug,
	})
	if err != nil {
		log.Fatal(err)
	}
}
