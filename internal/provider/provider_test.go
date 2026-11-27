package provider

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/fakeortyx"
)

// These tests run real Terraform plans and applies against fakeortyx (never a real Ortyx). They need a terraform
// binary on PATH, or TF_ACC_TERRAFORM_PATH / TF_ACC_TERRAFORM_VERSION.

var factories = map[string]func() (tfprotov6.ProviderServer, error){
	"ortyx": providerserver.NewProtocol6WithError(New("test")()),
}

func check(fn func() error) resource.TestCheckFunc {
	return func(*terraform.State) error { return fn() }
}

func integrationConfig(fake *fakeortyx.Server, name, configuration string) string {
	return fake.ProviderConfig() + fmt.Sprintf(`
resource "ortyx_integration" "find_records" {
  key  = "milsim.find_records"
  name = %q
  version = {
    configuration = %s
    input_schema  = jsonencode({ path = { type = "string", required = true } })
  }
}
`, name, configuration)
}

func versionsOf(fake *fakeortyx.Server, name string) []*fakeortyx.Version {
	fake.Lock()
	defer fake.Unlock()
	for _, in := range fake.Integrations {
		if in.Name == name {
			return in.Versions
		}
	}
	return nil
}

func expectVersions(fake *fakeortyx.Server, name string, count int, lastNote string) resource.TestCheckFunc {
	return check(func() error {
		versions := versionsOf(fake, name)
		if len(versions) != count {
			return fmt.Errorf("expected %d versions of %q, got %d", count, name, len(versions))
		}
		if lastNote != "" && versions[count-1].Note != lastNote {
			return fmt.Errorf("expected the last version's note to be %q, got %q", lastNote, versions[count-1].Note)
		}
		return nil
	})
}

func TestIntegrationPublishesOnlyRealChangesAndReplacesOutsideVersions(t *testing.T) {
	fake := fakeortyx.New(t)
	const name = "MilSim · Find records"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{ // New: v1.
				Config: integrationConfig(fake, name, `jsonencode({ method = "GET", url = "https://api/records", maxAttempts = 2 })`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_integration.find_records", "current_version_number", "1"),
					resource.TestCheckResourceAttr("ortyx_integration.find_records", "key", "milsim.find_records"),
					resource.TestCheckResourceAttr("ortyx_integration.find_records", "versions.#", "1"),
					expectVersions(fake, name, 1, "terraform: created"),
				),
			},
			{ // The same JSON written differently. Terraform plans an in-place update of the text (a plan must match
				// the config), but nothing is published and the version outputs stay known.
				Config: integrationConfig(fake, name, "<<-EOT\n    {\"maxAttempts\": 2.0, \"url\": \"https://api/records\",\n     \"method\": \"GET\"}\n    EOT"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectKnownValue("ortyx_integration.find_records", tfjsonpath.New("current_version_number"), knownvalue.Int64Exact(1)),
				}},
				Check: expectVersions(fake, name, 1, ""),
			},
			{ // And the refresh keeps that text: no drift afterwards.
				Config:   integrationConfig(fake, name, "<<-EOT\n    {\"maxAttempts\": 2.0, \"url\": \"https://api/records\",\n     \"method\": \"GET\"}\n    EOT"),
				PlanOnly: true,
			},
			{ // A real change: v2.
				Config: integrationConfig(fake, name, `jsonencode({ method = "GET", url = "https://api/v2/records", maxAttempts = 2 })`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_integration.find_records", "current_version_number", "2"),
					expectVersions(fake, name, 2, "terraform: configuration changed"),
				),
			},
			{ // Someone publishes v3 in the UI: the plan shows drift and the apply publishes v4 on top.
				PreConfig: func() {
					for _, in := range fake.Integrations {
						fake.PublishOutside(in.ID, map[string]any{"method": "POST", "url": "https://elsewhere"})
					}
				},
				Config: integrationConfig(fake, name, `jsonencode({ method = "GET", url = "https://api/v2/records", maxAttempts = 2 })`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("ortyx_integration.find_records", plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_integration.find_records", "current_version_number", "4"),
					expectVersions(fake, name, 4, "terraform: replaced v3 (published outside Terraform)"),
				),
			},
		},
	})
}

