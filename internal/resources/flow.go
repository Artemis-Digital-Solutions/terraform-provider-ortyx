package resources

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/client"
	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/jsonnorm"
)

// flowKeyPattern is the integration key slug (§2.5: "same slug rules as integration keys").
var flowKeyPattern = integrationKeyPattern

const managingTool = "terraform"

var (
	_ resource.ResourceWithConfigure        = &flowResource{}
	_ resource.ResourceWithModifyPlan       = &flowResource{}
	_ resource.ResourceWithImportState      = &flowResource{}
	_ resource.ResourceWithConfigValidators = &flowResource{}
)

type flowResource struct{ base }

func NewFlow() resource.Resource { return &flowResource{} }

type flowModel struct {
	ID               types.String `tfsdk:"id"`
	Key              types.String `tfsdk:"key"`
	Name             types.String `tfsdk:"name"`
	Description      types.String `tfsdk:"description"`
	ExternalRef      types.String `tfsdk:"external_ref"`
	Spec             flowJSON     `tfsdk:"spec"`
	Graph            flowJSON     `tfsdk:"graph"`
	Publish          types.Bool   `tfsdk:"publish"`
	Managed          types.Bool   `tfsdk:"managed"`
	SourceURL        types.String `tfsdk:"source_url"`
	DeleteOnDestroy  types.Bool   `tfsdk:"delete_on_destroy"`
	FlowID           types.Int64  `tfsdk:"flow_id"`
	TriggerKey       types.String `tfsdk:"trigger_key"`
	TriggerURL       types.String `tfsdk:"trigger_url"`
	PublishedVersion types.Int64  `tfsdk:"published_version"`
	CompiledGraph    types.String `tfsdk:"compiled_graph"`
}

func (r *flowResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_flow"
}

func (r *flowResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keepState := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		Description: "An automation flow, identified by its key and written with one idempotent upsert " +
			"(PUT /flows/by-key/{key}). The definition is a flow spec (compiled by Ortyx; see data.ortyx_flow_spec) or a " +
			"graph exported from the builder. It's validated against the organisation during plan. A version published " +
			"outside Terraform, or a Detach in the builder, shows as drift and is replaced on the next apply.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "The flow's id.", PlanModifiers: keepState},
			"key": schema.StringAttribute{Required: true,
				Description: "Identity of the flow (lower-case letters, digits, '.', '_', '-'). Can't be changed in Ortyx, so changing it replaces the flow.",
				Validators: []validator.String{stringvalidator.RegexMatches(flowKeyPattern,
					"must be lower-case letters, digits, '.', '_' or '-', starting with a letter (2-100 characters)")},
				// A flow imported by id has no key yet: the first apply gives it one in place.
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplaceIf(
					func(_ context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
						resp.RequiresReplace = !req.StateValue.IsNull()
					}, "Changing the key replaces the flow.", "Changing the key replaces the flow.")}},
			"name":         schema.StringAttribute{Required: true},
			"description":  schema.StringAttribute{Optional: true},
			"external_ref": schema.StringAttribute{Optional: true, Description: "Optional grouping tag, e.g. tenant:acme."},
			"spec": schema.StringAttribute{Optional: true, CustomType: flowJSONType{},
				Description: "The flow spec as JSON: data.ortyx_flow_spec's json, or jsonencode({ specVersion = 1, trigger = {...}, steps = [...] }). " +
					"Exactly one of spec or graph. Compared as JSON: a change of formatting or key order alone writes nothing."},
			"graph": schema.StringAttribute{Optional: true, CustomType: flowJSONType{graph: true},
				Description: "A graph ({nodes, edges}) as JSON, e.g. file(\"dunning.graph.json\") exported from the builder. " +
					"Exactly one of spec or graph. Compared as JSON ignoring layout (`ui`) and trigger keys: a change to those alone writes nothing."},
			"publish": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				Description: "Publish the definition (default). false saves it as the flow's draft only."},
			"managed": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				Description: "Mark the flow as managed by Terraform, which makes it read-only in the builder (default). A Detach in the builder shows as drift and is undone by the next apply."},
			"source_url": schema.StringAttribute{Optional: true, Description: "Link to this configuration, shown in the builder's \"Managed by terraform\" banner."},
			"delete_on_destroy": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "On destroy, delete the flow for good instead of archiving it (default false: archive)."},
			"flow_id": schema.Int64Attribute{Computed: true, Description: "The flow's id, as a number.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
			"trigger_key": schema.StringAttribute{Computed: true, PlanModifiers: keepState,
				Description: "The trigger's key. Stable for a flow key, so recompiling never changes it."},
			"trigger_url": schema.StringAttribute{Computed: true, PlanModifiers: keepState, Description: "The URL callers POST to."},
			"published_version": schema.Int64Attribute{Computed: true, Description: "The active version's number (null before anything is published).",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
			"compiled_graph": schema.StringAttribute{Computed: true, PlanModifiers: keepState,
				Description: "The graph Ortyx compiled (JSON), for debugging and outputs."},
		},
	}
}

