// Package provider is the Ortyx Terraform provider: configuration, and the list of resources and data sources.
package provider

import (
	"context"
	"os"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/client"
	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/datasources"
	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/resources"
)

var _ provider.Provider = &ortyxProvider{}

type ortyxProvider struct{ version string }

// New returns a provider factory for providerserver.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &ortyxProvider{version: version} }
}

type config struct {
	Endpoint       types.String `tfsdk:"endpoint"`
	OrganisationID types.Int64  `tfsdk:"organisation_id"`
	TokenURL       types.String `tfsdk:"token_url"`
	ClientID       types.String `tfsdk:"client_id"`
	ClientSecret   types.String `tfsdk:"client_secret"`
}

func (p *ortyxProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "ortyx"
	resp.Version = p.version
}

func (p *ortyxProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an Ortyx organisation's credentials, integrations, roles, API clients and flows. " +
			"Authenticates as an organisation API client (Keycloak client credentials).",
		Attributes: map[string]schema.Attribute{
			"endpoint":        schema.StringAttribute{Optional: true, Description: "Ortyx API URL, e.g. https://api.ortyx.cloud. Env: ORTYX_ENDPOINT."},
			"organisation_id": schema.Int64Attribute{Optional: true, Description: "The organisation every resource belongs to. Env: ORTYX_ORGANISATION_ID."},
			"token_url":       schema.StringAttribute{Optional: true, Description: "Keycloak token endpoint for the API client. Env: ORTYX_TOKEN_URL."},
			"client_id":       schema.StringAttribute{Optional: true, Description: "The Terraform API client's id. Env: ORTYX_CLIENT_ID."},
			"client_secret":   schema.StringAttribute{Optional: true, Sensitive: true, Description: "The Terraform API client's secret. Env: ORTYX_CLIENT_SECRET."},
		},
	}
}

func (p *ortyxProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg config
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	for name, value := range map[string]interface{ IsUnknown() bool }{
		"endpoint": cfg.Endpoint, "organisation_id": cfg.OrganisationID, "token_url": cfg.TokenURL,
		"client_id": cfg.ClientID, "client_secret": cfg.ClientSecret,
	} {
		if value.IsUnknown() {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Unknown provider setting",
				"The Ortyx provider's "+name+" must be known when planning; it can't come from a resource created in the same apply.")
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	organisationID := cfg.OrganisationID.ValueInt64()
	if cfg.OrganisationID.IsNull() {
		if env := os.Getenv("ORTYX_ORGANISATION_ID"); env != "" {
			parsed, err := strconv.ParseInt(env, 10, 64)
			if err != nil {
				resp.Diagnostics.AddAttributeError(path.Root("organisation_id"), "Invalid ORTYX_ORGANISATION_ID", "It must be a whole number, got "+strconv.Quote(env)+".")
				return
			}
			organisationID = parsed
		}
	}
	c, err := client.New(client.Config{
		Endpoint:       orEnv(cfg.Endpoint, "ORTYX_ENDPOINT"),
		OrganisationID: organisationID,
		TokenURL:       orEnv(cfg.TokenURL, "ORTYX_TOKEN_URL"),
		ClientID:       orEnv(cfg.ClientID, "ORTYX_CLIENT_ID"),
		ClientSecret:   orEnv(cfg.ClientSecret, "ORTYX_CLIENT_SECRET"),
		UserAgent:      "terraform-provider-ortyx/" + p.version,
	})
	if err != nil {
		resp.Diagnostics.AddError("Ortyx provider isn't configured", err.Error())
		return
	}
	resp.ResourceData = c
	resp.DataSourceData = c
}

func orEnv(value types.String, env string) string {
	if !value.IsNull() && value.ValueString() != "" {
		return value.ValueString()
	}
	return os.Getenv(env)
}

func (p *ortyxProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		resources.NewCredential,
		resources.NewIntegration,
		resources.NewIntegrationVersionStatus,
		resources.NewRole,
		resources.NewAPIClient,
		resources.NewFlow,
	}
}

func (p *ortyxProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		datasources.NewOrganisation,
		datasources.NewCredential,
		datasources.NewIntegration,
		datasources.NewRole,
		datasources.NewFlowSpec,
	}
}
