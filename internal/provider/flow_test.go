package provider

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/fakeortyx"
)

const flowSpecBlock = `
data "ortyx_flow_spec" "dunning" {
  trigger {
    type           = "http"
    auth           = "API_KEY"
    sample_payload = jsonencode({ customer = "cus_9" })
  }

  step {
    key         = "find_customer"
    integration = "stripe.get_customer"
    inputs      = { customerId = "{{ trigger.customer }}" }
    inputs_json = jsonencode({ limit = 5 })
  }

  step {
    key = "is_vip"
    condition {
      rule {
        left     = "{{ nodes.find_customer.body.metadata.tier }}"
        operator = "equals"
        right    = "vip"
      }
    }
    on_false = "skipped"
  }

  step {
    key = "each_invoice"
    each {
      items = "{{ nodes.find_customer.body.invoices }}"
      as    = "invoice"
    }
  }

  step {
    key  = "remind"
    loop = "each_invoice"
    http {
      method = "POST"
      url    = "https://mail.example.com/send"
      body   = jsonencode({ invoice = "{{ invoice.id }}" })
    }
  }

  step {
    key      = "notify"
    http {
      method = "POST"
      url    = "https://hooks.example.com/notify"
    }
    end_flow = "NOTIFIED"
  }

  step {
    key = "skipped"
    output { outcome = "SKIPPED" }
  }
}
`

func flowConfig(fake *fakeortyx.Server, name, extra string) string {
	return fake.ProviderConfig() + flowSpecBlock + fmt.Sprintf(`
resource "ortyx_flow" "dunning" {
  key          = "stripe.dunning"
  name         = %q
  external_ref = "billing"
  spec         = data.ortyx_flow_spec.dunning.json
  source_url   = "https://git.example.com/flows.tf"
  %s
}
`, name, extra)
}

func flowCheck(fake *fakeortyx.Server, key string, fn func(*fakeortyx.Flow) error) resource.TestCheckFunc {
	return check(func() error {
		flow := fake.FlowByKey(key)
		if flow == nil {
			return fmt.Errorf("no flow %q in the fake", key)
		}
		fake.Lock()
		defer fake.Unlock()
		return fn(flow)
	})
}

func TestFlowPlanFailsOnAnInvalidSpecWithTheStepPath(t *testing.T) {
	fake := fakeortyx.New(t)
	config := fake.ProviderConfig() + `
resource "ortyx_flow" "broken" {
  key  = "broken.flow"
  name = "Broken"
  spec = jsonencode({
    specVersion = 1
    trigger     = { type = "http" }
    steps = [
      { key = "first", integration = "x.y" },
      { key = "loop", forEach = { items = "{{ trigger.items }}" }, steps = [
        { key = "inner", integration = "x.y", next = "notify" },
      ] },
      { key = "notify", output = { outcome = "DONE" } },
    ]
  })
}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config:      config,
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`steps\[1\]\.steps\[0\]\.next: "notify" isn't a step in this list`),
		}},
	})
	if len(fake.Flows) != 0 {
		t.Fatalf("nothing should have been saved, got %d flows", len(fake.Flows))
	}
}

func TestFlowSpecDataSourceFailsLocally(t *testing.T) {
	fake := fakeortyx.New(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config: fake.ProviderConfig() + `
data "ortyx_flow_spec" "x" {
  trigger {}
  step {
    key  = "a"
    each { items = "{{ trigger.items }}" }
  }
  step {
    key         = "b"
    loop        = "a"
    integration = "x.y"
    next        = "c"
  }
  step {
    key = "c"
    output { outcome = "DONE" }
  }
}
`,
			ExpectError: regexp.MustCompile(`(?s)Jump out of the list.*next\s+= "c".*"c" isn't in the same list as "b"`),
		}},
	})
}

