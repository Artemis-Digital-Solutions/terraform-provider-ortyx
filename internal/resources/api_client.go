package resources

import (
	"context"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/client"
)

var (
	_ resource.ResourceWithConfigure   = &apiClientResource{}
	_ resource.ResourceWithModifyPlan  = &apiClientResource{}
	_ resource.ResourceWithImportState = &apiClientResource{}
)

type apiClientResource struct{ base }

func NewAPIClient() resource.Resource { return &apiClientResource{} }

type apiClientModel struct {
	ID           types.String `tfsdk:"id"`
	Label        types.String `tfsdk:"label"`
	Enabled      types.Bool   `tfsdk:"enabled"`
	ExpiresAt    types.String `tfsdk:"expires_at"`
	RoleIDs      types.Set    `tfsdk:"role_ids"`
	AllFlows     types.Bool   `tfsdk:"all_flows"`
	FlowIDs      types.Set    `tfsdk:"flow_ids"`
	Rotation     types.Int64  `tfsdk:"rotation"`
	ClientID     types.String `tfsdk:"client_id"`
	ClientSecret types.String `tfsdk:"client_secret"`
	TokenURL     types.String `tfsdk:"token_url"`
}

func (r *apiClientResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_api_client"
}

func (r *apiClientResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	emptyIDs := types.SetValueMust(types.Int64Type, []attr.Value{})
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		Description: "An organisation API client (a Keycloak client-credentials identity). Ortyx shows the secret only " +
			"on create and rotation, so it's kept in state (sensitive): use an encrypted state backend.",
		Attributes: map[string]schema.Attribute{
			"id":         schema.StringAttribute{Computed: true, PlanModifiers: keep},
			"label":      schema.StringAttribute{Required: true},
			"enabled":    schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true)},
			"expires_at": schema.StringAttribute{Optional: true, Description: "RFC 3339 time after which the client stops working."},
			"role_ids": schema.SetAttribute{Optional: true, Computed: true, ElementType: types.Int64Type,
				Default: setdefault.StaticValue(emptyIDs), Description: "Ids of the roles (ortyx_role.x.id) giving the client its abilities."},
			"all_flows": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "Whether the client may trigger every flow."},
			"flow_ids": schema.SetAttribute{Optional: true, Computed: true, ElementType: types.Int64Type,
				Default: setdefault.StaticValue(emptyIDs), Description: "Flows the client may trigger when all_flows is false."},
			"rotation": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(0),
				Description: "Change (e.g. bump) to rotate the secret."},
			"client_id":     schema.StringAttribute{Computed: true, PlanModifiers: keep},
			"client_secret": schema.StringAttribute{Computed: true, Sensitive: true, PlanModifiers: keep},
			"token_url":     schema.StringAttribute{Computed: true, PlanModifiers: keep},
		},
	}
}

// ModifyPlan shows a new secret as unknown when the rotation counter changes.
func (r *apiClientResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, state apiClientModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if !resp.Diagnostics.HasError() && !plan.Rotation.Equal(state.Rotation) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("client_secret"), types.StringUnknown())...)
	}
	if !plan.ExpiresAt.IsNull() && !plan.ExpiresAt.IsUnknown() {
		if _, err := time.Parse(time.RFC3339, plan.ExpiresAt.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("expires_at"), "Not an RFC 3339 time", err.Error())
		}
	}
}

func (r *apiClientResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan apiClientModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	body := apiClientBody(ctx, plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	created, err := r.client.CreateAPIClient(ctx, body)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't create the API client", err.Error())
		return
	}
	state := apiClientState(plan, &created.Client, &resp.Diagnostics)
	state.ClientSecret = types.StringValue(created.ClientSecret)
	state.TokenURL = types.StringValue(created.TokenURL)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *apiClientResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state apiClientModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid id", err.Error())
		return
	}
	found, err := r.client.GetAPIClient(ctx, id)
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the API client", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, apiClientState(state, found, &resp.Diagnostics))...)
}