func (r *flowResource) ConfigValidators(context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{resourcevalidator.ExactlyOneOf(path.MatchRoot("spec"), path.MatchRoot("graph"))}
}

// definition returns the configured definition's kind ("spec" or "graph") and value.
func (m flowModel) definition() (string, flowJSON) {
	if !m.Graph.IsNull() {
		return "graph", m.Graph
	}
	return "spec", m.Spec
}

// ModifyPlan validates the definition against the organisation (POST /flows/validate) whenever it's going to be
// sent, so a broken flow fails the plan with the error on its step. It also marks the outputs a write changes as
// unknown.
func (r *flowResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan flowModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	creating := req.State.Raw.IsNull()
	var state flowModel
	if !creating {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	definitionChanged := creating || !sameDefinitionValue(plan.Spec, state.Spec) || !sameDefinitionValue(plan.Graph, state.Graph)
	if !creating && (definitionChanged || flowSettingsChanged(plan, state)) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("published_version"), types.Int64Unknown())...)
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("compiled_graph"), types.StringUnknown())...)
		// A graph may rename its trigger node, and a flow imported by id has no trigger key in state yet.
		if (definitionChanged && !plan.Graph.IsNull()) || state.TriggerKey.IsNull() {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("trigger_key"), types.StringUnknown())...)
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("trigger_url"), types.StringUnknown())...)
		}
	}
	if !definitionChanged && !creating && !flowSettingsChanged(plan, state) {
		return
	}

	kind, value := plan.definition()
	if value.IsUnknown() || value.IsNull() || r.client == nil {
		return // e.g. a credential id created in the same apply: checked when the apply re-plans, and by the upsert
	}
	definition, err := jsonnorm.Object(value.ValueString())
	if err != nil {
		return // the attribute's own validation reports it
	}
	result, err := r.client.ValidateFlow(ctx, kind, definition)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't validate the flow", err.Error())
		return
	}
	addIssues(&resp.Diagnostics, kind, result.Errors, result.Warnings)
}

// addIssues turns Ortyx's validation issues into diagnostics on the spec (or graph) attribute.
func addIssues(diags *diag.Diagnostics, kind string, errs, warnings []client.FlowIssue) {
	for _, issue := range errs {
		diags.AddAttributeError(path.Root(kind), "Invalid flow "+kind, issue.String())
	}
	for _, issue := range warnings {
		diags.AddAttributeWarning(path.Root(kind), "Flow "+kind+" warning", issue.String())
	}
}

func sameDefinitionValue(a, b flowJSON) bool {
	if a.IsUnknown() || b.IsUnknown() {
		return false
	}
	if a.IsNull() || b.IsNull() {
		return a.IsNull() == b.IsNull()
	}
	return sameDefinitionText(a.ValueString(), b.ValueString(), a.graph)
}

func flowSettingsChanged(plan, state flowModel) bool {
	return !plan.Key.Equal(state.Key) || !plan.Name.Equal(state.Name) || !plan.Description.Equal(state.Description) ||
		!plan.ExternalRef.Equal(state.ExternalRef) || !plan.Publish.Equal(state.Publish) || !plan.Managed.Equal(state.Managed) ||
		!plan.SourceURL.Equal(state.SourceURL)
}

func (r *flowResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan flowModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.upsert(ctx, plan, nil, &resp.State, &resp.Diagnostics)
}

func (r *flowResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state flowModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !flowSettingsChanged(plan, state) && sameDefinitionValue(plan.Spec, state.Spec) && sameDefinitionValue(plan.Graph, state.Graph) {
		// Only the text changed (formatting, key order, or a graph's layout and trigger keys): nothing to write.
		next := plan
		next.ID, next.FlowID, next.TriggerKey, next.TriggerURL = state.ID, state.FlowID, state.TriggerKey, state.TriggerURL
		next.PublishedVersion, next.CompiledGraph = state.PublishedVersion, state.CompiledGraph
		resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
		return
	}
	var flowID *int64
	if !state.FlowID.IsNull() && !state.FlowID.IsUnknown() {
		id := state.FlowID.ValueInt64()
		flowID = &id // a flow imported by id is adopted: it gets the key and keeps its trigger URL
	}
	r.upsert(ctx, plan, flowID, &resp.State, &resp.Diagnostics)
}

