resource "ortyx_role" "app" {
  name      = "my-app"
  abilities = ["flows:read", "flows:trigger", "flows:executions:read", "integrations:read"]
}
