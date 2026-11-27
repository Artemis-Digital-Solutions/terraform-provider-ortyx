// Package datasources holds the Ortyx data sources: look-ups of things another configuration (or a person) manages.
package datasources

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/client"
)

type base struct{ client *client.Client }

func (b *base) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("expected *client.Client, got %T", req.ProviderData))
		return
	}
	b.client = c
}

func id(value int64) types.String { return types.StringValue(strconv.FormatInt(value, 10)) }

// one picks the single match of a name look-up, or explains why there isn't one.
func one[T any](kind, name string, found []T, idOf func(T) int64) (*T, string) {
	switch len(found) {
	case 0:
		return nil, fmt.Sprintf("No %s is named %q in this organisation.", kind, name)
	case 1:
		return &found[0], ""
	default:
		ids := make([]string, len(found))
		for i, item := range found {
			ids[i] = strconv.FormatInt(idOf(item), 10)
		}
		sort.Strings(ids)
		return nil, fmt.Sprintf("Several %ss are named %q (ids %s).", kind, name, strings.Join(ids, ", "))
	}
}

// ---- ortyx_organisation -----------------------------------------------------------------------------------------

type organisation struct{ base }

func NewOrganisation() datasource.DataSource { return &organisation{} }

type organisationModel struct {
	ID   types.String `tfsdk:"id"`
	Name types.String `tfsdk:"name"`
}

func (d *organisation) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organisation"
}

func (d *organisation) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The provider's organisation.",
		Attributes: map[string]schema.Attribute{
			"id":   schema.StringAttribute{Computed: true},
			"name": schema.StringAttribute{Computed: true},
		},
	}
}

func (d *organisation) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	found, err := d.client.GetOrganisation(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the organisation", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, organisationModel{ID: id(found.ID), Name: types.StringValue(found.Name)})...)
}

// ---- ortyx_credential -------------------------------------------------------------------------------------------

type credential struct{ base }

func NewCredential() datasource.DataSource { return &credential{} }

type credentialModel struct {
	Name       types.String `tfsdk:"name"`
	ID         types.String `tfsdk:"id"`
	Type       types.String `tfsdk:"type"`
	Enabled    types.Bool   `tfsdk:"enabled"`
	Configured types.Bool   `tfsdk:"configured"`
}

func (d *credential) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_credential"
}

func (d *credential) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A credential, by exact name. The secret is never returned.",
		Attributes: map[string]schema.Attribute{
			"name":       schema.StringAttribute{Required: true},
			"id":         schema.StringAttribute{Computed: true},
			"type":       schema.StringAttribute{Computed: true},
			"enabled":    schema.BoolAttribute{Computed: true},
			"configured": schema.BoolAttribute{Computed: true},
		},
	}
}

func (d *credential) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model credentialModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	found, err := d.client.FindCredentialsByName(ctx, model.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Couldn't look up credentials", err.Error())
		return
	}
	match, problem := one("credential", model.Name.ValueString(), found, func(c client.Credential) int64 { return c.ID })
	if match == nil {
		resp.Diagnostics.AddError("Credential not found", problem)
		return
	}
	model.ID, model.Type = id(match.ID), types.StringValue(match.Type)
	model.Enabled, model.Configured = types.BoolValue(match.Enabled), types.BoolValue(match.Configured)
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

// ---- ortyx_integration ------------------------------------------------------------------------------------------

type integration struct{ base }

func NewIntegration() datasource.DataSource { return &integration{} }

type integrationModel struct {
	Key                  types.String `tfsdk:"key"`
	ID                   types.String `tfsdk:"id"`
	Name                 types.String `tfsdk:"name"`
	Enabled              types.Bool   `tfsdk:"enabled"`
	CurrentVersionID     types.String `tfsdk:"current_version_id"`
	CurrentVersionNumber types.Int64  `tfsdk:"current_version_number"`
}

func (d *integration) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_integration"
}

func (d *integration) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An integration, by key, with the version flows currently resolve to.",
		Attributes: map[string]schema.Attribute{
			"key":                    schema.StringAttribute{Required: true},
			"id":                     schema.StringAttribute{Computed: true},
			"name":                   schema.StringAttribute{Computed: true},
			"enabled":                schema.BoolAttribute{Computed: true},
			"current_version_id":     schema.StringAttribute{Computed: true},
			"current_version_number": schema.Int64Attribute{Computed: true},
		},
	}
}

func (d *integration) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model integrationModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	found, err := d.client.GetIntegrationByKey(ctx, model.Key.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Couldn't find the integration", err.Error())
		return
	}
	model.ID, model.Name, model.Enabled = id(found.ID), types.StringValue(found.Name), types.BoolValue(found.Enabled)
	model.CurrentVersionID, model.CurrentVersionNumber = types.StringNull(), types.Int64Null()
	if found.CurrentVersion != nil {
		model.CurrentVersionID = id(found.CurrentVersion.ID)
		model.CurrentVersionNumber = types.Int64Value(found.CurrentVersion.VersionNumber)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

// ---- ortyx_role -------------------------------------------------------------------------------------------------

type role struct{ base }

func NewRole() datasource.DataSource { return &role{} }

type roleModel struct {
	Name      types.String `tfsdk:"name"`
	ID        types.String `tfsdk:"id"`
	Key       types.String `tfsdk:"key"`
	Abilities types.Set    `tfsdk:"abilities"`
}

func (d *role) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_role"
}

func (d *role) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A role, by exact name.",
		Attributes: map[string]schema.Attribute{
			"name":      schema.StringAttribute{Required: true},
			"id":        schema.StringAttribute{Computed: true},
			"key":       schema.StringAttribute{Computed: true},
			"abilities": schema.SetAttribute{Computed: true, ElementType: types.StringType},
		},
	}
}

func (d *role) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model roleModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	found, err := d.client.FindRolesByName(ctx, model.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Couldn't look up roles", err.Error())
		return
	}
	match, problem := one("role", model.Name.ValueString(), found, func(r client.Role) int64 { return r.ID })
	if match == nil {
		resp.Diagnostics.AddError("Role not found", problem)
		return
	}
	keys := make([]attr.Value, len(match.Abilities))
	for i, ability := range match.Abilities {
		keys[i] = types.StringValue(ability.Key)
	}
	abilities, diags := types.SetValue(types.StringType, keys)
	resp.Diagnostics.Append(diags...)
	model.ID, model.Abilities = id(match.ID), abilities
	model.Key = types.StringNull()
	if match.Key != "" {
		model.Key = types.StringValue(match.Key)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}