func TestFlowCreatesThenRepairsBuilderEditsAndDetaches(t *testing.T) {
	fake := fakeortyx.New(t)
	const key = "stripe.dunning"
	var triggerURL string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		CheckDestroy: check(func() error {
			fake.Lock()
			defer fake.Unlock()
			for _, flow := range fake.Flows {
				if flow.Key == key && !flow.Archived {
					return fmt.Errorf("destroy should archive the flow")
				}
				if flow.Key == key {
					return nil
				}
			}
			return fmt.Errorf("destroy should archive the flow, not delete it")
		}),
		Steps: []resource.TestStep{
			{ // Create: published v1, managed by terraform, nested loop body compiled.
				Config: flowConfig(fake, "Stripe dunning", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_flow.dunning", "published_version", "1"),
					resource.TestCheckResourceAttr("ortyx_flow.dunning", "managed", "true"),
					resource.TestCheckResourceAttr("ortyx_flow.dunning", "publish", "true"),
					resource.TestMatchResourceAttr("ortyx_flow.dunning", "trigger_key", regexp.MustCompile(`^trg_[0-9a-f]{32}$`)),
					resource.TestMatchResourceAttr("ortyx_flow.dunning", "trigger_url", regexp.MustCompile(`/triggers/trg_[0-9a-f]{32}$`)),
					resource.TestMatchResourceAttr("ortyx_flow.dunning", "compiled_graph", regexp.MustCompile(`"sourceKey":"each_invoice","sourcePort":"each","targetKey":"remind"`)),
					resource.TestCheckResourceAttrPair("ortyx_flow.dunning", "id", "ortyx_flow.dunning", "flow_id"),
					func(s *terraform.State) error {
						triggerURL = s.RootModule().Resources["ortyx_flow.dunning"].Primary.Attributes["trigger_url"]
						return nil
					},
					flowCheck(fake, key, func(f *fakeortyx.Flow) error {
						if f.ManagedBy["tool"] != "terraform" || f.ManagedBy["source"] != "https://git.example.com/flows.tf" {
							return fmt.Errorf("managedBy not set: %v", f.ManagedBy)
						}
						steps, _ := f.Active.Spec["steps"].([]any)
						body, _ := steps[2].(map[string]any)["steps"].([]any)
						if len(steps) != 5 || len(body) != 1 {
							return fmt.Errorf("expected 5 top-level steps and a 1-step loop body, got %v", f.Active.Spec)
						}
						return nil
					}),
				),
			},
			{Config: flowConfig(fake, "Stripe dunning", ""), PlanOnly: true}, // no-op
			{ // Someone publishes v2 in the builder (no source): drift, and the apply writes v3 from config.
				PreConfig: func() { fake.EditInBuilder(key) },
				Config:    flowConfig(fake, "Stripe dunning", ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("ortyx_flow.dunning", plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_flow.dunning", "published_version", "3"),
					func(s *terraform.State) error {
						if got := s.RootModule().Resources["ortyx_flow.dunning"].Primary.Attributes["trigger_url"]; got != triggerURL {
							return fmt.Errorf("trigger URL changed: %s → %s", triggerURL, got)
						}
						return nil
					},
					flowCheck(fake, key, func(f *fakeortyx.Flow) error {
						if f.Active.Spec == nil || len(f.Versions) != 3 {
							return fmt.Errorf("expected v3 written from the spec, got %d versions", len(f.Versions))
						}
						return nil
					}),
				),
			},
			{Config: flowConfig(fake, "Stripe dunning", ""), PlanOnly: true},
			{ // Detached in the builder: drift on managed; the apply re-claims it without a new version.
				PreConfig: func() { fake.Detach(key) },
				Config:    flowConfig(fake, "Stripe dunning", ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("ortyx_flow.dunning", plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue("ortyx_flow.dunning", tfjsonpath.New("managed"), knownvalue.Bool(true)),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_flow.dunning", "published_version", "3"),
					flowCheck(fake, key, func(f *fakeortyx.Flow) error {
						if f.ManagedBy == nil || len(f.Versions) != 3 {
							return fmt.Errorf("expected managedBy restored and no new version, got %v / %d versions", f.ManagedBy, len(f.Versions))
						}
						return nil
					}),
				),
			},
			{Config: flowConfig(fake, "Stripe dunning", ""), PlanOnly: true},
			{ // A rename is written without a new version.
				Config: flowConfig(fake, "Stripe dunning (v2)", ""),
				Check: flowCheck(fake, key, func(f *fakeortyx.Flow) error {
					if f.Name != "Stripe dunning (v2)" || len(f.Versions) != 3 {
						return fmt.Errorf("expected the rename only, got %q / %d versions", f.Name, len(f.Versions))
					}
					return nil
				}),
			},
		},
	})
}

func TestFlowPurgesWhenDeleteOnDestroy(t *testing.T) {
	fake := fakeortyx.New(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		CheckDestroy: check(func() error {
			if fake.FlowByKey("stripe.dunning") != nil {
				return fmt.Errorf("delete_on_destroy should purge the flow")
			}
			return nil
		}),
		Steps: []resource.TestStep{{Config: flowConfig(fake, "Stripe dunning", "delete_on_destroy = true")}},
	})
}

