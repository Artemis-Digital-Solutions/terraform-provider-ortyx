package resources

import (
	"context"
	"fmt"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/client"
	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/jsonnorm"
)

// privateManagedVersion is the private-state key holding the id of the version Terraform last published or adopted.
// A newer current version means someone published outside Terraform.
const privateManagedVersion = "managed_version_id"

var integrationKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_.-]{1,99}$`)

var (
	_ resource.ResourceWithConfigure   = &integrationResource{}
	_ resource.ResourceWithModifyPlan  = &integrationResource{}
	_ resource.ResourceWithImportState = &integrationResource{}
)

type integrationResource struct{ base }

func NewIntegration() resource.Resource { return &integrationResource{} }

type integrationModel struct {
	ID                   types.String             `tfsdk:"id"`
	Name                 types.String             `tfsdk:"name"`
	Key                  types.String             `tfsdk:"key"`
	Description          types.String             `tfsdk:"description"`
	Enabled              types.Bool               `tfsdk:"enabled"`
	Version              *integrationVersionModel `tfsdk:"version"`
	CurrentVersionID     types.String             `tfsdk:"current_version_id"`
	CurrentVersionNumber types.Int64              `tfsdk:"current_version_number"`
	Versions             types.List               `tfsdk:"versions"`
}

type integrationVersionModel struct {
	ExecutionType types.String         `tfsdk:"execution_type"`
	Configuration jsontypes.Normalized `tfsdk:"configuration"`
	InputSchema   jsontypes.Normalized `tfsdk:"input_schema"`
	OutputSchema  jsontypes.Normalized `tfsdk:"output_schema"`
}

func (r *integrationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_integration"
}

func (r *integrationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An integration and its settings. The name is its identity in the organisation: an existing " +
			"integration with this name is adopted. Changed settings publish a new version (old versions are kept); " +
			"a version published outside Terraform shows as drift and is replaced by a new one on the next apply.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, Description: "Identity within the organisation. Renaming means a different integration.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"key": schema.StringAttribute{Required: true,
				Description: "Stable key flows use to reference the integration (lower-case letters, digits, '.', '_', '-'). Can't be changed in Ortyx, so changing it replaces the integration.",
				Validators: []validator.String{stringvalidator.RegexMatches(integrationKeyPattern,
					"must be lower-case letters, digits, '.', '_' or '-', starting with a letter (2-100 characters)")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"description": schema.StringAttribute{Optional: true},
			"enabled":     schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true)},
			"version": schema.SingleNestedAttribute{Required: true,
				Description: "The settings of the current version. A change publishes the next version.",
				Attributes: map[string]schema.Attribute{
					"execution_type": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("HTTP")},
					"configuration": schema.StringAttribute{Required: true, CustomType: jsontypes.NormalizedType{},
						Description: "JSON object (use jsonencode). Key order and formatting don't matter."},
					"input_schema":  schema.StringAttribute{Optional: true, CustomType: jsontypes.NormalizedType{}, Description: "JSON object."},
					"output_schema": schema.StringAttribute{Optional: true, CustomType: jsontypes.NormalizedType{}, Description: "JSON object."},
				},
			},
			"current_version_id": schema.StringAttribute{Computed: true, Description: "The version flows resolve to (newest enabled).",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"current_version_number": schema.Int64Attribute{Computed: true,
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
			"versions": schema.ListAttribute{Computed: true, ElementType: types.Int64Type, Description: "Every version number, newest first.",
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()}},
		},
	}
}

// ModifyPlan marks the version outputs unknown when the settings will publish a new version.
func (r *integrationResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, state integrationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || plan.Version == nil {
		return
	}
	if !sameVersion(plan.Version, state.Version) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("current_version_id"), types.StringUnknown())...)
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("current_version_number"), types.Int64Unknown())...)
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("versions"), types.ListUnknown(types.Int64Type))...)
	}
}

func (r *integrationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan integrationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	version, diags := versionBody(plan.Version)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	name, key := plan.Name.ValueString(), plan.Key.ValueString()

	existing, err := r.client.FindIntegrationsByName(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't look up integrations", err.Error())
		return
	}
	var integration *client.Integration
	switch len(existing) {
	case 0:
		if integration, err = r.client.CreateIntegration(ctx, integrationBody(plan)); err != nil {
			resp.Diagnostics.AddError("Couldn't create the integration", err.Error())
			return
		}
		version.Note = "terraform: created"
	case 1:
		found := existing[0]
		if found.Key != "" && found.Key != key {
			resp.Diagnostics.AddAttributeError(path.Root("key"), "The existing integration has a different key",
				fmt.Sprintf("Integration %q (id %d) already has the key %q, and keys can't be changed because flows reference them. "+
					"Set key = %q, or rename one of the integrations.", name, found.ID, found.Key, found.Key))
			return
		}
		if integration, err = r.client.UpdateIntegration(ctx, found.ID, integrationBody(plan)); err != nil {
			resp.Diagnostics.AddError("Couldn't adopt the integration", err.Error())
			return
		}
		if found.CurrentVersion != nil {
			version.Note = fmt.Sprintf("terraform: adopted; replaced v%d (set up outside Terraform)", found.CurrentVersion.VersionNumber)
		} else {
			version.Note = "terraform: adopted"
		}
	default:
		ids := make([]int64, len(existing))
		for i, integration := range existing {
			ids[i] = integration.ID
		}
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Several integrations have this name",
			fmt.Sprintf("Integrations %s are all named %q. Rename or delete the extras, or `terraform import` the right one.", idList(ids), name))
		return
	}

	published, created, err := r.client.PublishIntegrationVersion(ctx, integration.ID, version, true)
	if err != nil {
		// The integration exists now; keep it in state so the next apply retries the version instead of adopting.
		resp.Diagnostics.AddError("Couldn't publish the integration's version", err.Error())
		resp.Diagnostics.Append(resp.State.Set(ctx, r.state(ctx, plan, integration, nil, nil, &resp.Diagnostics))...)
		return
	}
	if len(existing) == 1 {
		previous := existing[0].CurrentVersion
		switch {
		case created && previous != nil:
			resp.Diagnostics.AddWarning("Adopted an existing integration",
				fmt.Sprintf("Adopted existing integration %q (id %d): published v%d, replacing v%d, which was set up outside Terraform. Previous versions are kept.",
					name, integration.ID, published.VersionNumber, previous.VersionNumber))
		case created:
			resp.Diagnostics.AddWarning("Adopted an existing integration",
				fmt.Sprintf("Adopted existing integration %q (id %d), which had no enabled version: published v%d.", name, integration.ID, published.VersionNumber))
		default:
			resp.Diagnostics.AddWarning("Adopted an existing integration",
				fmt.Sprintf("Adopted existing integration %q (id %d); its current version v%d already matches the configuration, so nothing was published.",
					name, integration.ID, published.VersionNumber))
		}
	}
	resp.Diagnostics.Append(setPrivateString(ctx, resp.Private, privateManagedVersion, idString(published.ID))...)
	resp.Diagnostics.Append(resp.State.Set(ctx, r.state(ctx, plan, integration, published, nil, &resp.Diagnostics))...)
}

func (r *integrationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state integrationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid id", err.Error())
		return
	}
	integration, err := r.client.GetIntegration(ctx, id)
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the integration", err.Error())
		return
	}
	versions, err := r.client.IntegrationVersions(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the integration's versions", err.Error())
		return
	}
	managed, diags := getPrivateString(ctx, req.Private, privateManagedVersion)
	resp.Diagnostics.Append(diags...)

	// What the config is compared with: the current (newest enabled) version, except when the newest version is the
	// one Terraform published and it's been disabled (ortyx_integration_version_status or the UI): that's a rollback
	// in progress, not drift, so it isn't replaced.
	target := integration.CurrentVersion
	if len(versions) > 0 && idString(versions[0].ID) == managed && !versions[0].Enabled {
		target = &versions[0]
	}
	if managed == "" && target != nil {
		// Imported, or state from before private state was kept: what's there now is the baseline.
		resp.Diagnostics.Append(setPrivateString(ctx, resp.Private, privateManagedVersion, idString(target.ID))...)
	}
	next := r.state(ctx, state, integration, target, versions, &resp.Diagnostics)
	if target == nil {
		// No enabled version: the config can't match anything, so the next apply publishes one.
		next.Version = &integrationVersionModel{ExecutionType: types.StringValue("HTTP"), Configuration: jsontypes.NewNormalizedValue("{}"),
			InputSchema: jsontypes.NewNormalizedNull(), OutputSchema: jsontypes.NewNormalizedNull()}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
}

func (r *integrationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state integrationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid id", err.Error())
		return
	}

	integration, err := r.client.GetIntegration(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the integration", err.Error())
		return
	}
	if !plan.Description.Equal(state.Description) || !plan.Enabled.Equal(state.Enabled) || integration.Key != plan.Key.ValueString() {
		if integration, err = r.client.UpdateIntegration(ctx, id, integrationBody(plan)); err != nil {
			resp.Diagnostics.AddError("Couldn't update the integration", err.Error())
			return
		}
	}

	var current *client.IntegrationVersion = integration.CurrentVersion
	if !sameVersion(plan.Version, state.Version) || current == nil {
		version, diags := versionBody(plan.Version)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}
		managed, diags := getPrivateString(ctx, req.Private, privateManagedVersion)
		resp.Diagnostics.Append(diags...)
		drifted := current != nil && managed != "" && idString(current.ID) != managed
		switch {
		case drifted:
			version.Note = fmt.Sprintf("terraform: replaced v%d (published outside Terraform)", current.VersionNumber)
		case current == nil:
			version.Note = "terraform: no enabled version"
		default:
			version.Note = "terraform: configuration changed"
		}
		published, created, err := r.client.PublishIntegrationVersion(ctx, id, version, true)
		if err != nil {
			resp.Diagnostics.AddError("Couldn't publish the integration's version", err.Error())
			return
		}
		if drifted && created {
			resp.Diagnostics.AddWarning("Replaced a version published outside Terraform",
				fmt.Sprintf("Integration %q: v%d was published outside Terraform; published v%d from the configuration on top of it. Previous versions are kept.",
					plan.Name.ValueString(), current.VersionNumber, published.VersionNumber))
		}
		current = published
		resp.Diagnostics.Append(setPrivateString(ctx, resp.Private, privateManagedVersion, idString(published.ID))...)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, r.state(ctx, plan, integration, current, nil, &resp.Diagnostics))...)
}

func (r *integrationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state integrationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid id", err.Error())
		return
	}
	// Ortyx refuses (409) while flows use the integration, naming them; that's left as an error on purpose.
	if err := r.client.DeleteIntegration(ctx, id); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Couldn't delete the integration", err.Error())
	}
}

func (r *integrationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if _, err := parseID(req.ID); err != nil {
		resp.Diagnostics.AddError("Invalid import id", err.Error())
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// state builds the Terraform state: names and computed values from Ortyx, version settings from Ortyx but keeping
// the prior text when it's the same JSON (so formatting in the config never shows as a change).
// versions is the version list when the caller already has it (nil fetches it).
func (r *integrationResource) state(ctx context.Context, prior integrationModel, integration *client.Integration, version *client.IntegrationVersion, versions []client.IntegrationVersion, diags *diag.Diagnostics) integrationModel {
	next := integrationModel{
		ID:                   types.StringValue(idString(integration.ID)),
		Name:                 types.StringValue(integration.Name),
		Key:                  stringOrNull(integration.Key),
		Description:          stringOrNull(integration.Description),
		Enabled:              types.BoolValue(integration.Enabled),
		Version:              nil, // no version known: the next plan shows the settings to publish
		CurrentVersionID:     types.StringNull(),
		CurrentVersionNumber: types.Int64Null(),
		Versions:             prior.Versions,
	}
	if version != nil {
		next.CurrentVersionID = types.StringValue(idString(version.ID))
		next.CurrentVersionNumber = types.Int64Value(version.VersionNumber)
		next.Version = &integrationVersionModel{
			ExecutionType: types.StringValue(version.ExecutionType),
			Configuration: keepPriorJSON(priorField(prior.Version, "configuration"), version.Configuration, false, diags),
			InputSchema:   keepPriorJSON(priorField(prior.Version, "input_schema"), version.InputSchema, true, diags),
			OutputSchema:  keepPriorJSON(priorField(prior.Version, "output_schema"), version.OutputSchema, true, diags),
		}
	}
	if versions == nil {
		var err error
		if versions, err = r.client.IntegrationVersions(ctx, integration.ID); err != nil {
			diags.AddWarning("Couldn't list the integration's versions", err.Error())
		}
	}
	next.Versions = versionNumbers(versions, diags)
	return next
}

func priorField(version *integrationVersionModel, field string) jsontypes.Normalized {
	if version == nil {
		return jsontypes.NewNormalizedNull()
	}
	switch field {
	case "configuration":
		return version.Configuration
	case "input_schema":
		return version.InputSchema
	default:
		return version.OutputSchema
	}
}

// keepPriorJSON returns the prior value when it's the same JSON as remote, else remote as canonical JSON. An empty
// remote object stays null when the prior value was null (an optional schema that isn't set).
func keepPriorJSON(prior jsontypes.Normalized, remote map[string]any, optional bool, diags *diag.Diagnostics) jsontypes.Normalized {
	if remote == nil {
		remote = map[string]any{}
	}
	if optional && len(remote) == 0 && (prior.IsNull() || prior.IsUnknown()) {
		return jsontypes.NewNormalizedNull()
	}
	if !prior.IsNull() && !prior.IsUnknown() {
		if priorObject, err := jsonnorm.Object(prior.ValueString()); err == nil && jsonnorm.Equal(priorObject, remote) {
			return prior
		}
	}
	text, err := jsonnorm.Canonical(remote)
	if err != nil {
		diags.AddError("Couldn't encode the version's settings", err.Error())
		return prior
	}
	return jsontypes.NewNormalizedValue(text)
}

func sameVersion(a, b *integrationVersionModel) bool {
	if a == nil || b == nil {
		return a == b
	}
	if !a.ExecutionType.Equal(b.ExecutionType) {
		return false
	}
	for _, pair := range [][2]jsontypes.Normalized{{a.Configuration, b.Configuration}, {a.InputSchema, b.InputSchema}, {a.OutputSchema, b.OutputSchema}} {
		if pair[0].IsUnknown() || pair[1].IsUnknown() {
			return false
		}
		if !jsonnorm.EqualText(pair[0].ValueString(), pair[1].ValueString()) {
			return false
		}
	}
	return true
}

func versionBody(version *integrationVersionModel) (client.IntegrationVersion, diag.Diagnostics) {
	var diags diag.Diagnostics
	parse := func(field string, value jsontypes.Normalized) map[string]any {
		if value.IsNull() || value.IsUnknown() {
			return map[string]any{}
		}
		object, err := jsonnorm.Object(value.ValueString())
		if err != nil {
			diags.AddAttributeError(path.Root("version").AtName(field), "Not a JSON object", err.Error())
		}
		return object
	}
	body := client.IntegrationVersion{
		ExecutionType: version.ExecutionType.ValueString(),
		Enabled:       true,
		Configuration: parse("configuration", version.Configuration),
		InputSchema:   parse("input_schema", version.InputSchema),
		OutputSchema:  parse("output_schema", version.OutputSchema),
	}
	if body.ExecutionType == "" {
		body.ExecutionType = "HTTP"
	}
	return body, diags
}

func integrationBody(plan integrationModel) client.Integration {
	return client.Integration{
		Name: plan.Name.ValueString(), Key: plan.Key.ValueString(),
		Description: plan.Description.ValueString(), Enabled: plan.Enabled.ValueBool(),
	}
}

func versionNumbers(versions []client.IntegrationVersion, diags *diag.Diagnostics) types.List {
	values := make([]attr.Value, len(versions))
	for i, version := range versions {
		values[i] = types.Int64Value(version.VersionNumber)
	}
	list, d := types.ListValue(types.Int64Type, values)
	diags.Append(d...)
	return list
}

func stringOrNull(value string) types.String {
	if value == "" {
		return types.StringNull()
	}
	return types.StringValue(value)
}