func (r *apiClientResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state apiClientModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	body := apiClientBody(ctx, plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid id", err.Error())
		return
	}
	updated, err := r.client.UpdateAPIClient(ctx, id, body)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't update the API client", err.Error())
		return
	}
	next := apiClientState(plan, updated, &resp.Diagnostics)
	next.ClientSecret, next.TokenURL = state.ClientSecret, state.TokenURL
	if !plan.Rotation.Equal(state.Rotation) {
		rotated, err := r.client.RotateAPIClientSecret(ctx, id)
		if err != nil {
			resp.Diagnostics.AddError("Couldn't rotate the API client's secret", err.Error())
			return
		}
		next.ClientSecret = types.StringValue(rotated.ClientSecret)
		next.TokenURL = types.StringValue(rotated.TokenURL)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
}

func (r *apiClientResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state apiClientModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid id", err.Error())
		return
	}
	if err := r.client.DeleteAPIClient(ctx, id); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Couldn't delete the API client", err.Error())
	}
}

// ImportState takes an id. The secret isn't known until the client is rotated (bump `rotation`).
func (r *apiClientResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if _, err := parseID(req.ID); err != nil {
		resp.Diagnostics.AddError("Invalid import id", err.Error())
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("rotation"), types.Int64Value(0))...)
}

func apiClientBody(ctx context.Context, plan apiClientModel, diags *diag.Diagnostics) client.APIClient {
	var roleIDs, flowIDs []int64
	diags.Append(plan.RoleIDs.ElementsAs(ctx, &roleIDs, false)...)
	diags.Append(plan.FlowIDs.ElementsAs(ctx, &flowIDs, false)...)
	if roleIDs == nil {
		roleIDs = []int64{}
	}
	if flowIDs == nil {
		flowIDs = []int64{}
	}
	body := client.APIClient{Label: plan.Label.ValueString(), Enabled: plan.Enabled.ValueBool(), RoleIDs: roleIDs,
		AllFlows: plan.AllFlows.ValueBool(), FlowIDs: flowIDs}
	if !plan.ExpiresAt.IsNull() && plan.ExpiresAt.ValueString() != "" {
		expires := plan.ExpiresAt.ValueString()
		body.ExpiresAt = &expires
	}
	return body
}

func apiClientState(prior apiClientModel, found *client.APIClient, diags *diag.Diagnostics) apiClientModel {
	ids := func(values []int64) types.Set {
		elements := make([]attr.Value, len(values))
		for i, value := range values {
			elements[i] = types.Int64Value(value)
		}
		set, d := types.SetValue(types.Int64Type, elements)
		diags.Append(d...)
		return set
	}
	expires := prior.ExpiresAt
	if found.ExpiresAt == nil {
		expires = types.StringNull()
	} else if prior.ExpiresAt.IsNull() || !sameInstant(prior.ExpiresAt.ValueString(), *found.ExpiresAt) {
		expires = types.StringValue(*found.ExpiresAt)
	}
	rotation := prior.Rotation
	if rotation.IsNull() || rotation.IsUnknown() {
		rotation = types.Int64Value(0)
	}
	return apiClientModel{
		ID:           types.StringValue(idString(found.ID)),
		Label:        types.StringValue(found.Label),
		Enabled:      types.BoolValue(found.Enabled),
		ExpiresAt:    expires,
		RoleIDs:      ids(found.RoleIDs),
		AllFlows:     types.BoolValue(found.AllFlows),
		FlowIDs:      ids(found.FlowIDs),
		Rotation:     rotation,
		ClientID:     types.StringValue(found.ClientID),
		ClientSecret: nullIfUnknown(prior.ClientSecret),
		TokenURL:     nullIfUnknown(prior.TokenURL),
	}
}

func sameInstant(a, b string) bool {
	left, errA := time.Parse(time.RFC3339, a)
	right, errB := time.Parse(time.RFC3339, b)
	return errA == nil && errB == nil && left.Equal(right)
}

func nullIfUnknown(value types.String) types.String {
	if value.IsUnknown() {
		return types.StringNull()
	}
	return value
}
