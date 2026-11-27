resource "ortyx_integration" "send_dm" {
  key         = "discord.send_dm"
  name        = "Discord · Send DM"
  description = "Managed by Terraform."

  # A change here publishes the next version; earlier versions are kept.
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
