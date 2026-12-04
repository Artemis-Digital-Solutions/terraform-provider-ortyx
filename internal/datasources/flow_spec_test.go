package datasources

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/jsonnorm"
)

// Plain unit tests of the spec builder (no Terraform, no API). Zero-valued model fields are null, like an unset
// attribute or an absent block.

func str(value string) types.String { return types.StringValue(value) }

func integrationStep(key string) specStepModel {
	return specStepModel{Key: str(key), Integration: str("stripe.get_customer")}
}

func eachStep(key string) specStepModel {
	return specStepModel{Key: str(key), Each: &specEachModel{Items: str("{{ trigger.items }}")}}
}

func outputStep(key string) specStepModel {
	return specStepModel{Key: str(key), Output: &specOutputModel{Outcome: str("DONE")}}
}

func inLoop(step specStepModel, loop string) specStepModel {
	step.Loop = str(loop)
	return step
}

func build(t *testing.T, steps ...specStepModel) (string, []string, string) {
	t.Helper()
	spec, keys, diags := buildSpec(flowSpecModel{Trigger: &specTriggerModel{Type: str("http")}, Steps: steps})
	if diags.HasError() {
		var messages []string
		for _, d := range diags.Errors() {
			messages = append(messages, d.Summary()+": "+d.Detail())
		}
		return "", keys, strings.Join(messages, "\n")
	}
	text, err := jsonnorm.Canonical(spec)
	if err != nil {
		t.Fatal(err)
	}
	return text, keys, ""
}

func expectJSON(t *testing.T, got, want string) {
	t.Helper()
	if !jsonnorm.EqualText(got, want) {
		wantCanonical, _ := jsonnorm.Object(want)
		canonical, _ := jsonnorm.Canonical(wantCanonical)
		t.Fatalf("spec JSON\n got: %s\nwant: %s", got, canonical)
	}
}

func TestFlowSpecNestsLoopBodiesInWrittenOrder(t *testing.T) {
	first := integrationStep("find_customer")
	first.Inputs = types.MapValueMust(types.StringType, map[string]attr.Value{"customerId": str("{{ trigger.customer }}")})
	first.InputsJSON = str(`{"limit": 5}`)
	first.Version = types.Int64Value(2)

	got, keys, problems := build(t,
		first,
		eachStep("outer"),
		inLoop(integrationStep("a"), "outer"),
		inLoop(eachStep("inner"), "outer"),
		inLoop(outputStep("deep"), "inner"),
		inLoop(integrationStep("b"), "outer"), // written after inner's body: still outer's third step
		specStepModel{Key: str("notify"), HTTP: &specHTTPModel{Method: str("POST"), URL: str("https://hooks"), Body: str(`{"to":"{{ x }}","n":2}`),
			CredentialID: types.Int64Value(7), Headers: types.MapValueMust(types.StringType, map[string]attr.Value{"X-Id": str("1")})},
			EndFlow: str("NOTIFIED")},
	)
	if problems != "" {
		t.Fatal(problems)
	}
	expectJSON(t, got, `{
	  "specVersion": 1,
	  "trigger": {"type": "http"},
	  "steps": [
	    {"key": "find_customer", "integration": "stripe.get_customer", "version": 2,
	     "inputs": {"customerId": "{{ trigger.customer }}", "limit": 5}},
	    {"key": "outer", "forEach": {"items": "{{ trigger.items }}"}, "steps": [
	      {"key": "a", "integration": "stripe.get_customer"},
	      {"key": "inner", "forEach": {"items": "{{ trigger.items }}"}, "steps": [
	        {"key": "deep", "output": {"outcome": "DONE"}}
	      ]},
	      {"key": "b", "integration": "stripe.get_customer"}
	    ]},
	    {"key": "notify", "endFlow": "NOTIFIED",
	     "http": {"method": "POST", "url": "https://hooks", "credentialId": 7, "headers": {"X-Id": "1"}, "body": {"to": "{{ x }}", "n": 2}}}
	  ]
	}`)
	if strings.Join(keys, ",") != "find_customer,outer,a,inner,deep,b,notify" {
		t.Fatalf("step_keys in written order, got %v", keys)
	}
}

func TestFlowSpecConditionsJumpsAndStop(t *testing.T) {
	condition := specStepModel{Key: str("is_vip"), OnFalse: str("skipped"), Condition: &specConditionModel{
		Rules: []specRuleModel{{Left: str("{{ nodes.find.body.tier }}"), Operator: str("equals"), Right: str("vip")}},
		Groups: []specGroupModel{{Match: str("any"),
			Rules:  []specRuleModel{{Left: str("{{ a }}"), Operator: str("is_null")}},
			Groups: []specInnerGroupModel{{Rules: []specRuleModel{{Left: str("{{ b }}"), Operator: str("equals"), Right: str("1")}}}},
		}},
	}}
	stopper := integrationStep("find")
	stopper.Stop = types.BoolValue(false) // explicit false: just the default
	last := integrationStep("ends")
	last.Stop = types.BoolValue(true)
	jumper := integrationStep("jumper")
	jumper.Next = str("skipped")

	got, _, problems := build(t, stopper, condition, jumper, last, outputStep("skipped"))
	if problems != "" {
		t.Fatal(problems)
	}
	expectJSON(t, got, `{"specVersion": 1, "trigger": {"type": "http"}, "steps": [
	  {"key": "find", "integration": "stripe.get_customer"},
	  {"key": "is_vip", "onFalse": "skipped", "condition": {"all": [
	    {"left": "{{ nodes.find.body.tier }}", "operator": "equals", "right": "vip"},
	    {"any": [
	      {"left": "{{ a }}", "operator": "is_null"},
	      {"all": [{"left": "{{ b }}", "operator": "equals", "right": "1"}]}
	    ]}
	  ]}},
	  {"key": "jumper", "integration": "stripe.get_customer", "next": "skipped"},
	  {"key": "ends", "integration": "stripe.get_customer", "next": null},
	  {"key": "skipped", "output": {"outcome": "DONE"}}
	]}`)
}

