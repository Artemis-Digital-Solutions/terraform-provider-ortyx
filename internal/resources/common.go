// Package resources holds the Ortyx managed resources.
package resources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"

	"github.com/Artemis-Digital-Solutions/terraform-provider-ortyx/internal/client"
)

// base gives every resource the configured client.
type base struct{ client *client.Client }

func (b *base) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("expected *client.Client, got %T", req.ProviderData))
		return
	}
	b.client = c
}

// parseID reads a Terraform id (a string) as an Ortyx id.
func parseID(id string) (int64, error) {
	value, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64)
	if err != nil || value < 1 {
		return 0, fmt.Errorf("%q isn't an Ortyx id (a positive whole number)", id)
	}
	return value, nil
}

func idString(id int64) string { return strconv.FormatInt(id, 10) }

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// privateGetter and privateSetter are the parts of privatestate.ProviderData resources use; the framework's type is
// internal, so it's described by its methods.
type privateGetter interface {
	GetKey(ctx context.Context, key string) ([]byte, diag.Diagnostics)
}
type privateSetter interface {
	SetKey(ctx context.Context, key string, value []byte) diag.Diagnostics
}

// getPrivateString reads a JSON string stored in private state ("" when absent).
func getPrivateString(ctx context.Context, private privateGetter, key string) (string, diag.Diagnostics) {
	if private == nil {
		return "", nil
	}
	data, diags := private.GetKey(ctx, key)
	if diags.HasError() || len(data) == 0 {
		return "", diags
	}
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return "", nil
	}
	return value, diags
}

// setPrivateString stores a string in private state (which must hold JSON).
func setPrivateString(ctx context.Context, private privateSetter, key, value string) diag.Diagnostics {
	data, _ := json.Marshal(value)
	return private.SetKey(ctx, key, data)
}

func idList(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = idString(id)
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}
