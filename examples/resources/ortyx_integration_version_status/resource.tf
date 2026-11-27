# Roll back: disable v3, so flows use the newest enabled version. Removing this re-enables v3.
resource "ortyx_integration_version_status" "send_dm_v3" {
  integration_id = ortyx_integration.send_dm.id
  version_number = 3
  enabled        = false
}
