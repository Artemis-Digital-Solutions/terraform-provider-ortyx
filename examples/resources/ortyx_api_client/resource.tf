resource "ortyx_api_client" "app" {
  label     = "my-app"
  role_ids  = [ortyx_role.app.id]
  all_flows = true
  rotation  = 1 # bump to rotate the secret
}

output "app_client" {
  value = {
    client_id     = ortyx_api_client.app.client_id
    client_secret = ortyx_api_client.app.client_secret
    token_url     = ortyx_api_client.app.token_url
  }
  sensitive = true
}
