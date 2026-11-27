variable "discord_bot_token" {
  type      = string
  sensitive = true
  ephemeral = true # Terraform 1.10+: never written to plan or state
}

# The secret is write-only (Terraform 1.11+). Change the variable to rotate it.
resource "ortyx_credential" "discord_bot" {
  name      = "Discord bot"
  type      = "DISCORD_BOT"
  secret_wo = var.discord_bot_token
}

resource "ortyx_credential" "callback" {
  name = "App callback"
  type = "OAUTH2_CLIENT_CREDENTIALS"
  configuration = {
    tokenUrl = "https://auth.example.com/realms/app/protocol/openid-connect/token"
    clientId = "ortyx-automation"
  }
  secret_wo = var.callback_secret
}
