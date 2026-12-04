package fakeortyx

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/jsonnorm"
)

// Flows follow the by-key contract in docs/terraform-provider.md §2.5 ("Contract, as built"), §2.7 and §2.8.
// The compiler is a toy: it wires steps in order and rejects jumps to steps that aren't in the same list.

// FlowVersion is one saved version. Spec / Graph are the definition it was written from by key; both nil means it
// was saved some other way (the builder).
type FlowVersion struct {
	Number int64
	Spec   map[string]any
	Graph  map[string]any
	// Compiled is what the engine would run.
	Compiled map[string]any
}

type Flow struct {
	ID          int64
	Key         string
	Name        string
	Description string
	ExternalRef string
	ManagedBy   map[string]any
	Archived    bool
	TriggerKey  string
	Versions    []*FlowVersion
	Active      *FlowVersion
	Draft       *FlowVersion
	// Puts counts by-key upserts that wrote something (changed: true).
	Puts int
}

func (f *Flow) status() string {
	switch {
	case f.Archived:
		return "ARCHIVED"
	case f.Active != nil:
		return "PUBLISHED"
	default:
		return "DRAFT"
	}
}

func source(v *FlowVersion) any {
	if v == nil || (v.Spec == nil && v.Graph == nil) {
		return nil
	}
	return map[string]any{"versionNumber": v.Number, "spec": v.Spec, "graph": v.Graph}
}

func number(v *FlowVersion) any {
	if v == nil {
		return nil
	}
	return v.Number
}

