package resources

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/client"
)

var _ resource.ResourceWithConfigure = &versionStatusResource{}

type versionStatusResource struct{ base }

func NewIntegrationVersionStatus() resource.Resource { return &versionStatusResource{} }

type versionStatusModel struct {
	ID            types.String `tfsdk:"id"`
	IntegrationID types.String `tfsdk:"integration_id"`
	VersionNumber types.Int64  `tfsdk:"version_number"`
	Enabled       types.Bool   `tfsdk:"enabled"`
	VersionID     types.String `tfsdk:"version_id"`
}

func (r *versionStatusResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_integration_version_status"
}

func (r *versionStatusResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "Enables or disables one integration version, e.g. to roll back: flows that reference the " +
			"integration by key use its newest enabled version. Removing this resource re-enables the version.",
		Attributes: map[string]schema.Attribute{
			"id":             schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"integration_id": schema.StringAttribute{Required: true, PlanModifiers: replace},
			"version_number": schema.Int64Attribute{Required: true, PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()}},
			"enabled":        schema.BoolAttribute{Required: true},
			"version_id":     schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		},
	}
}

func (r *versionStatusResource) find(ctx context.Context, model versionStatusModel) (int64, *client.IntegrationVersion, error) {
	integrationID, err := parseID(model.IntegrationID.ValueString())
	if err != nil {
		return 0, nil, err
	}
	versions, err := r.client.IntegrationVersions(ctx, integrationID)
	if err != nil {
		return integrationID, nil, err
	}
	for i := range versions {
		if versions[i].VersionNumber == model.VersionNumber.ValueInt64() {
			return integrationID, &versions[i], nil
		}
	}
	return integrationID, nil, nil
}

func (r *versionStatusResource) apply(ctx context.Context, model versionStatusModel) (versionStatusModel, error) {
	integrationID, version, err := r.find(ctx, model)
	if err != nil {
		return model, err
	}
	if version == nil {
		return model, fmt.Errorf("integration %d has no v%d", integrationID, model.VersionNumber.ValueInt64())
	}
	updated, err := r.client.SetIntegrationVersionEnabled(ctx, integrationID, version.ID, model.Enabled.ValueBool())
	if err != nil {
		return model, err
	}
	model.ID = types.StringValue(fmt.Sprintf("%d/%d", integrationID, model.VersionNumber.ValueInt64()))
	model.VersionID = types.StringValue(idString(version.ID))
	model.Enabled = types.BoolValue(updated.Enabled)
	return model, nil
}

func (r *versionStatusResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan versionStatusModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state, err := r.apply(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't set the version's status", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *versionStatusResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state versionStatusModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, version, err := r.find(ctx, state)
	if client.IsNotFound(err) || (err == nil && version == nil) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the integration's versions", err.Error())
		return
	}
	state.Enabled = types.BoolValue(version.Enabled)
	state.VersionID = types.StringValue(idString(version.ID))
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *versionStatusResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan versionStatusModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state, err := r.apply(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't set the version's status", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Delete re-enables the version: without this resource, a version is enabled (the default).
func (r *versionStatusResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state versionStatusModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || state.Enabled.ValueBool() {
		return
	}
	state.Enabled = types.BoolValue(true)
	if _, err := r.apply(ctx, state); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Couldn't re-enable the version", err.Error())
	}
}
