.PHONY: build dev-tfrc docs

build:
	go build -o bin/terraform-provider-lightfield .

dev-tfrc:
	printf 'provider_installation {\n  dev_overrides {\n    "lightfld/lightfield" = "%s/bin"\n  }\n  direct {}\n}\n' "$(CURDIR)" > dev.tfrc

# tfplugindocs is pinned by the tool directive in go.mod
docs:
	terraform fmt -recursive examples/
	go tool tfplugindocs generate --provider-name lightfield
