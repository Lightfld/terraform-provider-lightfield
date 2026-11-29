# Terraform Provider for Lightfield

The Lightfield provider manages the configuration of a Lightfield workspace with Terraform: custom object types, fields, relationships and relationship groups, validation rules, pipelines, member groups, object permissions and automations. Data sources look up members, member groups and custom object types, and list resources let `terraform query` find existing configuration so it can be imported.

## Usage

```hcl
terraform {
  required_providers {
    lightfield = {
      source  = "lightfld/lightfield"
      version = "~> 0.1"
    }
  }
}

provider "lightfield" {}

resource "lightfield_object_definition" "partner" {
  slug           = "partner"
  label_singular = "Partner"
}
```

Then run `terraform init` and `terraform plan`.

## Authentication

The provider authenticates with a Lightfield API key, from `api_key` in the provider block or the `LIGHTFIELD_API_KEY` environment variable:

```sh
export LIGHTFIELD_API_KEY=sk_lf_...
```

`base_url` (or `LIGHTFIELD_BASE_URL`) overrides the API endpoint, which defaults to `https://api.lightfield.app`.

Most resources need `config:*` scopes, and automations need `automations:*` scopes. The [provider documentation](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs) lists the scopes and entitlements each resource needs.

## Requirements

- Terraform 1.0 or later. Import blocks with `identity` need Terraform 1.12, and list resources (`terraform query`) need Terraform 1.14.

## Documentation

Full documentation for every resource, data source and list resource is on the [Terraform Registry](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for building the provider, running the tests and regenerating the docs.

## License

[Apache License 2.0](LICENSE)