type stateSetter interface {
	Set(ctx context.Context, value any) diag.Diagnostics
}

func (r *flowResource) upsert(ctx context.Context, plan flowModel, flowID *int64, out stateSetter, diags *diag.Diagnostics) {
	kind, value := plan.definition()
	definition, err := jsonnorm.Object(value.ValueString())
	if err != nil {
		diags.AddAttributeError(path.Root(kind), "Not a JSON object", err.Error())
		return
	}
	body := client.FlowUpsert{
		FlowID:      flowID,
		Name:        plan.Name.ValueString(),
		Description: plan.Description.ValueStringPointer(),
		ExternalRef: plan.ExternalRef.ValueStringPointer(),
		Publish:     plan.Publish.ValueBool(),
	}
	if kind == "graph" {
		body.Graph = definition
	} else {
		body.Spec = definition
	}
	if plan.Managed.ValueBool() {
		body.ManagedBy = &client.FlowManagedBy{Tool: managingTool, Source: plan.SourceURL.ValueString()}
	}
	key := plan.Key.ValueString()
	flow, err := r.client.UpsertFlow(ctx, key, body)
	if validation := client.AsFlowValidationError(err); validation != nil {
		diags.AddError("Ortyx rejected the flow", fmt.Sprintf("Flow %q wasn't saved: %s", key, validation.Detail))
		addIssues(diags, kind, validation.Errors, nil)
		return
	}
	if err != nil {
		diags.AddError("Couldn't save the flow", err.Error())
		return
	}
	diags.Append(out.Set(ctx, flowState(plan, flow, diags))...)
}

// flowState is the state after a write: the configuration, plus what Ortyx computed.
func flowState(plan flowModel, flow *client.KeyedFlow, diags *diag.Diagnostics) flowModel {
	next := plan
	next.ID = types.StringValue(idString(flow.ID))
	next.FlowID = types.Int64Value(flow.ID)
	setComputed(&next, flow, diags)
	return next
}

func setComputed(m *flowModel, flow *client.KeyedFlow, diags *diag.Diagnostics) {
	m.TriggerKey, m.TriggerURL = stringOrNull(flow.TriggerKey), stringOrNull(flow.TriggerURL)
	m.PublishedVersion = types.Int64PointerValue(flow.PublishedVersion)
	m.CompiledGraph = types.StringNull()
	if flow.CompiledGraph != nil {
		text, err := jsonnorm.Canonical(flow.CompiledGraph)
		if err != nil {
			diags.AddWarning("Couldn't encode the compiled graph", err.Error())
		} else {
			m.CompiledGraph = types.StringValue(text)
		}
	}
}

