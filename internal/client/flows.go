package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ---- Flows (docs/terraform-provider.md §2.5–2.8) -----------------------------------------------------------------

// FlowManagedBy marks a flow as written by a tool (§2.8). Ortyx fills ClientID from the caller's token.
type FlowManagedBy struct {
	Tool     string `json:"tool"`
	ClientID string `json:"clientId,omitempty"`
	Source   string `json:"source,omitempty"`
}

// FlowSource is the definition a version was written from by key: exactly one of Spec or Graph. Ortyx answers null
// (or both fields null) for a version saved any other way, e.g. in the builder.
type FlowSource struct {
	VersionNumber int64          `json:"versionNumber"`
	Spec          map[string]any `json:"spec"`
	Graph         map[string]any `json:"graph"`
}

// Known reports whether the version remembers its definition.
func (s *FlowSource) Known() bool { return s != nil && (s.Spec != nil || s.Graph != nil) }

// FlowIssue is one validation error or warning. Path is where it is in the spec (steps[2].onTrue) when known.
type FlowIssue struct {
	NodeKey string `json:"nodeKey,omitempty"`
	Code    string `json:"code,omitempty"`
	Field   string `json:"field,omitempty"`
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
}

// Where names the issue's place: its spec path, else node key and field.
func (i FlowIssue) Where() string {
	switch {
	case i.Path != "":
		return i.Path
	case i.NodeKey != "" && i.Field != "":
		return i.NodeKey + "." + i.Field
	case i.NodeKey != "":
		return i.NodeKey
	default:
		return i.Field
	}
}

func (i FlowIssue) String() string {
	if where := i.Where(); where != "" {
		return where + ": " + i.Message
	}
	return i.Message
}

// FlowUpsert is the body of PUT /flows/by-key/{key}. Description and ExternalRef are sent as null when unset (the
// upsert replaces them); ManagedBy null releases the flow.
type FlowUpsert struct {
	FlowID      *int64         `json:"flowId,omitempty"`
	Name        string         `json:"name"`
	Description *string        `json:"description"`
	ExternalRef *string        `json:"externalRef"`
	Spec        map[string]any `json:"spec,omitempty"`
	Graph       map[string]any `json:"graph,omitempty"`
	Publish     bool           `json:"publish"`
	ManagedBy   *FlowManagedBy `json:"managedBy"`
}

// KeyedFlow is what every by-key call answers.
type KeyedFlow struct {
	ID               int64          `json:"id"`
	Key              string         `json:"key"`
	Name             string         `json:"name"`
	Description      string         `json:"description"`
	ExternalRef      string         `json:"externalRef"`
	ManagedBy        *FlowManagedBy `json:"managedBy"`
	Status           string         `json:"status"`
	PublishedVersion *int64         `json:"publishedVersion"`
	DraftVersion     *int64         `json:"draftVersion"`
	Published        *FlowSource    `json:"published"`
	Draft            *FlowSource    `json:"draft"`
	TriggerKey       string         `json:"triggerKey"`
	TriggerURL       string         `json:"triggerUrl"`
	CompiledGraph    map[string]any `json:"compiledGraph"`
	Changed          bool           `json:"changed"`
	Warnings         []FlowIssue    `json:"warnings"`
}

// Flow is the plain flow resource (GET /flows/{id}), used before a flow has a key.
type Flow struct {
	ID               int64  `json:"id"`
	Key              string `json:"key"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	ExternalRef      string `json:"externalRef"`
	Status           string `json:"status"`
	PublishedVersion *int64 `json:"publishedVersion"`
}

// FlowValidation is the answer of POST /flows/validate.
type FlowValidation struct {
	Valid    bool        `json:"valid"`
	Errors   []FlowIssue `json:"errors"`
	Warnings []FlowIssue `json:"warnings"`
}

// FlowValidationError is a 400 whose ProblemDetail lists validation issues: nothing was saved.
type FlowValidationError struct {
	*APIError
	Errors   []FlowIssue
	Warnings []FlowIssue
}

func (e *FlowValidationError) Unwrap() error { return e.APIError }

// AsFlowValidationError returns the issues of a 400 that carries them (nil otherwise).
func AsFlowValidationError(err error) *FlowValidationError {
	var validation *FlowValidationError
	if errors.As(err, &validation) {
		return validation
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
		return nil
	}
	var body struct {
		Errors   []FlowIssue `json:"errors"`
		Warnings []FlowIssue `json:"warnings"`
	}
	if json.Unmarshal(apiErr.Body, &body) != nil || len(body.Errors) == 0 {
		return nil
	}
	return &FlowValidationError{APIError: apiErr, Errors: body.Errors, Warnings: body.Warnings}
}

func flowKeyPath(key string) string { return "/flows/by-key/" + url.PathEscape(key) }

// UpsertFlow creates or updates the flow with this key. A 400 with issues comes back as a *FlowValidationError.
func (c *Client) UpsertFlow(ctx context.Context, key string, in FlowUpsert) (*KeyedFlow, error) {
	var out KeyedFlow
	_, err := c.Do(ctx, http.MethodPut, flowKeyPath(key), nil, in, &out)
	if validation := AsFlowValidationError(err); validation != nil {
		return nil, validation
	}
	return &out, err
}

func (c *Client) GetFlowByKey(ctx context.Context, key string) (*KeyedFlow, error) {
	var out KeyedFlow
	_, err := c.Do(ctx, http.MethodGet, flowKeyPath(key), nil, nil, &out)
	return &out, err
}

// DeleteFlowByKey archives the flow, or deletes it for good with purge.
func (c *Client) DeleteFlowByKey(ctx context.Context, key string, purge bool) error {
	var query url.Values
	if purge {
		query = url.Values{"purge": {"true"}}
	}
	_, err := c.Do(ctx, http.MethodDelete, flowKeyPath(key), query, nil, nil)
	return err
}

func (c *Client) GetFlow(ctx context.Context, id int64) (*Flow, error) {
	var out Flow
	_, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/flows/%d", id), nil, nil, &out)
	return &out, err
}

// ArchiveFlow archives a flow by id (POST /flows/{id}/archive); DeleteFlow deletes it.
func (c *Client) ArchiveFlow(ctx context.Context, id int64) error {
	_, err := c.Do(ctx, http.MethodPost, fmt.Sprintf("/flows/%d/archive", id), nil, nil, nil)
	return err
}

func (c *Client) DeleteFlow(ctx context.Context, id int64) error {
	_, err := c.Do(ctx, http.MethodDelete, fmt.Sprintf("/flows/%d", id), nil, nil, nil)
	return err
}

// ValidateFlow checks a spec or graph against the organisation without saving it. kind is "spec" or "graph". An
// answer of 400 with issues is returned as an invalid FlowValidation, not an error.
func (c *Client) ValidateFlow(ctx context.Context, kind string, definition map[string]any) (*FlowValidation, error) {
	if kind != "spec" && kind != "graph" {
		return nil, fmt.Errorf("unknown flow definition kind %q", kind)
	}
	var out FlowValidation
	_, err := c.Do(ctx, http.MethodPost, "/flows/validate", nil, map[string]any{kind: definition}, &out)
	if validation := AsFlowValidationError(err); validation != nil {
		return &FlowValidation{Valid: false, Errors: validation.Errors, Warnings: validation.Warnings}, nil
	}
	if err != nil {
		return nil, err
	}
	if len(out.Errors) > 0 {
		out.Valid = false
	}
	return &out, nil
}

// IsArchived reports whether Ortyx answered with an archived flow.
func IsArchived(status string) bool { return strings.EqualFold(status, "ARCHIVED") }
