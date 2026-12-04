# Written by key with one idempotent upsert. The spec is validated against the organisation during plan, so a
# broken jump or an unknown integration fails `terraform plan` with the step's path.
resource "ortyx_flow" "dunning" {
  key          = "stripe.dunning"
  name         = "Stripe dunning"
  description  = "Chase failed payments"
  external_ref = "billing"
  spec         = data.ortyx_flow_spec.dunning.json
  source_url   = "https://gitlab.com/acme/app/-/blob/main/infra/flows.tf" # linked from the builder's banner
}

# Plain JSON works too, and so does a graph exported from the builder.
resource "ortyx_flow" "ping" {
  key  = "ops.ping"
  name = "Ping"
  spec = jsonencode({
    specVersion = 1
    trigger     = { type = "http", auth = "API_KEY", credentialId = tonumber(ortyx_credential.ingest.id) }
    steps       = [{ key = "done", output = { outcome = "PONG" } }]
  })
}

resource "ortyx_flow" "legacy" {
  key     = "ops.legacy"
  name    = "Legacy import"
  graph   = file("${path.module}/legacy.graph.json") # layout and trigger keys are ignored when comparing
  publish = false                                    # save as a draft only
}

output "dunning_trigger_url" { value = ortyx_flow.dunning.trigger_url }
