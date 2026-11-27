package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// ---- Shared -----------------------------------------------------------------------------------------------------

type page[T any] struct {
	Content    []T  `json:"content"`
	Last       bool `json:"last"`
	TotalPages int  `json:"totalPages"`
}

// listAll walks a paginated list endpoint.
func listAll[T any](ctx context.Context, c *Client, path string, query url.Values) ([]T, error) {
	var all []T
	for number := 0; ; number++ {
		q := url.Values{}
		for key, values := range query {
			q[key] = values
		}
		q.Set("page", strconv.Itoa(number))
		q.Set("size", "200")
		var result page[T]
		if _, err := c.Do(ctx, http.MethodGet, path, q, nil, &result); err != nil {
			return nil, err
		}
		all = append(all, result.Content...)
		if result.Last || len(result.Content) == 0 || number+1 >= result.TotalPages {
			return all, nil
		}
	}
}

// ---- Organisation -----------------------------------------------------------------------------------------------

type Organisation struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (c *Client) GetOrganisation(ctx context.Context) (*Organisation, error) {
	var out Organisation
	_, err := c.DoRaw(ctx, http.MethodGet, fmt.Sprintf("/organisations/%d", c.cfg.OrganisationID), nil, nil, &out)
	return &out, err
}

// ---- Credentials ------------------------------------------------------------------------------------------------

type Credential struct {
	ID            int64          `json:"id,omitempty"`
	Name          string         `json:"name"`
	Type          string         `json:"type"`
	Enabled       bool           `json:"enabled"`
	Configuration map[string]any `json:"configuration"`
	// Secret is only sent; Ortyx never returns it. Empty keeps the stored secret on update.
	Secret     string `json:"secret,omitempty"`
	Configured bool   `json:"configured,omitempty"`
}

// FindCredentialsByName returns every credential whose name is exactly name.
func (c *Client) FindCredentialsByName(ctx context.Context, name string) ([]Credential, error) {
	found, err := listAll[Credential](ctx, c, "/credentials", url.Values{"exact.name": {name}})
	if err != nil {
		return nil, err
	}
	// The database comparison may ignore case; identity is the exact name.
	var exact []Credential
	for _, credential := range found {
		if credential.Name == name {
			exact = append(exact, credential)
		}
	}
	return exact, nil
}

func (c *Client) GetCredential(ctx context.Context, id int64) (*Credential, error) {
	var out Credential
	_, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/credentials/%d", id), nil, nil, &out)
	return &out, err
}

func (c *Client) CreateCredential(ctx context.Context, in Credential) (*Credential, error) {
	var out Credential
	_, err := c.Do(ctx, http.MethodPost, "/credentials", nil, in, &out)
	return &out, err
}

func (c *Client) UpdateCredential(ctx context.Context, id int64, in Credential) (*Credential, error) {
	var out Credential
	_, err := c.Do(ctx, http.MethodPut, fmt.Sprintf("/credentials/%d", id), nil, in, &out)
	return &out, err
}

func (c *Client) DeleteCredential(ctx context.Context, id int64) error {
	_, err := c.Do(ctx, http.MethodDelete, fmt.Sprintf("/credentials/%d", id), nil, nil, nil)
	return err
}

// ---- Integrations -----------------------------------------------------------------------------------------------

type Integration struct {
	ID             int64               `json:"id,omitempty"`
	Name           string              `json:"name"`
	Key            string              `json:"key,omitempty"`
	Description    string              `json:"description,omitempty"`
	Enabled        bool                `json:"enabled"`
	CurrentVersion *IntegrationVersion `json:"currentVersion,omitempty"`
}

type IntegrationVersion struct {
	ID            int64          `json:"id,omitempty"`
	IntegrationID int64          `json:"integrationId,omitempty"`
	VersionNumber int64          `json:"versionNumber,omitempty"`
	ExecutionType string         `json:"executionType"`
	Enabled       bool           `json:"enabled"`
	Note          string         `json:"note,omitempty"`
	Configuration map[string]any `json:"configuration"`
	InputSchema   map[string]any `json:"inputSchema"`
	OutputSchema  map[string]any `json:"outputSchema"`
}

func (c *Client) FindIntegrationsByName(ctx context.Context, name string) ([]Integration, error) {
	found, err := listAll[Integration](ctx, c, "/integrations", url.Values{"exact.name": {name}})
	if err != nil {
		return nil, err
	}
	var exact []Integration
	for _, integration := range found {
		if integration.Name == name {
			exact = append(exact, integration)
		}
	}
	return exact, nil
}

func (c *Client) GetIntegration(ctx context.Context, id int64) (*Integration, error) {
	var out Integration
	_, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/integrations/%d", id), nil, nil, &out)
	return &out, err
}

func (c *Client) GetIntegrationByKey(ctx context.Context, key string) (*Integration, error) {
	var out Integration
	_, err := c.Do(ctx, http.MethodGet, "/integrations/by-key/"+url.PathEscape(key), nil, nil, &out)
	return &out, err
}

func (c *Client) CreateIntegration(ctx context.Context, in Integration) (*Integration, error) {
	var out Integration
	_, err := c.Do(ctx, http.MethodPost, "/integrations", nil, in, &out)
	return &out, err
}

func (c *Client) UpdateIntegration(ctx context.Context, id int64, in Integration) (*Integration, error) {
	var out Integration
	_, err := c.Do(ctx, http.MethodPut, fmt.Sprintf("/integrations/%d", id), nil, in, &out)
	return &out, err
}

