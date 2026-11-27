package resources

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/client"
)

// privateSecretHash is the private-state key holding the SHA-256 of the last secret sent to Ortyx.
const privateSecretHash = "secret_sha256"

var credentialTypes = []string{"BEARER_TOKEN", "API_KEY", "BASIC_AUTH", "DISCORD_BOT", "OAUTH2_CLIENT_CREDENTIALS", "STRIPE_WEBHOOK"}

var (
	_ resource.ResourceWithConfigure   = &credentialResource{}
	_ resource.ResourceWithModifyPlan  = &credentialResource{}
	_ resource.ResourceWithImportState = &credentialResource{}
)

type credentialResource struct{ base }

func NewCredential() resource.Resource { return &credentialResource{} }

type credentialModel struct {
	ID              types.String `tfsdk:"id"`
	Name            types.String `tfsdk:"name"`
	Type            types.String `tfsdk:"type"`
	Enabled         types.Bool   `tfsdk:"enabled"`
	Configuration   types.Map    `tfsdk:"configuration"`
	SecretWO        types.String `tfsdk:"secret_wo"`
	SecretWOVersion types.Int64  `tfsdk:"secret_wo_version"`
	Configured      types.Bool   `tfsdk:"configured"`
}

func (r *credentialResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_credential"
}

func (r *credentialResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An encrypted credential. The name is its identity in the organisation: if one with this name " +
			"exists it's adopted (its settings and secret then come from Terraform). The secret is write-only " +
			"(Terraform 1.11+): it's sent to Ortyx and never stored in state; changing it re-sends it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, Description: "Identity within the organisation. Changing it creates a different credential.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"type": schema.StringAttribute{Required: true, Description: "One of " + fmt.Sprint(credentialTypes) + ".",
				Validators:    []validator.String{stringvalidator.OneOf(credentialTypes...)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"enabled": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true)},
			"configuration": schema.MapAttribute{Optional: true, Computed: true, ElementType: types.StringType,
				Default:     mapdefault.StaticValue(types.MapValueMust(types.StringType, map[string]attr.Value{})),
				Description: "Non-secret settings for the type: headerName (API_KEY), username (BASIC_AUTH), tokenUrl, clientId, scope, audience, clientAuthentication (OAUTH2_CLIENT_CREDENTIALS)."},
			"secret_wo": schema.StringAttribute{Required: true, Sensitive: true, WriteOnly: true,
				Description: "The secret, used as given. Write-only: never stored in plan or state. A changed value is detected by a hash kept in private state and re-sent."},
			"secret_wo_version": schema.Int64Attribute{Optional: true,
				Description: "Bump to re-send an unchanged secret (e.g. after it was changed directly in Ortyx)."},
			"configured": schema.BoolAttribute{Computed: true, Description: "Whether Ortyx holds a secret for this credential.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()}},
		},
	}
}

func (r *credentialResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return // destroy, or create (which always sends the secret)
	}
	var secret types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("secret_wo"), &secret)...)
	if resp.Diagnostics.HasError() {
		return
	}
	stored, diags := getPrivateString(ctx, req.Private, privateSecretHash)
	resp.Diagnostics.Append(diags...)
	if secret.IsUnknown() || (!secret.IsNull() && sha256Hex(secret.ValueString()) != stored) {
		// The secret isn't in state, so make the change visible through `configured` and let Update send it.
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("configured"), types.BoolUnknown())...)
		if stored != "" {
			resp.Diagnostics.AddAttributeWarning(path.Root("secret_wo"), "Credential secret changed",
				"The configured secret differs from the one Terraform last sent to Ortyx; the apply sends the new one.")
		}
	}
}

