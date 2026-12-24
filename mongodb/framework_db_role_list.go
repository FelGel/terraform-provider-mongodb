package mongodb

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/list"
	listschema "github.com/hashicorp/terraform-plugin-framework/list/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var (
	_ list.ListResource              = &dbRoleListResource{}
	_ list.ListResourceWithConfigure = &dbRoleListResource{}
)

func newDBRoleListResource() list.ListResource { return &dbRoleListResource{} }

type dbRoleListResource struct {
	config *MongoDatabaseConfiguration
}

func (r *dbRoleListResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_db_role"
}

func (r *dbRoleListResource) ListResourceConfigSchema(_ context.Context, _ list.ListResourceSchemaRequest, resp *list.ListResourceSchemaResponse) {
	resp.Schema = listschema.Schema{
		MarkdownDescription: "Lists all custom MongoDB roles across databases. Use with `terraform query` (Terraform 1.14 and later).",
	}
}

func (r *dbRoleListResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if config, ok := providerConfig(req.ProviderData, &resp.Diagnostics); ok {
		r.config = config
	}
}

func (r *dbRoleListResource) List(ctx context.Context, req list.ListRequest, stream *list.ListResultsStream) {
	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		stream.Results = listError("Error connecting to database", err)
		return
	}

	// rolesInfo has no forAllDBs option, so enumerate databases and query each.
	var dbs struct {
		Databases []struct{ Name string }
	}
	if err := client.Database("admin").RunCommand(ctx, bson.D{{Key: "listDatabases", Value: 1}}).Decode(&dbs); err != nil {
		stream.Results = listError("Failed to list databases", err)
		return
	}

	stream.Results = func(push func(list.ListResult) bool) {
		for _, db := range dbs.Databases {
			var roles SingleResultGetRole
			if err := client.Database(db.Name).RunCommand(ctx, bson.D{{Key: "rolesInfo", Value: 1}}).Decode(&roles); err != nil {
				tflog.Warn(ctx, "Skipping database: cannot read its roles", map[string]any{"database": db.Name, "error": err.Error()})
				continue
			}
			for _, role := range roles.Roles {
				id := encodeID(role.Db, role.Role)
				result := req.NewListResult(ctx)
				result.DisplayName = role.Role
				result.Diagnostics.Append(result.Identity.Set(ctx, dbUserIdentityModel{ID: types.StringValue(id)})...)
				if !push(result) {
					return
				}
			}
		}
	}
}