func (r *flowResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state flowModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	key := state.Key.ValueString()
	if key == "" {
		// Imported by id and not applied yet: the flow has no key.
		if state.FlowID.IsNull() {
			resp.Diagnostics.AddError("Invalid state", "The flow has neither a key nor an id.")
			return
		}
		plain, err := r.client.GetFlow(ctx, state.FlowID.ValueInt64())
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		if err != nil {
			resp.Diagnostics.AddError("Couldn't read the flow", err.Error())
			return
		}
		if plain.Key == "" {
			next := withDefaults(state)
			next.ID, next.FlowID = types.StringValue(idString(plain.ID)), types.Int64Value(plain.ID)
			next.Name, next.Description, next.ExternalRef = types.StringValue(plain.Name), stringOrNull(plain.Description), stringOrNull(plain.ExternalRef)
			next.PublishedVersion = types.Int64PointerValue(plain.PublishedVersion)
			next.Managed = types.BoolValue(false)
			// spec / graph stay null, so the first plan shows the definition being written (and the flow adopted).
			resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
			return
		}
		key = plain.Key // it has been given a key since: read it the usual way
	}

	flow, err := r.client.GetFlowByKey(ctx, key)
	if client.IsNotFound(err) || (err == nil && client.IsArchived(flow.Status)) {
		resp.State.RemoveResource(ctx) // purged or archived outside Terraform: the next apply writes it again
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the flow", err.Error())
		return
	}
	next := withDefaults(state)
	next.ID, next.FlowID, next.Key = types.StringValue(idString(flow.ID)), types.Int64Value(flow.ID), types.StringValue(flow.Key)
	next.Name, next.Description, next.ExternalRef = types.StringValue(flow.Name), stringOrNull(flow.Description), stringOrNull(flow.ExternalRef)
	setComputed(&next, flow, &resp.Diagnostics)

	// managed: whether Terraform manages it now. A Detach (managedBy cleared) makes it false, so a configuration
	// with managed = true shows the drift and the next apply re-claims the flow.
	managed := flow.ManagedBy != nil && flow.ManagedBy.Tool == managingTool
	next.Managed = types.BoolValue(managed)
	if managed {
		next.SourceURL = stringOrNull(flow.ManagedBy.Source)
	}

	// The definition is compared with the version Terraform targets: the active one, or the draft with publish = false.
	target := flow.Published
	if !next.Publish.ValueBool() {
		target = flow.Draft
	}
	r.readDefinition(ctx, &next, state, flow, target, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
}

// readDefinition sets spec / graph from what Ortyx has, keeping the prior text when it's the same definition.
func (r *flowResource) readDefinition(_ context.Context, next *flowModel, prior flowModel, flow *client.KeyedFlow, target *client.FlowSource, diags *diag.Diagnostics) {
	usesGraph := !prior.Graph.IsNull()
	usesSpec := !prior.Spec.IsNull()
	next.Spec, next.Graph = nullFlowJSON(false), nullFlowJSON(true)

	if !target.Known() {
		// Saved some other way (the builder), or no version to compare with. Put what Ortyx runs in the attribute
		// Terraform owns, so the plan shows a change and the next apply writes the configuration again.
		if !usesSpec && !usesGraph {
			return // imported: nothing to compare yet; the configuration is written on the next apply
		}
		edited := "{}"
		if flow.CompiledGraph != nil {
			if text, err := jsonnorm.Canonical(flow.CompiledGraph); err == nil {
				edited = text
			}
		}
		where := "has no published version"
		if !next.Publish.ValueBool() {
			where = "has no open draft"
		}
		if flow.PublishedVersion != nil && next.Publish.ValueBool() {
			where = fmt.Sprintf("v%d was published outside Terraform", *flow.PublishedVersion)
		}
		attribute := "spec"
		if usesGraph {
			attribute = "graph"
		}
		diags.AddWarning("Flow changed outside Terraform",
			fmt.Sprintf("Flow %q %s; the next apply writes the configured definition again. Until then %s holds the graph Ortyx runs now.",
				flow.Key, where, attribute))
		if usesGraph {
			next.Graph = newFlowJSON(edited, true)
		} else {
			next.Spec = newFlowJSON(edited, false)
		}
		return
	}
	if target.Graph != nil {
		next.Graph = keepPriorDefinition(prior.Graph, target.Graph, true, diags)
	} else {
		next.Spec = keepPriorDefinition(prior.Spec, target.Spec, false, diags)
	}
}

func keepPriorDefinition(prior flowJSON, remote map[string]any, graph bool, diags *diag.Diagnostics) flowJSON {
	if !prior.IsNull() && !prior.IsUnknown() {
		if object, err := jsonnorm.Object(prior.ValueString()); err == nil && sameDefinition(object, remote, graph) {
			return prior
		}
	}
	text, err := jsonnorm.Canonical(remote)
	if err != nil {
		diags.AddError("Couldn't encode the flow's definition", err.Error())
		return prior
	}
	return newFlowJSON(text, graph)
}

// withDefaults fills the configuration-only settings an import leaves null with their defaults.
func withDefaults(m flowModel) flowModel {
	if m.Publish.IsNull() {
		m.Publish = types.BoolValue(true)
	}
	if m.DeleteOnDestroy.IsNull() {
		m.DeleteOnDestroy = types.BoolValue(false)
	}
	if m.Managed.IsNull() {
		m.Managed = types.BoolValue(true)
	}
	return m
}

func (r *flowResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state flowModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	purge := state.DeleteOnDestroy.ValueBool()
	var err error
	switch {
	case state.Key.ValueString() != "":
		err = r.client.DeleteFlowByKey(ctx, state.Key.ValueString(), purge)
	case purge:
		err = r.client.DeleteFlow(ctx, state.FlowID.ValueInt64())
	default:
		err = r.client.ArchiveFlow(ctx, state.FlowID.ValueInt64())
	}
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Couldn't delete the flow", err.Error())
	}
}

var importPattern = regexp.MustCompile(`^(key|id):(.+)$`)

// ImportState takes key:<flow key> or id:<flow id>. An id import adopts a builder flow: the next apply gives it the
// configured key in place, so its trigger URL doesn't change.
func (r *flowResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	match := importPattern.FindStringSubmatch(strings.TrimSpace(req.ID))
	if match == nil {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Use key:<flow key> or id:<flow id>, got %q.", req.ID))
		return
	}
	if match[1] == "key" {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("key"), match[2])...)
		return
	}
	id, err := parseID(match[2])
	if err != nil {
		resp.Diagnostics.AddError("Invalid import id", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), idString(id))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("flow_id"), id)...)
}
