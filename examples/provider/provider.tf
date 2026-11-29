terraform {
  required_providers {
    lightfield = {
      source = "lightfld/lightfield"
    }
  }
}

# reads LIGHTFIELD_API_KEY and LIGHTFIELD_BASE_URL from the environment
provider "lightfield" {}