func TestFlowSpecLocalChecks(t *testing.T) {
	twoKinds := integrationStep("both")
	twoKinds.Output = &specOutputModel{Outcome: str("X")}
	nextAndStop := integrationStep("x")
	nextAndStop.Next, nextAndStop.Stop = str("y"), types.BoolValue(true)
	conditionNext := specStepModel{Key: str("c"), Next: str("y"), Condition: &specConditionModel{
		Rules: []specRuleModel{{Left: str("a"), Operator: str("equals"), Right: str("b")}}}}
	intoBody := integrationStep("x")
	intoBody.Next = str("body")

	cases := []struct {
		name  string
		steps []specStepModel
		want  string
	}{
		{"duplicate keys", []specStepModel{integrationStep("a"), inLoop(integrationStep("a"), "l"), eachStep("l")}, "Duplicate step key"},
		{"invalid key", []specStepModel{integrationStep("find-customer")}, "Invalid step key"},
		{"leading digit", []specStepModel{integrationStep("1st")}, "Invalid step key"},
		{"reserved key", []specStepModel{integrationStep("trigger")}, "Reserved step key"},
		{"no kind", []specStepModel{{Key: str("empty")}}, "One step kind per step"},
		{"two kinds", []specStepModel{twoKinds}, "can only be one of integration, output"},
		{"on_false on an integration", []specStepModel{func() specStepModel { s := integrationStep("x"); s.OnFalse = str("y"); return s }()}, "on_false isn't allowed"},
		{"jump to missing", []specStepModel{func() specStepModel { s := integrationStep("x"); s.Next = str("nope"); return s }()}, `"nope" isn't a step`},
		{"jump into a body", []specStepModel{intoBody, eachStep("l"), inLoop(integrationStep("body"), "l")}, "Jump out of the list"},
		{"next and stop", []specStepModel{nextAndStop, integrationStep("y")}, "next and stop"},
		{"next on a condition", []specStepModel{conditionNext, integrationStep("y")}, "next isn't allowed on a condition step"},
		{"loop names a missing step", []specStepModel{inLoop(integrationStep("a"), "nope")}, "Unknown loop"},
		{"loop names a non-loop", []specStepModel{integrationStep("a"), inLoop(integrationStep("b"), "a")}, `"a" isn't an each {} step`},
		{"loop names itself", []specStepModel{inLoop(eachStep("a"), "a")}, "can't contain itself"},
		{"loop cycle", []specStepModel{inLoop(eachStep("a"), "b"), inLoop(eachStep("b"), "a")}, "Loops contain each other"},
		{"four loops deep", []specStepModel{eachStep("l1"), inLoop(eachStep("l2"), "l1"), inLoop(eachStep("l3"), "l2"), inLoop(eachStep("l4"), "l3")}, "4 loops deep; at most 3"},
		{"empty condition", []specStepModel{{Key: str("c"), Condition: &specConditionModel{}}}, "Empty condition group"},
		{"bad body JSON", []specStepModel{{Key: str("h"), HTTP: &specHTTPModel{URL: str("https://x"), Body: str("{nope")}}}, "Not JSON"},
		{"input in both", []specStepModel{func() specStepModel {
			s := integrationStep("x")
			s.Inputs = types.MapValueMust(types.StringType, map[string]attr.Value{"limit": str("5")})
			s.InputsJSON = str(`{"limit": 5}`)
			return s
		}()}, "Input set twice"},
		{"inputs not an object", []specStepModel{func() specStepModel {
			s := integrationStep("x")
			s.InputsJSON = str(`"just a string"`)
			return s
		}()}, "Inputs must be an object"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, problems := build(t, c.steps...)
			if !strings.Contains(problems, c.want) {
				t.Fatalf("expected an error containing %q, got:\n%s", c.want, problems)
			}
		})
	}

	// Three loops deep is fine.
	if _, _, problems := build(t, eachStep("l1"), inLoop(eachStep("l2"), "l1"), inLoop(eachStep("l3"), "l2"), inLoop(outputStep("o"), "l3")); problems != "" {
		t.Fatalf("three nested loops should be allowed: %s", problems)
	}
	// A trigger and at least one step are required.
	if _, _, diags := buildSpec(flowSpecModel{}); !diags.HasError() {
		t.Fatal("expected errors for a spec without trigger and steps")
	}
}
