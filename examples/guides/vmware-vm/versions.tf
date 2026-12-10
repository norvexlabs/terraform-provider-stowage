terraform {
  required_version = ">= 1.11.0"
  required_providers {
    # Pinned exactly: `tofu init` writes their checksums in .terraform.lock.hcl, which a root of
    # your own commits.
    vsphere = {
      source  = "vmware/vsphere"
      version = "2.18.0"
    }
    external = {
      source  = "hashicorp/external"
      version = "2.4.2"
    }
    stowage = {
      source  = "norvexlabs/stowage"
      version = "~> 0.17"
    }
  }
}

# The server and the account come from VSPHERE_SERVER, VSPHERE_USER and VSPHERE_PASSWORD (and
# VSPHERE_ALLOW_UNVERIFIED_SSL): never from a file here.
provider "vsphere" {}

provider "stowage" {
  username    = var.pull_username
  password    = var.pull_password
  registry    = var.registry
  registry_ca = var.registry_ca_file != null ? file(var.registry_ca_file) : null
}