func emptyToNil(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func (s *Server) keyed(f *Flow, changed bool) map[string]any {
	compiled := map[string]any(nil)
	if f.Active != nil {
		compiled = f.Active.Compiled
	} else if f.Draft != nil {
		compiled = f.Draft.Compiled
	}
	return map[string]any{
		"id": f.ID, "key": emptyToNil(f.Key), "name": f.Name, "description": emptyToNil(f.Description),
		"externalRef": emptyToNil(f.ExternalRef), "managedBy": f.ManagedBy, "status": f.status(),
		"publishedVersion": number(f.Active), "draftVersion": number(f.Draft),
		"published": source(f.Active), "draft": source(f.Draft),
		"triggerKey": f.TriggerKey, "triggerUrl": s.URL + "/triggers/" + f.TriggerKey,
		"compiledGraph": compiled, "changed": changed, "warnings": []any{},
	}
}

func (f *Flow) plain() map[string]any {
	return map[string]any{"id": f.ID, "key": emptyToNil(f.Key), "name": f.Name, "description": emptyToNil(f.Description),
		"externalRef": emptyToNil(f.ExternalRef), "status": f.status(), "publishedVersion": number(f.Active)}
}

func triggerKey(flowKey string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s:trigger", OrganisationID, flowKey)))
	return "trg_" + hex.EncodeToString(sum[:])[:32]
}

// ---- Test hooks -------------------------------------------------------------------------------------------------

// AddBuilderFlow stores a published flow made in the builder: no key, no managedBy, no source.
func (s *Server) AddBuilderFlow(name string) *Flow {
	s.Lock()
	defer s.Unlock()
	f := &Flow{ID: s.id(), Name: name}
	f.TriggerKey = fmt.Sprintf("trg_builder_%d", f.ID)
	v := &FlowVersion{Number: 1, Compiled: builderGraph(f.TriggerKey, "builder")}
	f.Versions, f.Active = []*FlowVersion{v}, v
	s.Flows[f.ID] = f
	return f
}

// FlowByKey returns the flow with this key (nil if none).
func (s *Server) FlowByKey(key string) *Flow {
	s.Lock()
	defer s.Unlock()
	return s.flowByKey(key)
}

func (s *Server) flowByKey(key string) *Flow {
	for _, f := range s.Flows {
		if f.Key == key {
			return f
		}
	}
	return nil
}

// EditInBuilder publishes a new version of the flow as the builder would: its source is unknown (published: null).
func (s *Server) EditInBuilder(key string) {
	s.Lock()
	defer s.Unlock()
	f := s.flowByKey(key)
	v := &FlowVersion{Number: int64(len(f.Versions) + 1), Compiled: builderGraph(f.TriggerKey, "edited")}
	f.Versions, f.Active, f.Draft = append(f.Versions, v), v, nil
}

// Detach clears managedBy, as the builder's Detach button does.
func (s *Server) Detach(key string) {
	s.Lock()
	defer s.Unlock()
	s.flowByKey(key).ManagedBy = nil
}

func builderGraph(trigger, step string) map[string]any {
	return map[string]any{
		"nodes": []any{
			map[string]any{"key": "trigger", "name": "Trigger", "type": "HTTP_TRIGGER", "configuration": map[string]any{"triggerKey": trigger}},
			map[string]any{"key": step, "name": step, "type": "OUTPUT", "configuration": map[string]any{"outcome": "DONE"}},
		},
		"edges": []any{map[string]any{"sourceKey": "trigger", "sourcePort": "out", "targetKey": step, "targetPort": "in"}},
	}
}

// ---- HTTP -------------------------------------------------------------------------------------------------------

func (s *Server) flows(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	switch {
	case len(parts) == 1 && parts[0] == "validate" && r.Method == http.MethodPost:
		errs := s.check(body)
		write(w, http.StatusOK, map[string]any{"valid": len(errs) == 0, "errors": errs, "warnings": []any{}})
	case len(parts) == 2 && parts[0] == "by-key":
		s.flowByKeyEndpoint(w, r, parts[1], body)
	case len(parts) >= 1:
		f := s.Flows[pathID(parts, 0)]
		if f == nil {
			problem(w, http.StatusNotFound, "Flow "+parts[0]+" was not found in this organisation")
			return
		}
		switch {
		case len(parts) == 2 && parts[1] == "archive" && r.Method == http.MethodPost:
			f.Archived = true
			write(w, http.StatusNoContent, nil)
		case len(parts) == 1 && r.Method == http.MethodGet:
			write(w, http.StatusOK, f.plain())
		case len(parts) == 1 && r.Method == http.MethodDelete:
			delete(s.Flows, f.ID)
			write(w, http.StatusNoContent, nil)
		default:
			problem(w, http.StatusNotFound, "no such endpoint")
		}
	default:
		problem(w, http.StatusNotFound, "no such endpoint")
	}
}

// managedElsewhere is the §2.8 409 rule: another API client manages the flow.
func managedElsewhere(f *Flow, r *http.Request) bool {
	if f == nil || f.ManagedBy == nil || r.URL.Query().Get("takeOver") == "true" {
		return false
	}
	return str(f.ManagedBy, "clientId") != ClientID
}

func (s *Server) flowByKeyEndpoint(w http.ResponseWriter, r *http.Request, key string, body map[string]any) {
	f := s.flowByKey(key)
	switch r.Method {
	case http.MethodGet:
		if f == nil {
			problem(w, http.StatusNotFound, "Flow "+key+" was not found in this organisation")
			return
		}
		write(w, http.StatusOK, s.keyed(f, false))
	case http.MethodDelete:
		if f == nil {
			problem(w, http.StatusNotFound, "Flow "+key+" was not found in this organisation")
			return
		}
		if managedElsewhere(f, r) {
			write(w, http.StatusConflict, map[string]any{"status": 409, "detail": "Flow " + key + " is managed by another tool", "managedBy": f.ManagedBy})
			return
		}
		if r.URL.Query().Get("purge") == "true" {
			delete(s.Flows, f.ID)
		} else {
			f.Archived = true
		}
		write(w, http.StatusNoContent, nil)
	case http.MethodPut:
		s.upsertFlow(w, r, key, f, body)
	default:
		problem(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) upsertFlow(w http.ResponseWriter, r *http.Request, key string, f *Flow, body map[string]any) {
	spec, _ := body["spec"].(map[string]any)
	graph, _ := body["graph"].(map[string]any)
	if (spec == nil) == (graph == nil) {
		problem(w, http.StatusBadRequest, "Exactly one of spec or graph is required")
		return
	}
	if raw, ok := body["flowId"]; ok && raw != nil {
		adopt := s.Flows[pathID([]string{fmt.Sprint(raw)}, 0)]
		switch {
		case f != nil && adopt != nil && adopt.ID != f.ID:
			problem(w, http.StatusConflict, fmt.Sprintf("Key %s already belongs to flow %d, not %d", key, f.ID, adopt.ID))
			return
		case f == nil && adopt == nil:
			problem(w, http.StatusNotFound, fmt.Sprintf("Flow %v was not found in this organisation", raw))
			return
		case f == nil && adopt.Key != "":
			problem(w, http.StatusConflict, fmt.Sprintf("Flow %d already has the key %s", adopt.ID, adopt.Key))
			return
		case f == nil:
			f = adopt
		}
	}
	if managedElsewhere(f, r) {
		write(w, http.StatusConflict, map[string]any{"status": 409, "detail": "Flow " + key + " is managed by another tool", "managedBy": f.ManagedBy})
		return
	}

	var managedBy map[string]any
	if requested, ok := body["managedBy"].(map[string]any); ok {
		managedBy = map[string]any{"tool": str(requested, "tool"), "clientId": ClientID}
		if source := str(requested, "source"); source != "" {
			managedBy["source"] = source
		}
	}
	publish := boolean(body, "publish")
	name, description, externalRef := str(body, "name"), str(body, "description"), str(body, "externalRef")

	// changed: false when everything already matches the target version; nothing is validated or written.
	if f != nil && !f.Archived {
		target := f.Draft
		if publish {
			target = f.Active
		}
		if target != nil && f.Key == key && f.Name == name && f.Description == description && f.ExternalRef == externalRef &&
			sameManagedBy(f.ManagedBy, managedBy) && sameDefinition(target, spec, graph) {
			write(w, http.StatusOK, s.keyed(f, false))
			return
		}
	}

	if errs := s.check(body); len(errs) > 0 {
		write(w, http.StatusBadRequest, map[string]any{"status": 400, "title": "Bad Request",
			"detail": "The flow isn't valid", "errors": errs, "warnings": []any{}})
		return
	}

	status := http.StatusOK
	if f == nil {
		f = &Flow{ID: s.id(), Key: key, TriggerKey: triggerKey(key)}
		s.Flows[f.ID] = f
		status = http.StatusCreated
	}
	if f.Key == "" {
		f.Key = key // adopted builder flow: keeps its id and trigger key
	}
	if f.TriggerKey == "" {
		f.TriggerKey = triggerKey(key)
	}
	f.Name, f.Description, f.ExternalRef, f.ManagedBy, f.Archived = name, description, externalRef, managedBy, false
	f.Puts++

	target := f.Draft
	if publish {
		target = f.Active
	}
	if !sameDefinition(target, spec, graph) {
		v := &FlowVersion{Number: int64(len(f.Versions) + 1), Spec: spec, Graph: graph, Compiled: s.compile(f.TriggerKey, spec, graph)}
		if !publish && f.Draft != nil {
			v.Number = f.Draft.Number // one open draft, saved over
			f.Versions[len(f.Versions)-1] = v
		} else {
			f.Versions = append(f.Versions, v)
		}
		if publish {
			f.Active, f.Draft = v, nil
		} else {
			f.Draft = v
		}
	}
	write(w, status, s.keyed(f, true))
}

func sameManagedBy(a, b map[string]any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return str(a, "tool") == str(b, "tool") && str(a, "source") == str(b, "source")
}

func sameDefinition(v *FlowVersion, spec, graph map[string]any) bool {
	if v == nil || (v.Spec == nil && v.Graph == nil) {
		return false
	}
	if spec != nil {
		return v.Spec != nil && jsonnorm.Equal(v.Spec, spec)
	}
	return v.Graph != nil && jsonnorm.Equal(v.Graph, graph)
}

// ---- Toy compiler and validator ---------------------------------------------------------------------------------

func issue(nodeKey, code, field, path, message string) map[string]any {
	return map[string]any{"nodeKey": emptyToNil(nodeKey), "code": code, "field": emptyToNil(field), "path": emptyToNil(path), "message": message}
}

// check returns the issues of body's spec or graph.
func (s *Server) check(body map[string]any) []map[string]any {
	errs := []map[string]any{}
	if spec, ok := body["spec"].(map[string]any); ok {
		steps, _ := spec["steps"].([]any)
		if len(steps) == 0 {
			return append(errs, issue("", "STEPS_REQUIRED", "", "steps", "A flow needs at least one step"))
		}
		seen := map[string]string{}
		var walk func(list []any, path string)
		walk = func(list []any, path string) {
			local := map[string]bool{}
			for _, raw := range list {
				step, _ := raw.(map[string]any)
				local[str(step, "key")] = true
			}
			for i, raw := range list {
				step, _ := raw.(map[string]any)
				at, key := fmt.Sprintf("%s[%d]", path, i), str(step, "key")
				if previous, dup := seen[key]; dup {
					errs = append(errs, issue(key, "DUPLICATE_STEP_KEY", "", at+".key", "Step key '"+key+"' is also used at "+previous))
				}
				seen[key] = at
				for _, field := range []string{"next", "onTrue", "onFalse"} {
					if target, ok := step[field].(string); ok && !local[target] {
						errs = append(errs, issue(key, "INVALID_JUMP", field, at+"."+field,
							fmt.Sprintf("%q isn't a step in this list; steps can only jump to steps in the same list", target)))
					}
				}
				if body, ok := step["steps"].([]any); ok {
					walk(body, at+".steps")
				}
			}
		}
		walk(steps, "steps")
		return errs
	}
	graph, _ := body["graph"].(map[string]any)
	if graph == nil {
		return append(errs, issue("", "DEFINITION_REQUIRED", "", "", "Send spec or graph"))
	}
	keys := map[string]bool{}
	nodes, _ := graph["nodes"].([]any)
	for _, raw := range nodes {
		node, _ := raw.(map[string]any)
		keys[str(node, "key")] = true
	}
	edges, _ := graph["edges"].([]any)
	for i, raw := range edges {
		edge, _ := raw.(map[string]any)
		for _, end := range []string{"sourceKey", "targetKey"} {
			if !keys[str(edge, end)] {
				errs = append(errs, issue(str(edge, "sourceKey"), "UNKNOWN_NODE", end, fmt.Sprintf("edges[%d].%s", i, end),
					"Edge references unknown node "+str(edge, end)))
			}
		}
	}
	return errs
}

// compile turns a spec into a minimal graph (trigger, one node per step, edges in list order); a graph gets the
// flow's trigger key and loses its ui positions.
func (s *Server) compile(trigger string, spec, graph map[string]any) map[string]any {
	if graph != nil {
		var nodes []any
		list, _ := graph["nodes"].([]any)
		for _, raw := range list {
			node, _ := raw.(map[string]any)
			copied := map[string]any{}
			for k, v := range node {
				if k != "ui" {
					copied[k] = v
				}
			}
			if t := str(node, "type"); t == "HTTP_TRIGGER" || t == "STRIPE_WEBHOOK" {
				configuration := map[string]any{}
				for k, v := range object(node, "configuration") {
					configuration[k] = v
				}
				configuration["triggerKey"] = trigger
				copied["configuration"] = configuration
			}
			nodes = append(nodes, copied)
		}
		return map[string]any{"nodes": nodes, "edges": graph["edges"]}
	}
	triggerType := "HTTP_TRIGGER"
	if t, _ := object(spec, "trigger")["type"].(string); strings.EqualFold(t, "stripe") {
		triggerType = "STRIPE_WEBHOOK"
	}
	nodes := []any{map[string]any{"key": "trigger", "name": "Trigger", "type": triggerType, "configuration": map[string]any{"triggerKey": trigger}}}
	edges := []any{}
	var walk func(list []any, from, port string)
	walk = func(list []any, from, port string) {
		previous, previousPort := from, port
		for _, raw := range list {
			step, _ := raw.(map[string]any)
			key := str(step, "key")
			nodes = append(nodes, map[string]any{"key": key, "name": key, "type": "STEP", "configuration": map[string]any{}})
			if previous != "" {
				edges = append(edges, map[string]any{"sourceKey": previous, "sourcePort": previousPort, "targetKey": key, "targetPort": "in"})
			}
			previous, previousPort = key, "out"
			if body, ok := step["steps"].([]any); ok {
				walk(body, key, "each")
				previousPort = "done"
			}
		}
	}
	steps, _ := spec["steps"].([]any)
	walk(steps, "trigger", "out")
	return map[string]any{"nodes": nodes, "edges": edges}
}

// AddKeyedFlow stores a published, unmanaged flow written by key (by an SDK, or a configuration that's since been
// removed), with spec as its source.
func (s *Server) AddKeyedFlow(key, name string, spec map[string]any) *Flow {
	s.Lock()
	defer s.Unlock()
	f := &Flow{ID: s.id(), Key: key, Name: name, TriggerKey: triggerKey(key)}
	v := &FlowVersion{Number: 1, Spec: spec, Compiled: s.compile(f.TriggerKey, spec, nil)}
	f.Versions, f.Active = []*FlowVersion{v}, v
	s.Flows[f.ID] = f
	return f
}
