package mongodb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var dbRolePrivilegeObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"db":         types.StringType,
	"collection": types.StringType,
	"actions":    types.ListType{ElemType: types.StringType},
}}

var dbRoleInheritedObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"db":   types.StringType,
	"role": types.StringType,
}}

type dbRoleResourceModel struct {
	ID               types.String `tfsdk:"id"`
	Database         types.String `tfsdk:"database"`
	Name             types.String `tfsdk:"name"`
	Privileges       types.Set    `tfsdk:"privilege"`
	InheritedRoles   types.Set    `tfsdk:"inherited_role"`
	AuthRestrictions types.Set    `tfsdk:"authentication_restriction"`
}

type dbRolePrivilegeModel struct {
	Db         types.String `tfsdk:"db"`
	Collection types.String `tfsdk:"collection"`
	Actions    types.List   `tfsdk:"actions"`
}

type dbRoleInheritedModel struct {
	Db   types.String `tfsdk:"db"`
	Role types.String `tfsdk:"role"`
}

type dbRoleResource struct {
	config *MongoDatabaseConfiguration
}

func newDBRoleResource() resource.Resource { return &dbRoleResource{} }

var (
	_ resource.Resource                = &dbRoleResource{}
	_ resource.ResourceWithConfigure   = &dbRoleResource{}
	_ resource.ResourceWithImportState = &dbRoleResource{}
	_ resource.ResourceWithIdentity    = &dbRoleResource{}
)

func (r *dbRoleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_db_role"
}

func (r *dbRoleResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = identityschema.Schema{
		Attributes: map[string]identityschema.Attribute{
			"id": identityschema.StringAttribute{
				RequiredForImport: true,
				Description:       "Base64-encoded ID of the role, in the format `database.role`.",
			},
		},
	}
}

func (r *dbRoleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Provides a custom MongoDB role. Use custom roles to define sets of privileges, optionally inheriting other roles, that can be granted to users.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Base64-encoded ID of the role, in the format `database.role`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"database": schema.StringAttribute{
				MarkdownDescription: "Database of the role. Defaults to `admin`. A role created in a specific database can only be inherited by other roles in the same database.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("admin"),
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Name of the custom role. It can only contain letters, digits, underscores and dashes, and must not be the name of an existing custom role or of a [built-in role](https://www.mongodb.com/docs/manual/reference/built-in-roles/).",
				Required:            true,
			},
		},
		Blocks: map[string]schema.Block{
			"privilege": schema.SetNestedBlock{
				MarkdownDescription: "A privilege granted by the role: a set of actions on a database or collection.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"db": schema.StringAttribute{
							Optional:            true,
							MarkdownDescription: "Database on which the actions are granted.",
						},
						"collection": schema.StringAttribute{
							Optional:            true,
							MarkdownDescription: "Collection on which the actions are granted. If empty, the actions are granted on all collections in `db`.",
						},
						"actions": schema.ListAttribute{
							MarkdownDescription: "Privilege actions to grant. See [privilege actions](https://www.mongodb.com/docs/manual/reference/privilege-actions/) for the complete list.",
							Optional:            true,
							ElementType:         types.StringType,
						},
					},
				},
			},
			"inherited_role": schema.SetNestedBlock{
				MarkdownDescription: "A role whose privileges this role inherits.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"db": schema.StringAttribute{
							Optional:            true,
							MarkdownDescription: "Database of the inherited role. This should be `admin` for all roles except `read` and `readWrite`.",
						},
						"role": schema.StringAttribute{
							Required:            true,
							MarkdownDescription: "Name of the inherited role: another custom role or a [built-in role](https://www.mongodb.com/docs/manual/reference/built-in-roles/).",
						},
					},
				},
			},
			"authentication_restriction": schema.SetNestedBlock{
				MarkdownDescription: "Restricts the client and server addresses that users granted this role may connect from and to. Maps to MongoDB's role [`authenticationRestrictions`](https://www.mongodb.com/docs/manual/reference/method/db.createRole/#authentication-restrictions) (MongoDB 3.6+). May be repeated; a connection is allowed if it satisfies any one block. The configured value is kept in state as written; the provider does not read restrictions back from the server.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"client_source": schema.ListAttribute{
							Optional:            true,
							ElementType:         types.StringType,
							MarkdownDescription: "IP addresses or CIDR ranges from which a user granted this role is allowed to connect.",
						},
						"server_address": schema.ListAttribute{
							Optional:            true,
							ElementType:         types.StringType,
							MarkdownDescription: "IP addresses or CIDR ranges of the MongoDB server addresses a user granted this role is allowed to connect to.",
						},
					},
				},
			},
		},
	}
}

