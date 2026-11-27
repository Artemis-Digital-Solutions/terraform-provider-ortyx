terraform {
  required_providers {
    ortyx = { source = "registry.ortyx.cloud/artemis-digital-solutions/ortyx" }
  }
}

# Authenticates as an organisation API client (Keycloak client credentials). Every setting can instead come from
# ORTYX_ENDPOINT, ORTYX_ORGANISATION_ID, ORTYX_TOKEN_URL, ORTYX_CLIENT_ID and ORTYX_CLIENT_SECRET.
provider "ortyx" {
  endpoint        = "https://api.ortyx.cloud"
  organisation_id = 2
  token_url       = "https://auth.example.com/realms/ortyx/protocol/openid-connect/token"
  client_id       = var.ortyx_client_id
  client_secret   = var.ortyx_client_secret
}