func TestIntegrationAdoptsByName(t *testing.T) {
	fake := fakeortyx.New(t)
	same := fake.AddIntegration("Same", "", map[string]any{"method": "GET", "url": "https://same"})
	fake.AddIntegration("Different", "", map[string]any{"method": "GET", "url": "https://old"})
	config := func(name, url string) string {
		return fake.ProviderConfig() + fmt.Sprintf(`
resource "ortyx_integration" "x" {
  key     = "adopted.%s"
  name    = %q
  version = { configuration = jsonencode({ method = "GET", url = %q }) }
}
`, strings.ToLower(regexp.MustCompile(`\W`).ReplaceAllString(name, "")), name, url)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{ // Same settings: adopted, key set, nothing published.
				Config: config("Same", "https://same"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_integration.x", "id", strconv.FormatInt(same.ID, 10)),
					resource.TestCheckResourceAttr("ortyx_integration.x", "current_version_number", "1"),
					check(func() error {
						if same.Key != "adopted.same" {
							return fmt.Errorf("key not set on adoption: %q", same.Key)
						}
						return nil
					}),
					expectVersions(fake, "Same", 1, ""),
				),
			},
			{ // Different settings: adopted and v2 published with a note.
				Config: config("Different", "https://new"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_integration.x", "current_version_number", "2"),
					expectVersions(fake, "Different", 2, "terraform: adopted; replaced v1 (set up outside Terraform)"),
				),
			},
		},
	})
}

func TestIntegrationRefusesAmbiguousNamesAndForeignKeys(t *testing.T) {
	fake := fakeortyx.New(t)
	fake.AddIntegration("Twice", "")
	fake.AddIntegration("twice", "")
	fake.AddIntegration("Keyed", "someone.else")
	config := func(name string) string {
		return fake.ProviderConfig() + fmt.Sprintf(`
resource "ortyx_integration" "x" {
  key     = "mine.key"
  name    = %q
  version = { configuration = jsonencode({ url = "https://x" }) }
}
`, name)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: config("Keyed"), ExpectError: regexp.MustCompile(`already has the key "someone.else"`)},
		},
	})
	// "twice" differs only by case: the exact-name filter keeps just "Twice", so it's adopted, not ambiguous.
	fake.AddIntegration("Twice", "")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps:                    []resource.TestStep{{Config: config("Twice"), ExpectError: regexp.MustCompile(`Several integrations have this name`)}},
	})
}

func TestVersionStatusRollsBackWithoutTheIntegrationFightingIt(t *testing.T) {
	fake := fakeortyx.New(t)
	base := func(url, status string) string {
		return fake.ProviderConfig() + fmt.Sprintf(`
resource "ortyx_integration" "x" {
  key     = "rollback.test"
  name    = "Rollback"
  version = { configuration = jsonencode({ url = %q }) }
}
%s`, url, status)
	}
	disable := `
resource "ortyx_integration_version_status" "v2" {
  integration_id = ortyx_integration.x.id
  version_number = 2
  enabled        = false
}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: base("https://one", "")},
			{Config: base("https://two", ""), Check: resource.TestCheckResourceAttr("ortyx_integration.x", "current_version_number", "2")},
			{ // Disable v2: flows fall back to v1; the integration doesn't republish v2's settings.
				Config: base("https://two", disable),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_integration_version_status.v2", "enabled", "false"),
					expectVersions(fake, "Rollback", 2, ""),
				),
			},
			{ // Still nothing to do on the next plan.
				Config:   base("https://two", disable),
				PlanOnly: true,
			},
			{ // Removing the status re-enables v2.
				Config: base("https://two", ""),
				Check: check(func() error {
					versions := versionsOf(fake, "Rollback")
					if !versions[1].Enabled {
						return fmt.Errorf("v2 wasn't re-enabled")
					}
					return nil
				}),
			},
		},
	})
}

func TestRoleMapsAbilityKeysAndRejectsUnknownOnes(t *testing.T) {
	fake := fakeortyx.New(t)
	config := func(abilities string) string {
		return fake.ProviderConfig() + fmt.Sprintf(`
resource "ortyx_role" "milsim_api" {
  name      = "milsim-api"
  abilities = %s
}

data "ortyx_role" "lookup" {
  name       = ortyx_role.milsim_api.name
  depends_on = [ortyx_role.milsim_api]
}
`, abilities)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: config(`["flows:read", "flws:create"]`), ExpectError: regexp.MustCompile(`Ortyx has no abilities flws:create`)},
			{
				Config: config(`["flows:read", "integrations:read"]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_role.milsim_api", "abilities.#", "2"),
					resource.TestCheckTypeSetElemAttr("ortyx_role.milsim_api", "abilities.*", "integrations:read"),
					resource.TestCheckResourceAttrPair("data.ortyx_role.lookup", "id", "ortyx_role.milsim_api", "id"),
				),
			},
			{Config: config(`["flows:read", "flows:trigger"]`), Check: resource.TestCheckTypeSetElemAttr("ortyx_role.milsim_api", "abilities.*", "flows:trigger")},
		},
	})
}