func (c *Client) DeleteIntegration(ctx context.Context, id int64) error {
	_, err := c.Do(ctx, http.MethodDelete, fmt.Sprintf("/integrations/%d", id), nil, nil, nil)
	return err
}

// IntegrationVersions lists every version, newest first.
func (c *Client) IntegrationVersions(ctx context.Context, id int64) ([]IntegrationVersion, error) {
	var out []IntegrationVersion
	_, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/integrations/%d/versions", id), nil, nil, &out)
	return out, err
}

// PublishIntegrationVersion publishes a version. With ifChanged, Ortyx returns the current version instead when its
// settings are the same; created tells the two apart.
func (c *Client) PublishIntegrationVersion(ctx context.Context, id int64, in IntegrationVersion, ifChanged bool) (version *IntegrationVersion, created bool, err error) {
	var out IntegrationVersion
	status, err := c.Do(ctx, http.MethodPost, fmt.Sprintf("/integrations/%d/versions", id), url.Values{"ifChanged": {strconv.FormatBool(ifChanged)}}, in, &out)
	return &out, status == http.StatusCreated, err
}

func (c *Client) SetIntegrationVersionEnabled(ctx context.Context, integrationID, versionID int64, enabled bool) (*IntegrationVersion, error) {
	var out IntegrationVersion
	_, err := c.Do(ctx, http.MethodPatch, fmt.Sprintf("/integrations/%d/versions/%d", integrationID, versionID), nil, map[string]any{"enabled": enabled}, &out)
	return &out, err
}

// ---- Roles and abilities ----------------------------------------------------------------------------------------

type Ability struct {
	ID   int64  `json:"id"`
	Key  string `json:"key,omitempty"`
	Name string `json:"name,omitempty"`
}

type Role struct {
	ID        int64     `json:"id,omitempty"`
	Name      string    `json:"name"`
	Key       string    `json:"key,omitempty"`
	Abilities []Ability `json:"abilities"`
}

func (c *Client) Abilities(ctx context.Context) ([]Ability, error) {
	var out []Ability
	_, err := c.Do(ctx, http.MethodGet, "/abilities", nil, nil, &out)
	return out, err
}

func (c *Client) FindRolesByName(ctx context.Context, name string) ([]Role, error) {
	var found []Role
	if _, err := c.Do(ctx, http.MethodGet, "/roles/all", url.Values{"exact.name": {name}}, nil, &found); err != nil {
		return nil, err
	}
	var exact []Role
	for _, role := range found {
		if role.Name == name {
			exact = append(exact, role)
		}
	}
	return exact, nil
}

func (c *Client) GetRole(ctx context.Context, id int64) (*Role, error) {
	var out Role
	_, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/roles/%d", id), nil, nil, &out)
	return &out, err
}

func (c *Client) CreateRole(ctx context.Context, in Role) (*Role, error) {
	var out Role
	_, err := c.Do(ctx, http.MethodPost, "/roles", nil, in, &out)
	return &out, err
}

func (c *Client) UpdateRole(ctx context.Context, id int64, in Role) (*Role, error) {
	var out Role
	_, err := c.Do(ctx, http.MethodPut, fmt.Sprintf("/roles/%d", id), nil, in, &out)
	return &out, err
}

func (c *Client) DeleteRole(ctx context.Context, id int64) error {
	_, err := c.Do(ctx, http.MethodDelete, fmt.Sprintf("/roles/%d", id), nil, nil, nil)
	return err
}

// ---- API clients ------------------------------------------------------------------------------------------------

type APIClient struct {
	ID        int64   `json:"id,omitempty"`
	Label     string  `json:"label"`
	Enabled   bool    `json:"enabled"`
	ExpiresAt *string `json:"expiresAt"`
	ClientID  string  `json:"clientId,omitempty"`
	RoleIDs   []int64 `json:"roleIds"`
	AllFlows  bool    `json:"allFlows"`
	FlowIDs   []int64 `json:"flowIds"`
}

// APIClientSecret is what create and rotate return: the only time Ortyx shows the secret.
type APIClientSecret struct {
	Client       APIClient `json:"client"`
	ClientSecret string    `json:"clientSecret"`
	TokenURL     string    `json:"tokenUrl"`
}

func (c *Client) GetAPIClient(ctx context.Context, id int64) (*APIClient, error) {
	var out APIClient
	_, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/api-clients/%d", id), nil, nil, &out)
	return &out, err
}

func (c *Client) CreateAPIClient(ctx context.Context, in APIClient) (*APIClientSecret, error) {
	var out APIClientSecret
	_, err := c.Do(ctx, http.MethodPost, "/api-clients", nil, in, &out)
	return &out, err
}

func (c *Client) UpdateAPIClient(ctx context.Context, id int64, in APIClient) (*APIClient, error) {
	var out APIClient
	_, err := c.Do(ctx, http.MethodPut, fmt.Sprintf("/api-clients/%d", id), nil, in, &out)
	return &out, err
}

func (c *Client) RotateAPIClientSecret(ctx context.Context, id int64) (*APIClientSecret, error) {
	var out APIClientSecret
	_, err := c.Do(ctx, http.MethodPost, fmt.Sprintf("/api-clients/%d/rotate-secret", id), nil, nil, &out)
	return &out, err
}

func (c *Client) DeleteAPIClient(ctx context.Context, id int64) error {
	_, err := c.Do(ctx, http.MethodDelete, fmt.Sprintf("/api-clients/%d", id), nil, nil, nil)
	return err
}