func (r *dbRoleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	config, ok := req.ProviderData.(*MongoDatabaseConfiguration)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("expected *MongoDatabaseConfiguration, got %T", req.ProviderData))
		return
	}
	r.config = config
}

func (r *dbRoleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan dbRoleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to database", err.Error())
		return
	}

	roleName := plan.Name.ValueString()
	database := plan.Database.ValueString()
	roleList, diags := inheritedFromSet(ctx, plan.InheritedRoles)
	resp.Diagnostics.Append(diags...)
	privileges, diags := privilegesFromSet(ctx, plan.Privileges)
	resp.Diagnostics.Append(diags...)
	authRestrictions, arDiags := authRestrictionsFromSet(ctx, plan.AuthRestrictions)
	resp.Diagnostics.Append(arDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := createRole(client, roleName, roleList, privileges, database, authRestrictions); err != nil {
		resp.Diagnostics.AddError("Could not create the role", fmt.Sprintf("creating role %q in database %q: %s", roleName, database, err))
		return
	}

	id := base64.StdEncoding.EncodeToString([]byte(database + "." + roleName))
	var state dbRoleResourceModel
	state.AuthRestrictions = plan.AuthRestrictions
	if err := r.readRoleInto(client, id, &state); err != nil {
		resp.Diagnostics.AddError("Error reading role after create", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.Identity.Set(ctx, dbUserIdentityModel{ID: state.ID})...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *dbRoleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state dbRoleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to database", err.Error())
		return
	}

	if err := r.readRoleInto(client, state.ID.ValueString(), &state); err != nil {
		if errors.Is(err, errNotFound) {
			removeMissing(ctx, resp, err)
			return
		}
		resp.Diagnostics.AddError("Error reading role", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.Identity.Set(ctx, dbUserIdentityModel{ID: state.ID})...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *dbRoleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state dbRoleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to database", err.Error())
		return
	}

	// Mirror the SDKv2 update: drop the existing role, then recreate it.
	oldRole, oldDatabase, err := resourceDatabaseRoleParseId(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("ID mismatch", err.Error())
		return
	}
	if result := client.Database(oldDatabase).RunCommand(ctx, bson.D{{Key: "dropRole", Value: oldRole}}); result.Err() != nil {
		resp.Diagnostics.AddError("Could not update the role", fmt.Sprintf("dropping role %q from database %q before recreating it: %s", oldRole, oldDatabase, result.Err()))
		return
	}

	roleName := plan.Name.ValueString()
	database := plan.Database.ValueString()
	roleList, diags := inheritedFromSet(ctx, plan.InheritedRoles)
	resp.Diagnostics.Append(diags...)
	privileges, diags := privilegesFromSet(ctx, plan.Privileges)
	resp.Diagnostics.Append(diags...)
	authRestrictions, arDiags := authRestrictionsFromSet(ctx, plan.AuthRestrictions)
	resp.Diagnostics.Append(arDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := createRole(client, roleName, roleList, privileges, database, authRestrictions); err != nil {
		resp.Diagnostics.AddError("Could not update the role", fmt.Sprintf("recreating role %q in database %q: %s", roleName, database, err))
		return
	}

	id := base64.StdEncoding.EncodeToString([]byte(database + "." + roleName))
	var newState dbRoleResourceModel
	newState.AuthRestrictions = plan.AuthRestrictions
	if err := r.readRoleInto(client, id, &newState); err != nil {
		resp.Diagnostics.AddError("Error reading role after update", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.Identity.Set(ctx, dbUserIdentityModel{ID: newState.ID})...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
}

func (r *dbRoleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state dbRoleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to database", err.Error())
		return
	}

	roleName, database, err := resourceDatabaseRoleParseId(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("ID mismatch", err.Error())
		return
	}
	if result := client.Database(database).RunCommand(ctx, bson.D{{Key: "dropRole", Value: roleName}}); result.Err() != nil {
		resp.Diagnostics.AddError("Could not delete the role", fmt.Sprintf("dropping role %q from database %q: %s", roleName, database, result.Err()))
		return
	}
}

func (r *dbRoleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughWithIdentity(ctx, path.Root("id"), path.Root("id"), req, resp)
}

func (r *dbRoleResource) readRoleInto(client *mongo.Client, id string, m *dbRoleResourceModel) error {
	roleName, database, err := resourceDatabaseRoleParseId(id)
	if err != nil {
		return err
	}
	result, err := getRole(client, roleName, database)
	if err != nil {
		return fmt.Errorf("reading role %q in database %q: %w", roleName, database, err)
	}
	if len(result.Roles) == 0 {
		return fmt.Errorf("role %q in database %q: %w", roleName, database, errNotFound)
	}

	inheritedValues := make([]attr.Value, 0, len(result.Roles[0].InheritedRoles))
	for _, s := range result.Roles[0].InheritedRoles {
		obj, diags := types.ObjectValue(dbRoleInheritedObjectType.AttrTypes, map[string]attr.Value{
			"db":   types.StringValue(s.Db),
			"role": types.StringValue(s.Role),
		})
		if diags.HasError() {
			return fmt.Errorf("building inherited_role value")
		}
		inheritedValues = append(inheritedValues, obj)
	}
	inheritedSet, diags := types.SetValue(dbRoleInheritedObjectType, inheritedValues)
	if diags.HasError() {
		return fmt.Errorf("building inherited_role set")
	}

	privilegeValues := make([]attr.Value, 0, len(result.Roles[0].Privileges))
	for _, s := range result.Roles[0].Privileges {
		// Sort actions for a stable set representation (matches SDKv2 read).
		actions := make([]string, len(s.Actions))
		copy(actions, s.Actions)
		sort.Strings(actions)
		actionValues := make([]attr.Value, 0, len(actions))
		for _, a := range actions {
			actionValues = append(actionValues, types.StringValue(a))
		}
		actionsList, diags := types.ListValue(types.StringType, actionValues)
		if diags.HasError() {
			return fmt.Errorf("building privilege actions list")
		}
		obj, diags := types.ObjectValue(dbRolePrivilegeObjectType.AttrTypes, map[string]attr.Value{
			"db":         types.StringValue(s.Resource.Db),
			"collection": types.StringValue(s.Resource.Collection),
			"actions":    actionsList,
		})
		if diags.HasError() {
			return fmt.Errorf("building privilege value")
		}
		privilegeValues = append(privilegeValues, obj)
	}
	privilegeSet, diags := types.SetValue(dbRolePrivilegeObjectType, privilegeValues)
	if diags.HasError() {
		return fmt.Errorf("building privilege set")
	}

	m.ID = types.StringValue(id)
	m.Name = types.StringValue(roleName)
	m.Database = types.StringValue(database)
	m.InheritedRoles = inheritedSet
	m.Privileges = privilegeSet
	return nil
}

func inheritedFromSet(ctx context.Context, set types.Set) ([]Role, diag.Diagnostics) {
	var diags diag.Diagnostics
	if set.IsNull() || set.IsUnknown() {
		return nil, diags
	}
	var models []dbRoleInheritedModel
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

func privilegesFromSet(ctx context.Context, set types.Set) ([]PrivilegeDto, diag.Diagnostics) {
	var diags diag.Diagnostics
	if set.IsNull() || set.IsUnknown() {
		return nil, diags
	}
	var models []dbRolePrivilegeModel
	diags.Append(set.ElementsAs(ctx, &models, false)...)
	if diags.HasError() {
		return nil, diags
	}
	privileges := make([]PrivilegeDto, 0, len(models))
	for _, m := range models {
		var actions []string
		if !m.Actions.IsNull() && !m.Actions.IsUnknown() {
			diags.Append(m.Actions.ElementsAs(ctx, &actions, false)...)
		}
		privileges = append(privileges, PrivilegeDto{
			Db:         m.Db.ValueString(),
			Collection: m.Collection.ValueString(),
			Actions:    actions,
		})
	}
	return privileges, diags
}

func resourceDatabaseRoleParseId(id string) (string, string, error) {
	result, errEncoding := base64.StdEncoding.DecodeString(id)

	if errEncoding != nil {
		return "", "", fmt.Errorf("unexpected format of ID Error : %s", errEncoding)
	}
	parts := strings.SplitN(string(result), ".", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("unexpected format of ID (%s), expected database.roleName", id)
	}

	database := parts[0]
	roleName := parts[1]

	return roleName, database, nil
}
