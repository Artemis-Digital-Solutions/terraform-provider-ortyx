package resources

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/client"
)

var (
	_ resource.ResourceWithConfigure   = &roleResource{}
	_ resource.ResourceWithModifyPlan  = &roleResource{}
	_ resource.ResourceWithImportState = &roleResource{}
)

type roleResource struct{ base }

func NewRole() resource.Resource { return &roleResource{} }

type roleModel struct {
	ID        types.String `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	Key       types.String `tfsdk:"key"`
	Abilities types.Set    `tfsdk:"abilities"`
}

func (r *roleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_role"
}

func (r *roleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An organisation role: a named set of abilities, assigned to API clients. An existing role with " +
			"the same name is adopted on create.",
		Attributes: map[string]schema.Attribute{
			"id":   schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, Description: "Found by this name on create; renamed in place afterwards."},
			"key": schema.StringAttribute{Optional: true, Computed: true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"abilities": schema.SetAttribute{Required: true, ElementType: types.StringType,
				Description: "Ability keys, e.g. flows:read, integrations:read. Checked against the organisation's ability list when planning."},
		},
	}
}

// ModifyPlan checks the ability keys, so a typo fails at plan time rather than half-way through an apply.
func (r *roleResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || r.client == nil {
		return
	}
	var plan roleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || plan.Abilities.IsUnknown() {
		return
	}
	var keys []string
	resp.Diagnostics.Append(plan.Abilities.ElementsAs(ctx, &keys, true)...)
	if _, diags := r.abilityIDs(ctx, keys); diags.HasError() {
		resp.Diagnostics.Append(diags...)
	}
}

func (r *roleResource) abilityIDs(ctx context.Context, keys []string) ([]client.Ability, diag.Diagnostics) {
	var diags diag.Diagnostics
	all, err := r.client.Abilities(ctx)
	if err != nil {
		diags.AddError("Couldn't list abilities", err.Error())
		return nil, diags
	}
	byKey := make(map[string]int64, len(all))
	known := make([]string, 0, len(all))
	for _, ability := range all {
		byKey[ability.Key] = ability.ID
		known = append(known, ability.Key)
	}
	sort.Strings(known)
	var abilities []client.Ability
	var unknown []string
	for _, key := range keys {
		id, ok := byKey[key]
		if !ok {
			unknown = append(unknown, key)
			continue
		}
		abilities = append(abilities, client.Ability{ID: id})
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		diags.AddAttributeError(path.Root("abilities"), "Unknown abilities",
			fmt.Sprintf("Ortyx has no abilities %s. Known abilities: %s.", strings.Join(unknown, ", "), strings.Join(known, ", ")))
	}
	return abilities, diags
}

func (r *roleResource) body(ctx context.Context, plan roleModel) (client.Role, diag.Diagnostics) {
	var keys []string
	diags := plan.Abilities.ElementsAs(ctx, &keys, false)
	abilities, d := r.abilityIDs(ctx, keys)
	diags.Append(d...)
	role := client.Role{Name: plan.Name.ValueString(), Abilities: abilities}
	if !plan.Key.IsUnknown() && !plan.Key.IsNull() {
		role.Key = plan.Key.ValueString()
	}
	if role.Abilities == nil {
		role.Abilities = []client.Ability{}
	}
	return role, diags
}

func (r *roleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan roleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, diags := r.body(ctx, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	existing, err := r.client.FindRolesByName(ctx, body.Name)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't look up roles", err.Error())
		return
	}
	var saved *client.Role
	switch len(existing) {
	case 0:
		saved, err = r.client.CreateRole(ctx, body)
	case 1:
		if body.Key == "" {
			body.Key = existing[0].Key
		}
		saved, err = r.client.UpdateRole(ctx, existing[0].ID, body)
		if err == nil {
			resp.Diagnostics.AddWarning("Adopted an existing role",
				fmt.Sprintf("Adopted existing role %q (id %d); its abilities now come from Terraform.", body.Name, existing[0].ID))
		}
	default:
		ids := make([]int64, len(existing))
		for i, role := range existing {
			ids[i] = role.ID
		}
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Several roles have this name",
			fmt.Sprintf("Roles %s are all named %q. Rename or delete the extras, or `terraform import` the right one.", idList(ids), body.Name))
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't save the role", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, roleState(saved, &resp.Diagnostics))...)
}

func (r *roleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state roleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid id", err.Error())
		return
	}
	role, err := r.client.GetRole(ctx, id)
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the role", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, roleState(role, &resp.Diagnostics))...)
}

func (r *roleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state roleModel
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
	body, diags := r.body(ctx, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if body.Key == "" {
		body.Key = state.Key.ValueString()
	}
	saved, err := r.client.UpdateRole(ctx, id, body)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't update the role", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, roleState(saved, &resp.Diagnostics))...)
}

func (r *roleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state roleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := parseID(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid id", err.Error())
		return
	}
	if err := r.client.DeleteRole(ctx, id); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Couldn't delete the role", err.Error())
	}
}

func (r *roleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if _, err := parseID(req.ID); err != nil {
		resp.Diagnostics.AddError("Invalid import id", err.Error())
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func roleState(role *client.Role, diags *diag.Diagnostics) roleModel {
	keys := make([]attr.Value, 0, len(role.Abilities))
	for _, ability := range role.Abilities {
		keys = append(keys, types.StringValue(ability.Key))
	}
	abilities, d := types.SetValue(types.StringType, keys)
	diags.Append(d...)
	return roleModel{
		ID:        types.StringValue(idString(role.ID)),
		Name:      types.StringValue(role.Name),
		Key:       stringOrNull(role.Key),
		Abilities: abilities,
	}
}
