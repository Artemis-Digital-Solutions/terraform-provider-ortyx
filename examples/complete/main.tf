# Everything an organisation needs after two manual steps: create the organisation in Ortyx, and an API client for
# Terraform with a role that can manage credentials, integrations, roles, API clients and flows (flows:create,
# flows:update, flows:publish, flows:archive).
terraform {
  required_version = ">= 1.11" # write-only credential secrets
  required_providers {
    ortyx = { source = "registry.ortyx.cloud/artemis-digital-solutions/ortyx" }
  }
}

# Settings can also come from ORTYX_ENDPOINT, ORTYX_ORGANISATION_ID, ORTYX_TOKEN_URL, ORTYX_CLIENT_ID and
# ORTYX_CLIENT_SECRET.
provider "ortyx" {
  endpoint        = "https://api.ortyx.cloud"
  organisation_id = var.organisation_id
  token_url       = var.token_url
  client_id       = var.terraform_client_id
  client_secret   = var.terraform_client_secret
}

variable "organisation_id" { type = number }
variable "token_url" { type = string }
variable "terraform_client_id" { type = string }
variable "terraform_client_secret" {
  type      = string
  sensitive = true
}
variable "discord_bot_token" {
  type      = string
  sensitive = true
  ephemeral = true # never written to plan or state
}

resource "ortyx_credential" "discord_bot" {
  name      = "Discord bot"
  type      = "DISCORD_BOT"
  secret_wo = var.discord_bot_token # write-only; change the variable to rotate
}

resource "ortyx_integration" "send_dm" {
  key         = "discord.send_dm"
  name        = "Discord · Send DM"
  description = "Managed by Terraform."

  version = {
    configuration = jsonencode({
      method       = "POST"
      url          = "https://discord.com/api/v10/channels/{{ input.channelId }}/messages"
      credentialId = tonumber(ortyx_credential.discord_bot.id)
      body         = { content = "{{ input.content }}" }
    })
    input_schema = jsonencode({
      channelId = { type = "string", required = true }
      content   = { type = "string", required = true }
    })
  }
}

# A flow as code: compiled by Ortyx, validated during plan, read-only in the builder.
data "ortyx_flow_spec" "welcome" {
  trigger {
    sample_payload = jsonencode({ channelId = "123", name = "Ada" })
  }

  step {
    key         = "send_dm"
    integration = ortyx_integration.send_dm.key
    inputs = {
      channelId = "{{ trigger.channelId }}"
      content   = "Welcome, {{ trigger.name }}!"
    }
  }
}

resource "ortyx_flow" "welcome" {
  key  = "app.welcome"
  name = "Welcome DM"
  spec = data.ortyx_flow_spec.welcome.json
}

resource "ortyx_role" "app" {
  name      = "my-app"
  abilities = ["flows:read", "flows:trigger", "flows:executions:read", "integrations:read"]
}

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

output "welcome_trigger_url" { value = ortyx_flow.welcome.trigger_url }