func TestFlowGraphIgnoresLayoutAndTriggerKeys(t *testing.T) {
	fake := fakeortyx.New(t)
	config := func(x int, triggerKey string) string {
		return fake.ProviderConfig() + fmt.Sprintf(`
resource "ortyx_flow" "graph" {
  key     = "exported.flow"
  name    = "Exported"
  publish = false
  graph = jsonencode({
    nodes = [
      { key = "trigger", name = "Trigger", type = "HTTP_TRIGGER", configuration = { triggerKey = %q }, ui = { x = %d, y = 0 } },
      { key = "done", name = "Done", type = "OUTPUT", configuration = { outcome = "DONE" }, ui = { x = %d, y = 100 } },
    ]
    edges = [{ sourceKey = "trigger", sourcePort = "out", targetKey = "done", targetPort = "in" }]
  })
}
`, triggerKey, x, x)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: config(0, "mine"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("ortyx_flow.graph", "published_version"),
					flowCheck(fake, "exported.flow", func(f *fakeortyx.Flow) error {
						if f.Active != nil || f.Draft == nil || f.Draft.Graph == nil {
							return fmt.Errorf("publish = false should save a draft only")
						}
						return nil
					}),
				),
			},
			{ // Moved nodes and another trigger key: Terraform shows the new text, but nothing is written.
				Config: config(250, "theirs"),
				Check: flowCheck(fake, "exported.flow", func(f *fakeortyx.Flow) error {
					if f.Puts != 1 || len(f.Versions) != 1 {
						return fmt.Errorf("a layout-only change shouldn't be written: %d writes, %d versions", f.Puts, len(f.Versions))
					}
					return nil
				}),
			},
			{Config: config(250, "theirs"), PlanOnly: true},
		},
	})
}

func TestFlowImportByKeyProposesManaging(t *testing.T) {
	fake := fakeortyx.New(t)
	// Written by key (say by an SDK), unmanaged, from this spec.
	flow := fake.AddKeyedFlow("sdk.flow", "SDK flow", map[string]any{
		"specVersion": 1,
		"trigger":     map[string]any{"type": "http"},
		"steps":       []any{map[string]any{"key": "done", "output": map[string]any{"outcome": "DONE"}}},
	})
	config := fake.ProviderConfig() + `
resource "ortyx_flow" "sdk" {
  key  = "sdk.flow"
  name = "SDK flow"
  spec = <<-EOT
    { "steps": [ { "output": { "outcome": "DONE" }, "key": "done" } ],
      "trigger": { "type": "http" }, "specVersion": 1.0 }
  EOT
}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config:             config,
				ResourceName:       "ortyx_flow.sdk",
				ImportState:        true,
				ImportStateId:      "key:sdk.flow",
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					attributes := states[0].Attributes
					if attributes["flow_id"] != strconv.FormatInt(flow.ID, 10) || attributes["managed"] != "false" || attributes["spec"] == "" {
						return fmt.Errorf("unexpected imported state: %v", attributes)
					}
					return nil
				},
			},
			{ // The same spec written differently: only managed changes, so no new version.
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("ortyx_flow.sdk", plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue("ortyx_flow.sdk", tfjsonpath.New("managed"), knownvalue.Bool(true)),
				}},
				Check: flowCheck(fake, "sdk.flow", func(f *fakeortyx.Flow) error {
					if f.ManagedBy == nil || len(f.Versions) != 1 {
						return fmt.Errorf("expected managedBy set and still one version, got %v / %d", f.ManagedBy, len(f.Versions))
					}
					return nil
				}),
			},
			{Config: config, PlanOnly: true},
		},
	})
}

func TestFlowImportByIDAdoptsABuilderFlow(t *testing.T) {
	fake := fakeortyx.New(t)
	legacy := fake.AddBuilderFlow("Legacy dunning")
	config := strings.Replace(flowConfig(fake, "Stripe dunning", ""), `key          = "stripe.dunning"`, `key          = "legacy.dunning"`, 1)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config:             config,
				ResourceName:       "ortyx_flow.dunning",
				ImportState:        true,
				ImportStateId:      fmt.Sprintf("id:%d", legacy.ID),
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					attributes := states[0].Attributes
					if attributes["flow_id"] != strconv.FormatInt(legacy.ID, 10) || attributes["name"] != "Legacy dunning" || attributes["spec"] != "" {
						return fmt.Errorf("unexpected imported state: %v", attributes)
					}
					return nil
				},
			},
			{ // Updated in place, not replaced: the flow gets the key and keeps its id and trigger URL.
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("ortyx_flow.dunning", plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_flow.dunning", "id", strconv.FormatInt(legacy.ID, 10)),
					resource.TestCheckResourceAttr("ortyx_flow.dunning", "key", "legacy.dunning"),
					resource.TestMatchResourceAttr("ortyx_flow.dunning", "trigger_url", regexp.MustCompile(fmt.Sprintf(`/triggers/trg_builder_%d$`, legacy.ID))),
					resource.TestCheckResourceAttr("ortyx_flow.dunning", "published_version", "2"),
					check(func() error {
						fake.Lock()
						defer fake.Unlock()
						if len(fake.Flows) != 1 || legacy.Key != "legacy.dunning" || legacy.Active.Spec == nil {
							return fmt.Errorf("expected flow %d adopted with the key and a spec version", legacy.ID)
						}
						return nil
					}),
				),
			},
			{Config: config, PlanOnly: true},
		},
	})
}
