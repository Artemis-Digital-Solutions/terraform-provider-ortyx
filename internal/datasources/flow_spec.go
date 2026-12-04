package datasources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/jsonnorm"
)

// ---- ortyx_flow_spec --------------------------------------------------------------------------------------------
//
// A pure function: typed HCL in, flow spec JSON (docs/terraform-provider.md §2.6) out. It checks what it can without
// the API; Ortyx compiles the spec and ortyx_flow validates it against the organisation during plan.

var stepKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,99}$`)

// maxLoopDepth is how deep forEach steps may nest (the engine's LoopNode.MAX_DEPTH).
const maxLoopDepth = 3

type flowSpec struct{}

func NewFlowSpec() datasource.DataSource { return &flowSpec{} }

type flowSpecModel struct {
	ID       types.String      `tfsdk:"id"`
	Trigger  *specTriggerModel `tfsdk:"trigger"`
	Steps    []specStepModel   `tfsdk:"step"`
	JSON     types.String      `tfsdk:"json"`
	StepKeys types.List        `tfsdk:"step_keys"`
}

type specTriggerModel struct {
	Type          types.String `tfsdk:"type"`
	Name          types.String `tfsdk:"name"`
	Auth          types.String `tfsdk:"auth"`
	CredentialID  types.Int64  `tfsdk:"credential_id"`
	Async         types.Bool   `tfsdk:"async"`
	SamplePayload types.String `tfsdk:"sample_payload"`
}

type specStepModel struct {
	Key         types.String        `tfsdk:"key"`
	Name        types.String        `tfsdk:"name"`
	Loop        types.String        `tfsdk:"loop"`
	Integration types.String        `tfsdk:"integration"`
	Inputs      types.Map           `tfsdk:"inputs"`
	InputsJSON  types.String        `tfsdk:"inputs_json"`
	Version     types.Int64         `tfsdk:"version"`
	HTTP        *specHTTPModel      `tfsdk:"http"`
	Condition   *specConditionModel `tfsdk:"condition"`
	Each        *specEachModel      `tfsdk:"each"`
	Output      *specOutputModel    `tfsdk:"output"`
	Next        types.String        `tfsdk:"next"`
	Stop        types.Bool          `tfsdk:"stop"`
	OnTrue      types.String        `tfsdk:"on_true"`
	OnFalse     types.String        `tfsdk:"on_false"`
	EndFlow     types.String        `tfsdk:"end_flow"`
}

type specHTTPModel struct {
	Method           types.String `tfsdk:"method"`
	URL              types.String `tfsdk:"url"`
	Query            types.Map    `tfsdk:"query"`
	Headers          types.Map    `tfsdk:"headers"`
	Body             types.String `tfsdk:"body"`
	CredentialID     types.Int64  `tfsdk:"credential_id"`
	TimeoutMillis    types.Int64  `tfsdk:"timeout_millis"`
	MaxAttempts      types.Int64  `tfsdk:"max_attempts"`
	RetryDelayMillis types.Int64  `tfsdk:"retry_delay_millis"`
	OmitEmptyValues  types.Bool   `tfsdk:"omit_empty_values"`
	DryRun           types.Bool   `tfsdk:"dry_run"`
}

type specRuleModel struct {
	Left     types.String `tfsdk:"left"`
	Operator types.String `tfsdk:"operator"`
	Right    types.String `tfsdk:"right"`
}

type specConditionModel struct {
	Match  types.String     `tfsdk:"match"`
	Rules  []specRuleModel  `tfsdk:"rule"`
	Groups []specGroupModel `tfsdk:"group"`
}

type specGroupModel struct {
	Match  types.String          `tfsdk:"match"`
	Rules  []specRuleModel       `tfsdk:"rule"`
	Groups []specInnerGroupModel `tfsdk:"group"`
}

type specInnerGroupModel struct {
	Match types.String    `tfsdk:"match"`
	Rules []specRuleModel `tfsdk:"rule"`
}

type specEachModel struct {
	Items   types.String `tfsdk:"items"`
	As      types.String `tfsdk:"as"`
	Limit   types.Int64  `tfsdk:"limit"`
	OnError types.String `tfsdk:"on_error"`
}

type specOutputModel struct {
	Outcome types.String `tfsdk:"outcome"`
	Payload types.String `tfsdk:"payload"`
	Webhook types.String `tfsdk:"webhook"`
}

func (d *flowSpec) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_flow_spec"
}

func ruleBlock() schema.ListNestedBlock {
	return schema.ListNestedBlock{
		Description: "A comparison: left operator right. Values are strings; templates such as {{ nodes.x.body.y }} work.",
		NestedObject: schema.NestedBlockObject{Attributes: map[string]schema.Attribute{
			"left":     schema.StringAttribute{Optional: true},
			"operator": schema.StringAttribute{Optional: true, Description: "equals, not_equals, contains, greater_than, is_null, …"},
			"right":    schema.StringAttribute{Optional: true},
		}},
	}
}

func matchAttribute() schema.StringAttribute {
	return schema.StringAttribute{Optional: true, Description: "all (default) or any.",
		Validators: []validator.String{stringvalidator.OneOf("all", "any")}}
}

func jsonAttribute(description string) schema.StringAttribute {
	return schema.StringAttribute{Optional: true, Description: description + " JSON text: use jsonencode(...)."}
}

func (d *flowSpec) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Builds a flow spec (JSON) from typed blocks, for ortyx_flow's spec. A pure function: it checks keys, " +
			"jumps, step kinds and loop nesting locally and doesn't call Ortyx. Steps are written flat; a step with " +
			"loop = \"<each step key>\" belongs to that loop's body, in the order written.",
		Attributes: map[string]schema.Attribute{
			"id":        schema.StringAttribute{Computed: true, Description: "SHA-256 of json."},
			"json":      schema.StringAttribute{Computed: true, Description: "The spec, for ortyx_flow's spec."},
			"step_keys": schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "Every step key, in the order written."},
		},
		Blocks: map[string]schema.Block{
			"trigger": schema.SingleNestedBlock{
				Description: "How the flow starts (required).",
				Attributes: map[string]schema.Attribute{
					"type":           schema.StringAttribute{Optional: true, Description: "http (default) or stripe.", Validators: []validator.String{stringvalidator.OneOf("http", "stripe")}},
					"name":           schema.StringAttribute{Optional: true},
					"auth":           schema.StringAttribute{Optional: true, Description: "http only: OAUTH2_CLIENT_CREDENTIALS (Ortyx's default) or API_KEY."},
					"credential_id":  schema.Int64Attribute{Optional: true, Description: "The ingress credential (API key, or the Stripe signing secret)."},
					"async":          schema.BoolAttribute{Optional: true},
					"sample_payload": jsonAttribute("An example payload, for the builder and template checks."),
				},
			},
			"step": schema.ListNestedBlock{
				Description: "A step. Exactly one of integration, http {}, condition {}, each {} or output {}.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"key":         schema.StringAttribute{Required: true, Description: "Unique across the spec; letters, digits and '_', starting with a letter or '_'. Not \"trigger\"."},
						"name":        schema.StringAttribute{Optional: true, Description: "Defaults to the key, humanised."},
						"loop":        schema.StringAttribute{Optional: true, Description: "The key of the each step whose body this step belongs to."},
						"integration": schema.StringAttribute{Optional: true, Description: "Integration key: an integration step."},
						"inputs": schema.MapAttribute{Optional: true, ElementType: types.StringType,
							Description: "Integration inputs whose values are strings (usually templates): { customerId = \"{{ trigger.id }}\" }."},
						"inputs_json": schema.StringAttribute{Optional: true,
							Description: "Integration inputs as a JSON object, for values that aren't strings: jsonencode({ limit = 5, tags = [\"a\"] }). Merged with inputs; a name can't be in both."},
						"version":  schema.Int64Attribute{Optional: true, Description: "Pin an integration version."},
						"next":     schema.StringAttribute{Optional: true, Description: "Jump to this step (in the same list) instead of the next one. On an each step: where done goes."},
						"stop":     schema.BoolAttribute{Optional: true, Description: "true ends the path here (\"next\": null)."},
						"on_true":  schema.StringAttribute{Optional: true, Description: "Condition: where true goes (default: the next step)."},
						"on_false": schema.StringAttribute{Optional: true, Description: "Condition: where false goes (default: stop)."},
						"end_flow": schema.StringAttribute{Optional: true, Description: "Integration / http: end the flow after this step with this outcome."},
					},
					Blocks: map[string]schema.Block{
						"http": schema.SingleNestedBlock{
							Description: "An HTTP request step.",
							Attributes: map[string]schema.Attribute{
								"method":             schema.StringAttribute{Optional: true},
								"url":                schema.StringAttribute{Optional: true},
								"query":              schema.MapAttribute{Optional: true, ElementType: types.StringType},
								"headers":            schema.MapAttribute{Optional: true, ElementType: types.StringType},
								"body":               jsonAttribute("The request body."),
								"credential_id":      schema.Int64Attribute{Optional: true},
								"timeout_millis":     schema.Int64Attribute{Optional: true},
								"max_attempts":       schema.Int64Attribute{Optional: true},
								"retry_delay_millis": schema.Int64Attribute{Optional: true},
								"omit_empty_values":  schema.BoolAttribute{Optional: true},
								"dry_run":            schema.BoolAttribute{Optional: true},
							},
						},
						"condition": schema.SingleNestedBlock{
							Description: "A condition step: rules and nested groups (up to three levels), all or any of which must hold.",
							Attributes:  map[string]schema.Attribute{"match": matchAttribute()},
							Blocks: map[string]schema.Block{
								"rule": ruleBlock(),
								"group": schema.ListNestedBlock{NestedObject: schema.NestedBlockObject{
									Attributes: map[string]schema.Attribute{"match": matchAttribute()},
									Blocks: map[string]schema.Block{
										"rule": ruleBlock(),
										"group": schema.ListNestedBlock{NestedObject: schema.NestedBlockObject{
											Attributes: map[string]schema.Attribute{"match": matchAttribute()},
											Blocks:     map[string]schema.Block{"rule": ruleBlock()},
										}},
									},
								}},
							},
						},
						"each": schema.SingleNestedBlock{
							Description: "A loop (the spec's forEach). Its body is the steps with loop = this key.",
							Attributes: map[string]schema.Attribute{
								"items":    schema.StringAttribute{Optional: true, Description: "Template resolving to a list."},
								"as":       schema.StringAttribute{Optional: true, Description: "Name of the current item (default item)."},
								"limit":    schema.Int64Attribute{Optional: true},
								"on_error": schema.StringAttribute{Optional: true, Description: "continue or stop.", Validators: []validator.String{stringvalidator.OneOf("continue", "stop")}},
							},
						},
						"output": schema.SingleNestedBlock{
							Description: "Ends the flow with an outcome.",
							Attributes: map[string]schema.Attribute{
								"outcome": schema.StringAttribute{Optional: true},
								"payload": jsonAttribute("The output payload."),
								"webhook": jsonAttribute("Webhook settings ({ url, credentialId, … })."),
							},
						},
					},
				},
			},
		},
	}
}

func (d *flowSpec) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model flowSpecModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	spec, keys, diags := buildSpec(model)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	text, err := jsonnorm.Canonical(spec)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't encode the spec", err.Error())
		return
	}
	values := make([]attr.Value, len(keys))
	for i, key := range keys {
		values[i] = types.StringValue(key)
	}
	list, listDiags := types.ListValue(types.StringType, values)
	resp.Diagnostics.Append(listDiags...)
	sum := sha256.Sum256([]byte(text))
	model.ID, model.JSON, model.StepKeys = types.StringValue(hex.EncodeToString(sum[:])), types.StringValue(text), list
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

// ---- Building the spec ------------------------------------------------------------------------------------------

func set(value interface{ IsNull() bool }) bool {
	unknown, ok := value.(interface{ IsUnknown() bool })
	return !value.IsNull() && !(ok && unknown.IsUnknown())
}

// specBuilder collects diagnostics while turning the model into JSON.
type specBuilder struct{ diags diag.Diagnostics }

func (b *specBuilder) errorAt(at path.Path, summary, detail string) {
	b.diags.AddAttributeError(at, summary, detail)
}

func (b *specBuilder) json(at path.Path, value types.String) any {
	var parsed any
	decoder := json.NewDecoder(strings.NewReader(value.ValueString()))
	decoder.UseNumber()
	if err := decoder.Decode(&parsed); err != nil {
		b.errorAt(at, "Not JSON", "Use jsonencode(...): "+err.Error())
	}
	return parsed
}

func putString(out map[string]any, field string, value types.String) {
	if set(value) {
		out[field] = value.ValueString()
	}
}

func putInt(out map[string]any, field string, value types.Int64) {
	if set(value) {
		out[field] = value.ValueInt64()
	}
}

func putBool(out map[string]any, field string, value types.Bool) {
	if set(value) {
		out[field] = value.ValueBool()
	}
}

func (b *specBuilder) putJSON(out map[string]any, field string, at path.Path, value types.String) {
	if set(value) {
		out[field] = b.json(at, value)
	}
}

func (b *specBuilder) putMap(out map[string]any, field string, value types.Map) {
	if !set(value) {
		return
	}
	entries := map[string]any{}
	for key, element := range value.Elements() {
		if text, ok := element.(types.String); ok && set(text) {
			entries[key] = text.ValueString()
		}
	}
	out[field] = entries
}

// buildSpec turns the model into the spec and the step keys in written order.
func buildSpec(model flowSpecModel) (map[string]any, []string, diag.Diagnostics) {
	b := &specBuilder{}
	spec := map[string]any{"specVersion": 1}

	if model.Trigger == nil {
		b.diags.AddError("Missing trigger", "A flow spec needs a trigger {} block.")
	} else {
		trigger := map[string]any{}
		t := model.Trigger
		putString(trigger, "type", t.Type)
		putString(trigger, "name", t.Name)
		putString(trigger, "auth", t.Auth)
		putInt(trigger, "credentialId", t.CredentialID)
		putBool(trigger, "async", t.Async)
		b.putJSON(trigger, "samplePayload", path.Root("trigger").AtName("sample_payload"), t.SamplePayload)
		if set(t.Auth) && t.Type.ValueString() == "stripe" {
			b.errorAt(path.Root("trigger").AtName("auth"), "Not allowed on a stripe trigger", "A stripe trigger is authenticated by its signing credential (credential_id).")
		}
		spec["trigger"] = trigger
	}
	if len(model.Steps) == 0 {
		b.diags.AddError("No steps", "A flow spec needs at least one step {} block.")
		return spec, nil, b.diags
	}

	steps := make([]map[string]any, len(model.Steps))
	keys := make([]string, len(model.Steps))
	index := map[string]int{}
	for i, step := range model.Steps {
		at := path.Root("step").AtListIndex(i)
		key := step.Key.ValueString()
		keys[i] = key
		switch {
		case !stepKeyPattern.MatchString(key):
			b.errorAt(at.AtName("key"), "Invalid step key",
				fmt.Sprintf("%q: step keys are letters, digits and '_', starting with a letter or '_' (at most 100), so {{ nodes.<key>… }} works.", key))
		case key == "trigger":
			b.errorAt(at.AtName("key"), "Reserved step key", "\"trigger\" is the trigger's key; choose another.")
		default:
			if previous, dup := index[key]; dup {
				b.errorAt(at.AtName("key"), "Duplicate step key", fmt.Sprintf("%q is also the key of step %d; keys are unique across the whole spec, loop bodies included.", key, previous))
			} else {
				index[key] = i
			}
		}
		steps[i] = b.step(at, step)
	}
	if b.diags.HasError() {
		return spec, keys, b.diags
	}

	// Loop membership: each loop names an each step; no cycles; at most maxLoopDepth nested loops.
	parent := make([]int, len(model.Steps)) // -1: the top-level list
	for i, step := range model.Steps {
		parent[i] = -1
		if !set(step.Loop) {
			continue
		}
		at := path.Root("step").AtListIndex(i).AtName("loop")
		loop := step.Loop.ValueString()
		owner, ok := index[loop]
		switch {
		case !ok:
			b.errorAt(at, "Unknown loop", fmt.Sprintf("%q isn't a step.", loop))
		case model.Steps[owner].Each == nil:
			b.errorAt(at, "Not a loop", fmt.Sprintf("%q isn't an each {} step.", loop))
		case owner == i:
			b.errorAt(at, "A loop can't contain itself", fmt.Sprintf("Step %q names itself as its loop.", loop))
		default:
			parent[i] = owner
		}
	}
	if b.diags.HasError() {
		return spec, keys, b.diags
	}
	for i := range model.Steps {
		depth := 0
		if model.Steps[i].Each != nil {
			depth = 1
		}
		seen := map[int]bool{i: true}
		for p := parent[i]; p >= 0; p = parent[p] {
			if seen[p] {
				b.errorAt(path.Root("step").AtListIndex(i).AtName("loop"), "Loops contain each other",
					fmt.Sprintf("Step %q is inside a loop that is (directly or not) inside itself.", keys[i]))
				break
			}
			seen[p] = true
			depth++
		}
		if model.Steps[i].Each != nil && depth > maxLoopDepth {
			b.errorAt(path.Root("step").AtListIndex(i).AtName("loop"), "Loops nested too deep",
				fmt.Sprintf("Each step %q is %d loops deep; at most %d.", keys[i], depth, maxLoopDepth))
		}
	}
	if b.diags.HasError() {
		return spec, keys, b.diags
	}

	// Jumps only reach steps in the same list.
	for i, step := range model.Steps {
		for _, jump := range []struct {
			field string
			value types.String
		}{{"next", step.Next}, {"on_true", step.OnTrue}, {"on_false", step.OnFalse}} {
			if !set(jump.value) {
				continue
			}
			target, ok := index[jump.value.ValueString()]
			at := path.Root("step").AtListIndex(i).AtName(jump.field)
			switch {
			case !ok:
				b.errorAt(at, "Unknown step", fmt.Sprintf("%q isn't a step.", jump.value.ValueString()))
			case parent[target] != parent[i]:
				b.errorAt(at, "Jump out of the list", fmt.Sprintf("%q isn't in the same list as %q; steps can only jump to steps in the same list (a loop body can't be entered or left by a jump).",
					jump.value.ValueString(), keys[i]))
			}
		}
	}
	if b.diags.HasError() {
		return spec, keys, b.diags
	}

	// Group the flat steps into nested lists, keeping the written order.
	children := map[int][]int{}
	for i := range model.Steps {
		children[parent[i]] = append(children[parent[i]], i)
	}
	var nest func(owner int) []any
	nest = func(owner int) []any {
		list := []any{}
		for _, i := range children[owner] {
			if body := children[i]; len(body) > 0 {
				steps[i]["steps"] = nest(i)
			}
			list = append(list, steps[i])
		}
		return list
	}
	spec["steps"] = nest(-1)
	return spec, keys, b.diags
}

// step builds one step (without its body) and checks the fields that go with its kind.
func (b *specBuilder) step(at path.Path, step specStepModel) map[string]any {
	out := map[string]any{"key": step.Key.ValueString()}
	putString(out, "name", step.Name)

	var kinds []string
	if set(step.Integration) {
		kinds = append(kinds, "integration")
	}
	if step.HTTP != nil {
		kinds = append(kinds, "http")
	}
	if step.Condition != nil {
		kinds = append(kinds, "condition")
	}
	if step.Each != nil {
		kinds = append(kinds, "each")
	}
	if step.Output != nil {
		kinds = append(kinds, "output")
	}
	if len(kinds) != 1 {
		detail := "A step needs one of integration, http {}, condition {}, each {} or output {}."
		if len(kinds) > 1 {
			detail = "A step can only be one of " + strings.Join(kinds, ", ") + "."
		}
		b.errorAt(at, "One step kind per step", fmt.Sprintf("Step %q: %s", step.Key.ValueString(), detail))
		return out
	}
	kind := kinds[0]

	allowed := map[string]map[string]bool{
		"integration": {"inputs": true, "inputs_json": true, "version": true, "next": true, "stop": true, "end_flow": true},
		"http":        {"next": true, "stop": true, "end_flow": true},
		"condition":   {"on_true": true, "on_false": true},
		"each":        {"next": true, "stop": true},
		"output":      {},
	}[kind]
	article := "a"
	if strings.ContainsRune("aeiou", rune(kind[0])) {
		article = "an"
	}
	for _, field := range []struct {
		name  string
		value interface{ IsNull() bool }
	}{{"inputs", step.Inputs}, {"inputs_json", step.InputsJSON}, {"version", step.Version}, {"next", step.Next}, {"stop", step.Stop},
		{"on_true", step.OnTrue}, {"on_false", step.OnFalse}, {"end_flow", step.EndFlow}} {
		if set(field.value) && !allowed[field.name] && !(field.name == "stop" && !step.Stop.ValueBool()) {
			b.errorAt(at.AtName(field.name), "Not allowed on this step", fmt.Sprintf("%s isn't allowed on %s %s step.", field.name, article, kind))
		}
	}
	if set(step.Next) && step.Stop.ValueBool() {
		b.errorAt(at.AtName("stop"), "next and stop", "Use next to jump or stop = true to end the path, not both.")
	}
	if set(step.EndFlow) && set(step.Next) {
		b.errorAt(at.AtName("next"), "A step that ends the flow can't continue", "Remove next, or end_flow.")
	}

	switch {
	case set(step.Next):
		out["next"] = step.Next.ValueString()
	case step.Stop.ValueBool():
		out["next"] = nil
	}
	putString(out, "onTrue", step.OnTrue)
	putString(out, "onFalse", step.OnFalse)
	putString(out, "endFlow", step.EndFlow)

	switch kind {
	case "integration":
		out["integration"] = step.Integration.ValueString()
		putInt(out, "version", step.Version)
		inputs := map[string]any{}
		if set(step.InputsJSON) {
			typed, ok := b.json(at.AtName("inputs_json"), step.InputsJSON).(map[string]any)
			if !ok {
				b.errorAt(at.AtName("inputs_json"), "Inputs must be an object", "Use jsonencode({ name = value, … }).")
			}
			for name, value := range typed {
				inputs[name] = value
			}
		}
		if set(step.Inputs) {
			for name, value := range step.Inputs.Elements() {
				if _, both := inputs[name]; both {
					b.errorAt(at.AtName("inputs"), "Input set twice", fmt.Sprintf("%q is in both inputs and inputs_json.", name))
				}
				if text, ok := value.(types.String); ok && set(text) {
					inputs[name] = text.ValueString()
				}
			}
		}
		if set(step.Inputs) || set(step.InputsJSON) {
			out["inputs"] = inputs
		}
	case "http":
		h, http := step.HTTP, map[string]any{}
		if !set(h.URL) {
			b.errorAt(at.AtName("http").AtName("url"), "Missing url", "An http step needs a url.")
		}
		putString(http, "method", h.Method)
		putString(http, "url", h.URL)
		b.putMap(http, "query", h.Query)
		b.putMap(http, "headers", h.Headers)
		b.putJSON(http, "body", at.AtName("http").AtName("body"), h.Body)
		putInt(http, "credentialId", h.CredentialID)
		putInt(http, "timeoutMillis", h.TimeoutMillis)
		putInt(http, "maxAttempts", h.MaxAttempts)
		putInt(http, "retryDelayMillis", h.RetryDelayMillis)
		putBool(http, "omitEmptyValues", h.OmitEmptyValues)
		putBool(http, "dryRun", h.DryRun)
		out["http"] = http
	case "condition":
		c, conditionAt := step.Condition, at.AtName("condition")
		items := b.rules(conditionAt, c.Rules)
		for i, g := range c.Groups {
			groupAt := conditionAt.AtName("group").AtListIndex(i)
			groupItems := b.rules(groupAt, g.Rules)
			for j, inner := range g.Groups {
				innerAt := groupAt.AtName("group").AtListIndex(j)
				groupItems = append(groupItems, b.group(innerAt, inner.Match, b.rules(innerAt, inner.Rules)))
			}
			items = append(items, b.group(groupAt, g.Match, groupItems))
		}
		out["condition"] = b.group(conditionAt, c.Match, items)
	case "each":
		e, each := step.Each, map[string]any{}
		if !set(e.Items) {
			b.errorAt(at.AtName("each").AtName("items"), "Missing items", "An each step needs items: a template resolving to a list.")
		}
		putString(each, "items", e.Items)
		putString(each, "as", e.As)
		putInt(each, "limit", e.Limit)
		putString(each, "onError", e.OnError)
		out["forEach"] = each
	case "output":
		o, output := step.Output, map[string]any{}
		putString(output, "outcome", o.Outcome)
		b.putJSON(output, "payload", at.AtName("output").AtName("payload"), o.Payload)
		b.putJSON(output, "webhook", at.AtName("output").AtName("webhook"), o.Webhook)
		out["output"] = output
	}
	return out
}

// group is a condition group: {"all": [...]} or {"any": [...]}, rules first, then nested groups.
func (b *specBuilder) group(at path.Path, match types.String, items []any) map[string]any {
	if len(items) == 0 {
		b.errorAt(at, "Empty condition group", "A condition group needs at least one rule {} or group {}.")
	}
	mode := "all"
	if match.ValueString() == "any" {
		mode = "any"
	}
	return map[string]any{mode: items}
}

func (b *specBuilder) rules(at path.Path, rules []specRuleModel) []any {
	items := []any{}
	for i, rule := range rules {
		item := map[string]any{}
		if !set(rule.Left) || !set(rule.Operator) {
			b.errorAt(at.AtName("rule").AtListIndex(i), "Incomplete rule", "A rule needs left and operator (and right, for most operators).")
		}
		putString(item, "left", rule.Left)
		putString(item, "operator", rule.Operator)
		putString(item, "right", rule.Right)
		items = append(items, item)
	}
	return items
}