func TestAPIClientKeepsItsSecretAndRotatesOnRequest(t *testing.T) {
	fake := fakeortyx.New(t)
	config := func(rotation int) string {
		return fake.ProviderConfig() + fmt.Sprintf(`
resource "ortyx_role" "r" {
  name      = "milsim-api"
  abilities = ["flows:read"]
}

resource "ortyx_api_client" "milsim_api" {
  label     = "milsim-api"
  role_ids  = [ortyx_role.r.id]
  all_flows = true
  rotation  = %d
}

data "ortyx_organisation" "this" {}
`, rotation)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: config(0),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestMatchResourceAttr("ortyx_api_client.milsim_api", "client_secret", regexp.MustCompile(`^secret-\d+-1$`)),
					resource.TestCheckResourceAttr("ortyx_api_client.milsim_api", "role_ids.#", "1"),
					resource.TestCheckResourceAttrSet("ortyx_api_client.milsim_api", "token_url"),
					resource.TestCheckResourceAttr("data.ortyx_organisation.this", "name", "MilSim"),
				),
			},
			{Config: config(0), PlanOnly: true},
			{Config: config(1), Check: resource.TestMatchResourceAttr("ortyx_api_client.milsim_api", "client_secret", regexp.MustCompile(`^secret-\d+-2$`))},
		},
	})
}

// Write-only attributes need Terraform 1.11+; older versions skip this test.
func TestCredentialSendsTheSecretOnlyWhenItChanges(t *testing.T) {
	fake := fakeortyx.New(t)
	existing := fake.AddCredential("Discord bot", "DISCORD_BOT", "set-in-the-ui")
	config := func(secret string, version int) string {
		return fake.ProviderConfig() + fmt.Sprintf(`
resource "ortyx_credential" "discord_bot" {
  name              = "Discord bot"
  type              = "DISCORD_BOT"
  secret_wo         = %q
  secret_wo_version = %d
}

resource "ortyx_credential" "callback" {
  name          = "MilSim callback"
  type          = "OAUTH2_CLIENT_CREDENTIALS"
  configuration = { tokenUrl = "https://auth/token", clientId = "ortyx-automation" }
  secret_wo     = "callback-secret"
}

data "ortyx_credential" "lookup" {
  name       = "MilSim callback"
  depends_on = [ortyx_credential.callback]
}
`, secret, version)
	}
	writes := func(want int) resource.TestCheckFunc {
		return check(func() error {
			fake.Lock()
			defer fake.Unlock()
			if existing.SecretWrites != want {
				return fmt.Errorf("expected %d secret writes, got %d", want, existing.SecretWrites)
			}
			return nil
		})
	}
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_11_0)},
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{ // Adopts the UI credential (same id) and sends the secret from config.
				Config: config("token-1", 1),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ortyx_credential.discord_bot", "id", strconv.FormatInt(existing.ID, 10)),
					resource.TestCheckNoResourceAttr("ortyx_credential.discord_bot", "secret_wo"),
					resource.TestCheckResourceAttr("ortyx_credential.callback", "configuration.clientId", "ortyx-automation"),
					resource.TestCheckResourceAttr("data.ortyx_credential.lookup", "configured", "true"),
					writes(1),
					check(func() error {
						if existing.Secret != "token-1" {
							return fmt.Errorf("secret not replaced")
						}
						return nil
					}),
				),
			},
			{Config: config("token-1", 1), PlanOnly: true}, // unchanged secret: no diff
			{Config: config("token-2", 1), Check: writes(2)},
			{Config: config("token-2", 2), Check: writes(3)}, // bumped version re-sends the same secret
		},
	})
}
