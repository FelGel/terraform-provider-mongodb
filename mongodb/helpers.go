package mongodb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"iter"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/list"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

func ParseId(id string, expectedParts int) ([]string, error) {
	result, errEncoding := base64.StdEncoding.DecodeString(id)
	if errEncoding != nil {
		return nil, fmt.Errorf("unexpected format of ID Error : %s", errEncoding)
	}
	parts := strings.SplitN(string(result), ".", expectedParts)
	if len(parts) != expectedParts {
		return nil, fmt.Errorf("unexpected format of ID (%s), expected attribute1.attributeN", id)
	}

	for _, part := range parts {
		if part == "" {
			return nil, fmt.Errorf("invalid ID format: %s", result)
		}
	}

	return parts, nil
}

var iamARNRegex = regexp.MustCompile(`^arn:aws:iam::\d{12}:(user|role)/[\w+=,.@/-]+$`)

// errNotFound marks a read of a user, role, collection or index that no longer
// exists in MongoDB.
var errNotFound = errors.New("does not exist")

// removeMissing drops a resource whose object was deleted outside Terraform
// from state, so the next plan recreates it instead of failing.
func removeMissing(ctx context.Context, resp *resource.ReadResponse, err error) {
	tflog.Warn(ctx, "Removing resource from state: not found in MongoDB", map[string]any{"error": err.Error()})
	resp.State.RemoveResource(ctx)
}

// encodeID builds a resource ID: the parts joined with "." and base64-encoded.
func encodeID(parts ...string) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(parts, ".")))
}

// providerConfig extracts the provider configuration handed to a resource or
// list resource's Configure. It returns false when the provider is not yet
// configured, or when the data has the wrong type (adding an error).
func providerConfig(data any, diags *diag.Diagnostics) (*MongoDatabaseConfiguration, bool) {
	if data == nil {
		return nil, false
	}
	config, ok := data.(*MongoDatabaseConfiguration)
	if !ok {
		diags.AddError("Unexpected provider data", fmt.Sprintf("expected *MongoDatabaseConfiguration, got %T", data))
		return nil, false
	}
	return config, true
}

// listError returns list results that carry a single error diagnostic.
func listError(summary string, err error) iter.Seq[list.ListResult] {
	var diags diag.Diagnostics
	diags.AddError(summary, err.Error())
	return list.ListResultsStreamDiagnostics(diags)
}

// roleRefObjectType and roleRefModel describe a {db, role} reference: a user's
// role block and a role's inherited_role block.
var roleRefObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"db":   types.StringType,
	"role": types.StringType,
}}

type roleRefModel struct {
	Db   types.String `tfsdk:"db"`
	Role types.String `tfsdk:"role"`
}

// rolesFromSet converts a set of {db, role} blocks to Roles.
func rolesFromSet(ctx context.Context, set types.Set) ([]Role, diag.Diagnostics) {
	var diags diag.Diagnostics
	if set.IsNull() || set.IsUnknown() {
		return nil, diags
	}
	var models []roleRefModel
	diags.Append(set.ElementsAs(ctx, &models, false)...)
	if diags.HasError() {
		return nil, diags
	}
	roles := make([]Role, 0, len(models))
	for _, m := range models {
		roles = append(roles, Role{Role: m.Role.ValueString(), Db: m.Db.ValueString()})
	}
	return roles, diags
}

// roleSetValue converts Roles read from MongoDB to a set of {db, role} objects.
func roleSetValue(roles []Role) (types.Set, error) {
	values := make([]attr.Value, 0, len(roles))
	for _, role := range roles {
		obj, diags := types.ObjectValue(roleRefObjectType.AttrTypes, map[string]attr.Value{
			"db":   types.StringValue(role.Db),
			"role": types.StringValue(role.Role),
		})
		if diags.HasError() {
			return types.Set{}, fmt.Errorf("building role value")
		}
		values = append(values, obj)
	}
	set, diags := types.SetValue(roleRefObjectType, values)
	if diags.HasError() {
		return types.Set{}, fmt.Errorf("building role set")
	}
	return set, nil
}
