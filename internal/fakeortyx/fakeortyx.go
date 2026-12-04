// Package fakeortyx is an in-memory Ortyx API for the provider's tests: the endpoints the provider calls, with the
// behaviour it relies on (exact-name search, ifChanged publishing, write-only secrets, set-once keys, rotation, and
// the flow by-key upsert, validation and managed-flow rules).
package fakeortyx

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/jsonnorm"
)

const (
	OrganisationID = 2
	ClientID       = "terraform"
	ClientSecret   = "terraform-secret"
)

type Credential struct {
	ID            int64          `json:"id"`
	Name          string         `json:"name"`
	Type          string         `json:"type"`
	Enabled       bool           `json:"enabled"`
	Configuration map[string]any `json:"configuration"`
	Secret        string         `json:"-"`
	SecretWrites  int            `json:"-"`
}

type Version struct {
	ID            int64          `json:"id"`
	IntegrationID int64          `json:"integrationId"`
	VersionNumber int64          `json:"versionNumber"`
	ExecutionType string         `json:"executionType"`
	Enabled       bool           `json:"enabled"`
	Note          string         `json:"note,omitempty"`
	Configuration map[string]any `json:"configuration"`
	InputSchema   map[string]any `json:"inputSchema"`
	OutputSchema  map[string]any `json:"outputSchema"`
}

type Integration struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Key         string     `json:"key,omitempty"`
	Description string     `json:"description,omitempty"`
	Enabled     bool       `json:"enabled"`
	Versions    []*Version `json:"-"`
}

