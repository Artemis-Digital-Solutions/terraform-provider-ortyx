data "ortyx_organisation" "this" {}

output "organisation_name" {
  value = data.ortyx_organisation.this.name
}
