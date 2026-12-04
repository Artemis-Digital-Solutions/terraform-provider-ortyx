# Typed HCL for a flow spec. Steps are written flat: a step with `loop` belongs to that each step's body, in the
# order written. The result is checked locally (keys, jumps, step kinds, loop nesting) and used as ortyx_flow's spec.
data "ortyx_flow_spec" "dunning" {
  trigger {
    type           = "http"
    auth           = "API_KEY"
    credential_id  = ortyx_credential.ingest.id
    sample_payload = jsonencode({ data = { object = { customer = "cus_9" } } })
  }

  step {
    key         = "find_customer"
    integration = "stripe.get_customer"
    inputs      = { customerId = "{{ trigger.data.object.customer }}" } # string values
    inputs_json = jsonencode({ expandInvoices = true, limit = 20 })     # any JSON values
  }

  step {
    key = "is_vip"
    condition {
      match = "any"
      rule {
        left     = "{{ nodes.find_customer.body.metadata.tier }}"
        operator = "equals"
        right    = "vip"
      }
      group {
        match = "all"
        rule {
          left     = "{{ nodes.find_customer.body.balance }}"
          operator = "greater_than"
          right    = "1000"
        }
      }
    }
    on_false = "skipped"
  }

  step {
    key = "each_invoice"
    each {
      items    = "{{ nodes.find_customer.body.invoices }}"
      as       = "invoice"
      limit    = 100
      on_error = "continue"
    }
  }

  step {
    key  = "remind"
    loop = "each_invoice" # the loop body
    http {
      method = "POST"
      url    = "https://mail.example.com/send"
      body   = jsonencode({ to = "{{ nodes.find_customer.body.email }}", invoice = "{{ invoice.id }}" })
    }
  }

  step {
    key = "notify"
    http {
      method        = "POST"
      url           = "https://hooks.example.com/notify"
      credential_id = ortyx_credential.hooks.id
    }
    end_flow = "NOTIFIED"
  }

  step {
    key = "skipped"
    output { outcome = "SKIPPED" }
  }
}
