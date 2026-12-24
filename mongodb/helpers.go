package mongodb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/resource"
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
