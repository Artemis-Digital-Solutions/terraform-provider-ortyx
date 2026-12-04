package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fake struct {
	tokens   atomic.Int32
	requests atomic.Int32
	handler  func(w http.ResponseWriter, r *http.Request, attempt int32)
}

func (f *fake) server(t *testing.T) (*httptest.Server, *Client) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			n := f.tokens.Add(1)
			if err := r.ParseForm(); err != nil || r.Form.Get("client_secret") != "shh" || r.Form.Get("grant_type") != "client_credentials" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"token-` + string(rune('0'+n)) + `","expires_in":300}`))
			return
		}
		f.handler(w, r, f.requests.Add(1))
	}))
	t.Cleanup(server.Close)
	c, err := New(Config{Endpoint: server.URL + "/", OrganisationID: 2, TokenURL: server.URL + "/token", ClientID: "terraform", ClientSecret: "shh", RetryBase: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return server, c
}

func TestNewListsEveryMissingSetting(t *testing.T) {
	_, err := New(Config{Endpoint: "https://api"})
	if err == nil || !strings.Contains(err.Error(), "organisation_id") || !strings.Contains(err.Error(), "client_secret") {
		t.Fatalf("got %v", err)
	}
}

func TestTokenIsCachedAndRefreshedOnceOn401(t *testing.T) {
	f := &fake{}
	f.handler = func(w http.ResponseWriter, r *http.Request, attempt int32) {
		if r.URL.Path != "/organisations/2/credentials/5" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		// The first token is "revoked" on the third request.
		if attempt == 3 && r.Header.Get("Authorization") == "Bearer token-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"id":5,"name":"Discord bot","type":"DISCORD_BOT","enabled":true,"configured":true}`))
	}
	_, c := f.server(t)
	for i := 0; i < 3; i++ {
		credential, err := c.GetCredential(context.Background(), 5)
		if err != nil || credential.Name != "Discord bot" {
			t.Fatalf("call %d: %v %+v", i, err, credential)
		}
	}
	if got := f.tokens.Load(); got != 2 {
		t.Fatalf("expected one cached token plus one refresh, got %d token requests", got)
	}
}

func TestBusyAnswersAreRetriedForEveryMethodAndServerErrorsOnlyForIdempotentOnes(t *testing.T) {
	f := &fake{}
	f.handler = func(w http.ResponseWriter, r *http.Request, attempt int32) {
		if r.Method == http.MethodPost {
			if attempt == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"title":"Internal Server Error","status":500,"detail":"boom"}`))
			return
		}
		if attempt < 5 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"id":1,"name":"x"}`))
	}
	_, c := f.server(t)
	_, err := c.CreateCredential(context.Background(), Credential{Name: "x"})
	if err == nil || !strings.Contains(err.Error(), "boom") || f.requests.Load() != 2 {
		t.Fatalf("POST: expected one 429 retry then the 500 to fail; got %v after %d requests", err, f.requests.Load())
	}
	if _, err := c.GetCredential(context.Background(), 1); err != nil {
		t.Fatalf("GET should succeed after three 502s: %v", err)
	}
}

