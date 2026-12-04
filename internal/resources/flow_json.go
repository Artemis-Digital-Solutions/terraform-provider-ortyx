package resources

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/attr/xattr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/jsonnorm"
)

// flowJSONType is a JSON object string compared the way Ortyx compares definitions: formatting, key order and number
// spelling never matter, and for a graph neither do layout (`ui`) nor trigger keys (Ortyx assigns those).
type flowJSONType struct {
	basetypes.StringType
	graph bool
}

var (
	_ basetypes.StringTypable                    = flowJSONType{}
	_ basetypes.StringValuableWithSemanticEquals = flowJSON{}
	_ xattr.ValidateableAttribute                = flowJSON{}
)

func (t flowJSONType) String() string {
	if t.graph {
		return "ortyx.FlowGraphType"
	}
	return "ortyx.FlowSpecType"
}

func (t flowJSONType) ValueType(context.Context) attr.Value { return flowJSON{graph: t.graph} }

func (t flowJSONType) Equal(o attr.Type) bool {
	other, ok := o.(flowJSONType)
	return ok && other.graph == t.graph
}

func (t flowJSONType) ValueFromString(_ context.Context, in basetypes.StringValue) (basetypes.StringValuable, diag.Diagnostics) {
	return flowJSON{StringValue: in, graph: t.graph}, nil
}

func (t flowJSONType) ValueFromTerraform(ctx context.Context, in tftypes.Value) (attr.Value, error) {
	value, err := t.StringType.ValueFromTerraform(ctx, in)
	if err != nil {
		return nil, err
	}
	str, ok := value.(basetypes.StringValue)
	if !ok {
		return nil, fmt.Errorf("unexpected value type %T", value)
	}
	return flowJSON{StringValue: str, graph: t.graph}, nil
}

type flowJSON struct {
	basetypes.StringValue
	graph bool
}

func (v flowJSON) Type(context.Context) attr.Type { return flowJSONType{graph: v.graph} }

func (v flowJSON) Equal(o attr.Value) bool {
	other, ok := o.(flowJSON)
	return ok && other.graph == v.graph && v.StringValue.Equal(other.StringValue)
}

func (v flowJSON) StringSemanticEquals(_ context.Context, other basetypes.StringValuable) (bool, diag.Diagnostics) {
	value, ok := other.(flowJSON)
	if !ok {
		return false, nil
	}
	return sameDefinitionText(v.ValueString(), value.ValueString(), v.graph), nil
}

func (v flowJSON) ValidateAttribute(_ context.Context, req xattr.ValidateAttributeRequest, resp *xattr.ValidateAttributeResponse) {
	if v.IsNull() || v.IsUnknown() {
		return
	}
	if _, err := jsonnorm.Object(v.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Not a JSON object", "Use jsonencode({...}) or data.ortyx_flow_spec's json: "+err.Error())
	}
}

func newFlowJSON(text string, graph bool) flowJSON {
	return flowJSON{StringValue: basetypes.NewStringValue(text), graph: graph}
}

func nullFlowJSON(graph bool) flowJSON {
	return flowJSON{StringValue: basetypes.NewStringNull(), graph: graph}
}

// sameDefinitionText compares two definitions (an empty string is no definition).
func sameDefinitionText(a, b string, graph bool) bool {
	left, errA := jsonnorm.Object(a)
	right, errB := jsonnorm.Object(b)
	return errA == nil && errB == nil && sameDefinition(left, right, graph)
}

func sameDefinition(a, b map[string]any, graph bool) bool {
	if graph {
		return jsonnorm.Equal(comparableGraph(a), comparableGraph(b))
	}
	return jsonnorm.Equal(a, b)
}

// comparableGraph drops what a graph comparison ignores: every `ui` key, and the trigger key in each node's
// configuration (Ortyx assigns it; a submitted one is ignored).
func comparableGraph(graph map[string]any) any {
	canonical, err := jsonnorm.Canonical(graph) // a deep copy with json.Number values
	if err != nil {
		return graph
	}
	copied, err := jsonnorm.Object(canonical)
	if err != nil {
		return graph
	}
	var strip func(value any) any
	strip = func(value any) any {
		switch typed := value.(type) {
		case map[string]any:
			delete(typed, "ui")
			for key, child := range typed {
				typed[key] = strip(child)
			}
		case []any:
			for i, child := range typed {
				typed[i] = strip(child)
			}
		}
		return value
	}
	strip(copied)
	nodes, _ := copied["nodes"].([]any)
	for _, raw := range nodes {
		if node, ok := raw.(map[string]any); ok {
			delete(node, "triggerKey")
			if configuration, ok := node["configuration"].(map[string]any); ok {
				delete(configuration, "triggerKey")
			}
		}
	}
	return copied
}