type Ability struct {
	ID   int64  `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

type Role struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Key       string    `json:"key,omitempty"`
	Abilities []Ability `json:"abilities"`
}

type APIClient struct {
	ID        int64   `json:"id"`
	Label     string  `json:"label"`
	Enabled   bool    `json:"enabled"`
	ExpiresAt *string `json:"expiresAt"`
	ClientID  string  `json:"clientId"`
	RoleIDs   []int64 `json:"roleIds"`
	AllFlows  bool    `json:"allFlows"`
	FlowIDs   []int64 `json:"flowIds"`
	Secret    string  `json:"-"`
}

// Server is the fake. Tests read and change its maps under Lock/Unlock.
type Server struct {
	*httptest.Server
	sync.Mutex
	nextID       int64
	Credentials  map[int64]*Credential
	Integrations map[int64]*Integration
	Roles        map[int64]*Role
	APIClients   map[int64]*APIClient
	Flows        map[int64]*Flow
	Abilities    []Ability
	// Usage maps an integration id to flows that use it; deleting it then answers 409.
	Usage map[int64]string
}

func New(t *testing.T) *Server {
	s := &Server{nextID: 100, Credentials: map[int64]*Credential{}, Integrations: map[int64]*Integration{},
		Roles: map[int64]*Role{}, APIClients: map[int64]*APIClient{}, Flows: map[int64]*Flow{}, Usage: map[int64]string{}}
	for i, key := range []string{"flows:read", "flows:create", "flows:update", "flows:publish", "flows:archive",
		"flows:trigger", "flows:executions:read", "integrations:read", "credentials:read"} {
		s.Abilities = append(s.Abilities, Ability{ID: int64(i + 1), Key: key, Name: key})
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func (s *Server) id() int64 { s.nextID++; return s.nextID }

// ProviderConfig is the provider block for this server.
func (s *Server) ProviderConfig() string {
	return fmt.Sprintf(`
provider "ortyx" {
  endpoint        = %q
  organisation_id = %d
  token_url       = "%s/token"
  client_id       = %q
  client_secret   = %q
}
`, s.URL, OrganisationID, s.URL, ClientID, ClientSecret)
}

// AddCredential stores a credential as if made in the UI.
func (s *Server) AddCredential(name, kind, secret string) *Credential {
	s.Lock()
	defer s.Unlock()
	c := &Credential{ID: s.id(), Name: name, Type: kind, Enabled: true, Configuration: map[string]any{}, Secret: secret}
	s.Credentials[c.ID] = c
	return c
}

// AddIntegration stores an integration with one version per configuration, as if made in the UI.
func (s *Server) AddIntegration(name, key string, configurations ...map[string]any) *Integration {
	s.Lock()
	defer s.Unlock()
	in := &Integration{ID: s.id(), Name: name, Key: key, Enabled: true}
	s.Integrations[in.ID] = in
	for _, configuration := range configurations {
		s.publish(in, Version{ExecutionType: "HTTP", Enabled: true, Configuration: configuration})
	}
	return in
}

// PublishOutside publishes a version as someone in the UI would.
func (s *Server) PublishOutside(id int64, configuration map[string]any) *Version {
	s.Lock()
	defer s.Unlock()
	return s.publish(s.Integrations[id], Version{ExecutionType: "HTTP", Enabled: true, Configuration: configuration})
}

func (s *Server) publish(in *Integration, body Version) *Version {
	v := body
	v.ID, v.IntegrationID, v.VersionNumber = s.id(), in.ID, int64(len(in.Versions)+1)
	if v.Configuration == nil {
		v.Configuration = map[string]any{}
	}
	if v.InputSchema == nil {
		v.InputSchema = map[string]any{}
	}
	if v.OutputSchema == nil {
		v.OutputSchema = map[string]any{}
	}
	in.Versions = append(in.Versions, &v)
	return &v
}

func (in *Integration) current() *Version {
	for i := len(in.Versions) - 1; i >= 0; i-- {
		if in.Versions[i].Enabled {
			return in.Versions[i]
		}
	}
	return nil
}

func (in *Integration) resource() map[string]any {
	out := map[string]any{"id": in.ID, "name": in.Name, "enabled": in.Enabled}
	if in.Key != "" {
		out["key"] = in.Key
	}
	if in.Description != "" {
		out["description"] = in.Description
	}
	if current := in.current(); current != nil {
		out["currentVersion"] = current
	}
	return out
}

func (c *Credential) resource() map[string]any {
	return map[string]any{"id": c.ID, "name": c.Name, "type": c.Type, "enabled": c.Enabled,
		"configuration": c.Configuration, "configured": c.Secret != ""}
}

// ---- HTTP -------------------------------------------------------------------------------------------------------

func write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func problem(w http.ResponseWriter, status int, detail string) {
	write(w, status, map[string]any{"status": status, "detail": detail})
}

func page[T any](items []T) map[string]any {
	return map[string]any{"content": items, "page": 0, "size": 200, "totalElements": len(items), "totalPages": 1, "last": true}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/token" {
		_ = r.ParseForm()
		if r.Form.Get("client_id") != ClientID || r.Form.Get("client_secret") != ClientSecret {
			write(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized_client"})
			return
		}
		write(w, http.StatusOK, map[string]any{"access_token": "test-token", "expires_in": 300})
		return
	}
	if r.Header.Get("Authorization") != "Bearer test-token" {
		problem(w, http.StatusUnauthorized, "no token")
		return
	}
	prefix := fmt.Sprintf("/organisations/%d", OrganisationID)
	if r.URL.Path == prefix && r.Method == http.MethodGet {
		write(w, http.StatusOK, map[string]any{"id": OrganisationID, "name": "MilSim"})
		return
	}
	if !strings.HasPrefix(r.URL.Path, prefix+"/") {
		problem(w, http.StatusNotFound, "no such organisation")
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, prefix+"/"), "/")
	var body map[string]any
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		_ = decoder.Decode(&body)
	}
	s.Lock()
	defer s.Unlock()
	switch parts[0] {
	case "credentials":
		s.credentials(w, r, parts[1:], body)
	case "integrations":
		s.integrations(w, r, parts[1:], body)
	case "abilities":
		write(w, http.StatusOK, s.Abilities)
	case "roles":
		s.roles(w, r, parts[1:], body)
	case "api-clients":
		s.apiClients(w, r, parts[1:], body)
	case "flows":
		s.flows(w, r, parts[1:], body)
	default:
		problem(w, http.StatusNotFound, "no such endpoint")
	}
}

func pathID(parts []string, i int) int64 {
	if len(parts) <= i {
		return 0
	}
	id, _ := strconv.ParseInt(parts[i], 10, 64)
	return id
}

func str(body map[string]any, key string) string { value, _ := body[key].(string); return value }
func boolean(body map[string]any, key string) bool {
	value, _ := body[key].(bool)
	return value
}
func object(body map[string]any, key string) map[string]any {
	value, _ := body[key].(map[string]any)
	if value == nil {
		return map[string]any{}
	}
	return value
}
func ids(body map[string]any, key string) []int64 {
	out := []int64{}
	list, _ := body[key].([]any)
	for _, item := range list {
		if number, ok := item.(json.Number); ok {
			value, _ := number.Int64()
			out = append(out, value)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (s *Server) credentials(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	id := pathID(parts, 0)
	switch {
	case len(parts) == 0 || parts[0] == "":
		if r.Method == http.MethodGet {
			name := r.URL.Query().Get("exact.name")
			var found []map[string]any
			for _, c := range s.Credentials {
				// Like MySQL's default collation: the comparison ignores case.
				if name == "" || strings.EqualFold(c.Name, name) {
					found = append(found, c.resource())
				}
			}
			write(w, http.StatusOK, page(found))
			return
		}
		if str(body, "secret") == "" {
			problem(w, http.StatusBadRequest, "Credential secret is required")
			return
		}
		c := &Credential{ID: s.id(), Name: str(body, "name"), Type: str(body, "type"), Enabled: boolean(body, "enabled"),
			Configuration: object(body, "configuration"), Secret: str(body, "secret"), SecretWrites: 1}
		s.Credentials[c.ID] = c
		write(w, http.StatusCreated, c.resource())
	default:
		c := s.Credentials[id]
		if c == nil {
			problem(w, http.StatusNotFound, fmt.Sprintf("Credential %d was not found", id))
			return
		}
		switch r.Method {
		case http.MethodGet:
			write(w, http.StatusOK, c.resource())
		case http.MethodPut:
			c.Name, c.Type, c.Enabled, c.Configuration = str(body, "name"), str(body, "type"), boolean(body, "enabled"), object(body, "configuration")
			if secret := str(body, "secret"); secret != "" {
				c.Secret = secret
				c.SecretWrites++
			}
			write(w, http.StatusOK, c.resource())
		case http.MethodDelete:
			delete(s.Credentials, id)
			write(w, http.StatusNoContent, nil)
		}
	}
}

func (s *Server) integrations(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	if len(parts) == 0 || parts[0] == "" {
		if r.Method == http.MethodGet {
			name := r.URL.Query().Get("exact.name")
			var found []map[string]any
			for _, in := range s.Integrations {
				if name == "" || strings.EqualFold(in.Name, name) {
					found = append(found, in.resource())
				}
			}
			write(w, http.StatusOK, page(found))
			return
		}
		key := str(body, "key")
		for _, other := range s.Integrations {
			if key != "" && other.Key == key {
				problem(w, http.StatusConflict, "Integration key "+key+" is already used by "+other.Name)
				return
			}
		}
		in := &Integration{ID: s.id(), Name: str(body, "name"), Key: key, Description: str(body, "description"), Enabled: boolean(body, "enabled")}
		s.Integrations[in.ID] = in
		write(w, http.StatusCreated, in.resource())
		return
	}
	if parts[0] == "by-key" && len(parts) == 2 {
		for _, in := range s.Integrations {
			if in.Key == parts[1] {
				write(w, http.StatusOK, in.resource())
				return
			}
		}
		problem(w, http.StatusNotFound, "Integration "+parts[1]+" was not found in this organisation")
		return
	}
	in := s.Integrations[pathID(parts, 0)]
	if in == nil {
		problem(w, http.StatusNotFound, "Integration "+parts[0]+" was not found in this organisation")
		return
	}
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			write(w, http.StatusOK, in.resource())
		case http.MethodPut:
			if key := str(body, "key"); key != "" && key != in.Key {
				if in.Key != "" {
					problem(w, http.StatusBadRequest, "Integration key "+in.Key+" can't be changed")
					return
				}
				in.Key = key
			}
			in.Name, in.Description, in.Enabled = str(body, "name"), str(body, "description"), boolean(body, "enabled")
			write(w, http.StatusOK, in.resource())
		case http.MethodDelete:
			if flows := s.Usage[in.ID]; flows != "" {
				problem(w, http.StatusConflict, "Integration "+in.Name+" is used by "+flows+"; remove it from those flows first")
				return
			}
			delete(s.Integrations, in.ID)
			write(w, http.StatusNoContent, nil)
		}
		return
	}
	// versions
	if len(parts) == 2 {
		if r.Method == http.MethodGet {
			newestFirst := make([]*Version, 0, len(in.Versions))
			for i := len(in.Versions) - 1; i >= 0; i-- {
				newestFirst = append(newestFirst, in.Versions[i])
			}
			write(w, http.StatusOK, newestFirst)
			return
		}
		next := Version{ExecutionType: str(body, "executionType"), Enabled: true, Note: str(body, "note"),
			Configuration: object(body, "configuration"), InputSchema: object(body, "inputSchema"), OutputSchema: object(body, "outputSchema")}
		if current := in.current(); r.URL.Query().Get("ifChanged") == "true" && current != nil &&
			current.ExecutionType == next.ExecutionType && jsonnorm.Equal(current.Configuration, next.Configuration) &&
			jsonnorm.Equal(current.InputSchema, next.InputSchema) && jsonnorm.Equal(current.OutputSchema, next.OutputSchema) {
			write(w, http.StatusOK, current)
			return
		}
		write(w, http.StatusCreated, s.publish(in, next))
		return
	}
	versionID := pathID(parts, 2)
	for _, version := range in.Versions {
		if version.ID == versionID {
			version.Enabled = boolean(body, "enabled")
			write(w, http.StatusOK, version)
			return
		}
	}
	problem(w, http.StatusNotFound, "no such version")
}

func (s *Server) roleFromBody(role *Role, body map[string]any) bool {
	role.Name, role.Key = str(body, "name"), str(body, "key")
	role.Abilities = nil
	list, _ := body["abilities"].([]any)
	for _, item := range list {
		id, _ := item.(map[string]any)["id"].(json.Number).Int64()
		found := false
		for _, ability := range s.Abilities {
			if ability.ID == id {
				role.Abilities = append(role.Abilities, ability)
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (s *Server) roles(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	if len(parts) == 0 || parts[0] == "" || parts[0] == "all" {
		if r.Method == http.MethodGet {
			name := r.URL.Query().Get("exact.name")
			found := []*Role{}
			for _, role := range s.Roles {
				if name == "" || strings.EqualFold(role.Name, name) {
					found = append(found, role)
				}
			}
			write(w, http.StatusOK, found)
			return
		}
		role := &Role{ID: s.id()}
		if !s.roleFromBody(role, body) {
			problem(w, http.StatusNotFound, "One or more abilities do not exist")
			return
		}
		s.Roles[role.ID] = role
		write(w, http.StatusCreated, role)
		return
	}
	role := s.Roles[pathID(parts, 0)]
	if role == nil {
		problem(w, http.StatusNotFound, "role not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		write(w, http.StatusOK, role)
	case http.MethodPut:
		if !s.roleFromBody(role, body) {
			problem(w, http.StatusNotFound, "One or more abilities do not exist")
			return
		}
		write(w, http.StatusOK, role)
	case http.MethodDelete:
		delete(s.Roles, role.ID)
		write(w, http.StatusNoContent, nil)
	}
}

func (s *Server) apiClients(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	fill := func(c *APIClient) {
		c.Label, c.Enabled, c.AllFlows = str(body, "label"), boolean(body, "enabled"), boolean(body, "allFlows")
		c.RoleIDs, c.FlowIDs = ids(body, "roleIds"), ids(body, "flowIds")
		c.ExpiresAt = nil
		if expires := str(body, "expiresAt"); expires != "" {
			c.ExpiresAt = &expires
		}
	}
	secret := func(c *APIClient) map[string]any {
		return map[string]any{"client": c, "clientSecret": c.Secret, "tokenUrl": s.URL + "/token"}
	}
	if len(parts) == 0 || parts[0] == "" {
		c := &APIClient{ID: s.id()}
		fill(c)
		c.ClientID = fmt.Sprintf("ortyx-org-%d-%d", OrganisationID, c.ID)
		c.Secret = fmt.Sprintf("secret-%d-1", c.ID)
		s.APIClients[c.ID] = c
		write(w, http.StatusCreated, secret(c))
		return
	}
	c := s.APIClients[pathID(parts, 0)]
	if c == nil {
		problem(w, http.StatusNotFound, "API client not found")
		return
	}
	switch {
	case len(parts) == 2 && parts[1] == "rotate-secret":
		c.Secret = c.Secret[:strings.LastIndex(c.Secret, "-")] + "-" + strconv.Itoa(1+int(c.Secret[len(c.Secret)-1]-'0'))
		write(w, http.StatusOK, secret(c))
	case r.Method == http.MethodGet:
		write(w, http.StatusOK, c)
	case r.Method == http.MethodPut:
		fill(c)
		write(w, http.StatusOK, c)
	case r.Method == http.MethodDelete:
		delete(s.APIClients, c.ID)
		write(w, http.StatusNoContent, nil)
	}
}