func TestErrorsCarryOrtyxDetailAndNotFoundIsRecognised(t *testing.T) {
	f := &fake{}
	f.handler = func(w http.ResponseWriter, r *http.Request, attempt int32) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"status":404,"detail":"Credential 9 was not found"}`))
	}
	_, c := f.server(t)
	_, err := c.GetCredential(context.Background(), 9)
	if !IsNotFound(err) || !strings.Contains(err.Error(), "Credential 9 was not found") {
		t.Fatalf("got %v", err)
	}
}

func TestPublishTellsCreatedFromUnchanged(t *testing.T) {
	f := &fake{}
	f.handler = func(w http.ResponseWriter, r *http.Request, attempt int32) {
		if r.URL.Query().Get("ifChanged") != "true" {
			t.Errorf("ifChanged not sent: %s", r.URL.RawQuery)
		}
		if attempt == 1 {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = w.Write([]byte(`{"id":10,"versionNumber":1}`))
	}
	_, c := f.server(t)
	_, created, _ := c.PublishIntegrationVersion(context.Background(), 4, IntegrationVersion{}, true)
	_, again, _ := c.PublishIntegrationVersion(context.Background(), 4, IntegrationVersion{}, true)
	if !created || again {
		t.Fatalf("created=%v again=%v", created, again)
	}
}

func TestListFollowsPagesAndKeepsOnlyExactNames(t *testing.T) {
	f := &fake{}
	f.handler = func(w http.ResponseWriter, r *http.Request, attempt int32) {
		if r.URL.Query().Get("exact.name") != "Discord bot" {
			t.Errorf("exact.name not sent: %s", r.URL.RawQuery)
		}
		if r.URL.Query().Get("page") == "0" {
			_, _ = w.Write([]byte(`{"content":[{"id":1,"name":"Discord bot"}],"last":false,"totalPages":2}`))
			return
		}
		_, _ = w.Write([]byte(`{"content":[{"id":2,"name":"discord bot"}],"last":true,"totalPages":2}`))
	}
	_, c := f.server(t)
	found, err := c.FindCredentialsByName(context.Background(), "Discord bot")
	if err != nil || len(found) != 1 || found[0].ID != 1 {
		t.Fatalf("got %+v %v", found, err)
	}
}

func TestRedactHidesSecretsAtAnyDepth(t *testing.T) {
	got := Redact([]byte(`{"name":"x","secret":"s1","client":{"clientSecret":"s2"},"list":[{"password":"s3"}],"blank":{"secret":""}}`))
	for _, secret := range []string{"s1", "s2", "s3"} {
		if strings.Contains(got, `"`+secret+`"`) {
			t.Fatalf("%s leaked: %s", secret, got)
		}
	}
	if !strings.Contains(got, `"name":"x"`) {
		t.Fatalf("non-secret field lost: %s", got)
	}
}

func TestRetryAfterUsesSecondsOrFallbackAndIsCapped(t *testing.T) {
	if got := retryAfter("2", time.Second, time.Minute); got != 2*time.Second {
		t.Fatalf("got %v", got)
	}
	if got := retryAfter("", 3*time.Second, time.Minute); got != 3*time.Second {
		t.Fatalf("got %v", got)
	}
	if got := retryAfter("3600", time.Second, time.Minute); got != time.Minute {
		t.Fatalf("got %v", got)
	}
}

func TestFlowValidationProblemsCarryTheirIssues(t *testing.T) {
	const problem = `{"status":400,"detail":"The flow isn't valid","errors":[{"nodeKey":"inner","code":"INVALID_JUMP","field":null,"path":"steps[1].steps[0].next","message":"\"notify\" isn't a step in this list"}],"warnings":[{"nodeKey":"x","code":"UNREACHABLE_NODE","field":"in","message":"never reached"}]}`
	f := &fake{}
	f.handler = func(w http.ResponseWriter, r *http.Request, _ int32) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(problem))
	}
	_, c := f.server(t)

	_, err := c.UpsertFlow(context.Background(), "stripe.dunning", FlowUpsert{Name: "x"})
	validation := AsFlowValidationError(err)
	if validation == nil || len(validation.Errors) != 1 || len(validation.Warnings) != 1 {
		t.Fatalf("expected a FlowValidationError with one error and one warning, got %v", err)
	}
	if got := validation.Errors[0].String(); got != `steps[1].steps[0].next: "notify" isn't a step in this list` {
		t.Fatalf("issue named by its path, got %q", got)
	}
	if got := validation.Warnings[0].String(); got != "x.in: never reached" {
		t.Fatalf("issue without a path named by node and field, got %q", got)
	}

	// /flows/validate answering 400 is an invalid result, not an error.
	result, err := c.ValidateFlow(context.Background(), "spec", map[string]any{})
	if err != nil || result.Valid || len(result.Errors) != 1 {
		t.Fatalf("got %+v, %v", result, err)
	}
}