func (r *credentialResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, cfg credentialModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, diags := credentialBody(ctx, plan, cfg.SecretWO.ValueString())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	existing, err := r.client.FindCredentialsByName(ctx, body.Name)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't look up credentials", err.Error())
		return
	}
	var saved *client.Credential
	switch len(existing) {
	case 0:
		saved, err = r.client.CreateCredential(ctx, body)
	case 1:
		saved, err = r.client.UpdateCredential(ctx, existing[0].ID, body)
		if err == nil {
			resp.Diagnostics.AddWarning("Adopted an existing credential",
				fmt.Sprintf("Adopted existing credential %q (id %d); its secret and settings now come from Terraform.", body.Name, existing[0].ID))
		}
	default:
		ids := make([]int64, len(existing))
		for i, credential := range existing {
			ids[i] = credential.ID
		}
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Several credentials have this name",
			fmt.Sprintf("Credentials %s are all named %q. Rename or delete the extras, or `terraform import` the right one.", idList(ids), body.Name))
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't save the credential", err.Error())
		return
	}
	resp.Diagnostics.Append(setPrivateString(ctx, resp.Private, privateSecretHash, sha256Hex(cfg.SecretWO.ValueString()))...)
	resp.Diagnostics.Append(resp.State.Set(ctx, credentialState(ctx, plan, saved, &resp.Diagnostics))...)
}

func (r *credentialResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state credentialModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid id", err.Error())
		return
	}
	credential, err := r.client.GetCredential(ctx, id)
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the credential", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, credentialState(ctx, state, credential, &resp.Diagnostics))...)
}

func (r *credentialResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state, cfg credentialModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid id", err.Error())
		return
	}
	stored, diags := getPrivateString(ctx, req.Private, privateSecretHash)
	resp.Diagnostics.Append(diags...)
	hash := sha256Hex(cfg.SecretWO.ValueString())
	send := hash != stored || !plan.SecretWOVersion.Equal(state.SecretWOVersion)

	secret := ""
	if send {
		secret = cfg.SecretWO.ValueString()
	}
	body, diags := credentialBody(ctx, plan, secret)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	saved, err := r.client.UpdateCredential(ctx, id, body)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't update the credential", err.Error())
		return
	}
	if send {
		resp.Diagnostics.Append(setPrivateString(ctx, resp.Private, privateSecretHash, hash)...)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, credentialState(ctx, plan, saved, &resp.Diagnostics))...)
}

func (r *credentialResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state credentialModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid id", err.Error())
		return
	}
	if err := r.client.DeleteCredential(ctx, id); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Couldn't delete the credential", err.Error())
	}
}

// ImportState takes an id. The imported credential has no secret hash yet, so the first apply sends the secret.
func (r *credentialResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if _, err := parseID(req.ID); err != nil {
		resp.Diagnostics.AddError("Invalid import id", err.Error())
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func credentialBody(ctx context.Context, plan credentialModel, secret string) (client.Credential, diag.Diagnostics) {
	configuration := map[string]string{}
	diags := plan.Configuration.ElementsAs(ctx, &configuration, false)
	values := make(map[string]any, len(configuration))
	for key, value := range configuration {
		values[key] = value
	}
	return client.Credential{
		Name: plan.Name.ValueString(), Type: plan.Type.ValueString(), Enabled: plan.Enabled.ValueBool(),
		Configuration: values, Secret: secret,
	}, diags
}

func credentialState(ctx context.Context, prior credentialModel, credential *client.Credential, diags *diag.Diagnostics) credentialModel {
	values := make(map[string]attr.Value, len(credential.Configuration))
	for key, value := range credential.Configuration {
		if value == nil {
			continue
		}
		if text, ok := value.(string); ok {
			values[key] = types.StringValue(text)
		} else {
			values[key] = types.StringValue(fmt.Sprint(value))
		}
	}
	configuration, d := types.MapValue(types.StringType, values)
	diags.Append(d...)
	return credentialModel{
		ID:              types.StringValue(idString(credential.ID)),
		Name:            types.StringValue(credential.Name),
		Type:            types.StringValue(credential.Type),
		Enabled:         types.BoolValue(credential.Enabled),
		Configuration:   configuration,
		SecretWO:        types.StringNull(),
		SecretWOVersion: prior.SecretWOVersion,
		Configured:      types.BoolValue(credential.Configured),
	}
}
