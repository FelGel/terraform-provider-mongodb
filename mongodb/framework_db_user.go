package mongodb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var dbUserRoleObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"db":   types.StringType,
	"role": types.StringType,
}}

type dbUserResourceModel struct {
	ID                types.String `tfsdk:"id"`
	AuthDatabase      types.String `tfsdk:"auth_database"`
	Name              types.String `tfsdk:"name"`
	Password          types.String `tfsdk:"password"`
	PasswordWO        types.String `tfsdk:"password_wo"`
	PasswordWOVersion types.String `tfsdk:"password_wo_version"`
	AuthMechanism     types.String `tfsdk:"auth_mechanism"`
	Roles             types.Set    `tfsdk:"role"`
	AuthRestrictions  types.Set    `tfsdk:"authentication_restriction"`
}

type authRestrictionModel struct {
	ClientSource  types.List `tfsdk:"client_source"`
	ServerAddress types.List `tfsdk:"server_address"`
}

type dbUserRoleModel struct {
	Db   types.String `tfsdk:"db"`
	Role types.String `tfsdk:"role"`
}

type dbUserResource struct {
	config *MongoDatabaseConfiguration
}

func newDBUserResource() resource.Resource { return &dbUserResource{} }

var (
	_ resource.Resource                     = &dbUserResource{}
	_ resource.ResourceWithConfigure        = &dbUserResource{}
	_ resource.ResourceWithImportState      = &dbUserResource{}
	_ resource.ResourceWithModifyPlan       = &dbUserResource{}
	_ resource.ResourceWithConfigValidators = &dbUserResource{}
	_ resource.ResourceWithIdentity         = &dbUserResource{}
)

func (r *dbUserResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_db_user"
}

func (r *dbUserResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = identityschema.Schema{
		Attributes: map[string]identityschema.Attribute{
			"id": identityschema.StringAttribute{
				RequiredForImport: true,
				Description:       "Base64-encoded ID of the user, in the format `auth_database.username`.",
			},
		},
	}
}

func (r *dbUserResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Provides a MongoDB database user. Each user has a set of roles that grant access to databases.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Base64-encoded ID of the user, in the format `auth_database.username`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"auth_database": schema.StringAttribute{
				MarkdownDescription: "Database against which MongoDB authenticates the user. Required for password users; set to `$external` for `MONGODB-AWS` users.",
				Optional:            true,
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Username for authenticating to MongoDB. For `MONGODB-AWS` this must be a valid AWS IAM ARN (`arn:aws:iam::<account-id>:(user|role)/<name>`). Changing it forces a new user.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"password": schema.StringAttribute{
				MarkdownDescription: "User's password, stored in state as plain text. Mutually exclusive with `password_wo`; one of them is required for password users. See [Sensitive Data in State](https://developer.hashicorp.com/terraform/state/sensitive-data).",
				Optional:            true,
				Computed:            true,
				Sensitive:           true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"password_wo": schema.StringAttribute{
				MarkdownDescription: "User's password, supplied via configuration and **never stored in state** (Terraform 1.11+). Mutually exclusive with `password`; requires `password_wo_version`.",
				Optional:            true,
				Sensitive:           true,
				WriteOnly:           true,
				Validators: []validator.String{
					stringvalidator.ConflictsWith(path.MatchRoot("password")),
					stringvalidator.AlsoRequires(path.MatchRoot("password_wo_version")),
				},
			},
			"password_wo_version": schema.StringAttribute{
				MarkdownDescription: "Change this value to rotate the write-only `password_wo`. Write-only values are not tracked in state, so this is the update trigger.",
				Optional:            true,
			},
			"auth_mechanism": schema.StringAttribute{
				MarkdownDescription: "Authentication mechanism: `MONGODB-AWS` (Amazon DocumentDB IAM authentication) or empty (standard SCRAM password authentication). With `MONGODB-AWS`, `password` and `password_wo` must not be set.",
				Optional:            true,
			},
		},
		Blocks: map[string]schema.Block{
			"role": schema.SetNestedBlock{
				MarkdownDescription: "A role granted to the user and the database it applies to. A role on the `admin` database can include privileges that apply to other databases. At most 1000 roles (Amazon DocumentDB's per-user cap).",
				Validators: []validator.Set{
					setvalidator.SizeAtMost(1000),
				},
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"db": schema.StringAttribute{
							Optional:            true,
							MarkdownDescription: "Database on which the user has the role.",
						},
						"role": schema.StringAttribute{
							Required:            true,
							MarkdownDescription: "Name of the role to grant: a [built-in role](https://www.mongodb.com/docs/manual/reference/built-in-roles/) or a custom role (see `mongodb_db_role`).",
						},
					},
				},
			},
			"authentication_restriction": schema.SetNestedBlock{
				MarkdownDescription: "Restricts the client and server addresses the user may connect from and to. Maps to MongoDB's user [`authenticationRestrictions`](https://www.mongodb.com/docs/manual/reference/method/db.createUser/#authentication-restrictions) (MongoDB 3.6+). May be repeated; a connection is allowed if it satisfies any one block. The configured value is kept in state as written; the provider does not read restrictions back from the server.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"client_source": schema.ListAttribute{
							Optional:            true,
							ElementType:         types.StringType,
							MarkdownDescription: "IP addresses or CIDR ranges from which the user is allowed to connect.",
						},
						"server_address": schema.ListAttribute{
							Optional:            true,
							ElementType:         types.StringType,
							MarkdownDescription: "IP addresses or CIDR ranges of the MongoDB server addresses the user is allowed to connect to.",
						},
					},
				},
			},
		},
	}
}

func (r *dbUserResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// ConfigValidators nudges practitioners toward the write-only password when the
// plaintext `password` is set (HashiCorp's recommended pairing). The hard
// mutual-exclusion and "version required" rules are attribute validators on
// password_wo; the IAM (MONGODB-AWS) rejection is handled in ModifyPlan via
// validateDBUserDiff on the effective password.
func (r *dbUserResource) ConfigValidators(_ context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{
		resourcevalidator.PreferWriteOnlyAttribute(
			path.MatchRoot("password"),
			path.MatchRoot("password_wo"),
		),
	}
}

// effectivePassword returns the password to apply, preferring the stored
// `password` attribute and falling back to the write-only `password_wo` value —
// which lives only in config, never in plan or state.
func effectivePassword(ctx context.Context, config tfsdk.Config, plan dbUserResourceModel) (string, diag.Diagnostics) {
	if pw := plan.Password.ValueString(); pw != "" {
		return pw, nil
	}
	var wo types.String
	diags := config.GetAttribute(ctx, path.Root("password_wo"), &wo)
	return wo.ValueString(), diags
}

// ModifyPlan ports the SDKv2 customizeDiffDBUser cross-field logic.
func (r *dbUserResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}
	var plan dbUserResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	authMechanism := plan.AuthMechanism.ValueString()
	name := plan.Name.ValueString()

	if !validDBUserAuthMechanism(authMechanism) {
		resp.Diagnostics.AddError("Invalid db_user configuration", fmt.Sprintf(`auth_mechanism must be "MONGODB-AWS" or empty; got %q`, authMechanism))
		return
	}

	// Suppress password diffs for IAM users on update: password is irrelevant for
	// MONGODB-AWS, so pin it to prior state instead of erroring.
	if authMechanism == "MONGODB-AWS" && !req.State.Raw.IsNull() {
		var state dbUserResourceModel
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() {
			return
		}
		plan.Password = state.Password
	}

	password, pwDiags := effectivePassword(ctx, req.Config, plan)
	resp.Diagnostics.Append(pwDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := validateDBUserDiff(authMechanism, password); err != nil {
		resp.Diagnostics.AddError("Invalid db_user configuration", err.Error())
		return
	}

	if authMechanism == "MONGODB-AWS" && !iamARNRegex.MatchString(name) {
		resp.Diagnostics.AddError("Invalid db_user configuration",
			`name must be a valid IAM ARN (arn:aws:iam::<account-id>:(user|role)/<name>) when auth_mechanism is "MONGODB-AWS"`)
		return
	}

	if authMechanism != "MONGODB-AWS" && (plan.AuthDatabase.IsNull() || plan.AuthDatabase.ValueString() == "") {
		resp.Diagnostics.AddError("Invalid db_user configuration", "auth_database is required when auth_mechanism is not set")
		return
	}

	plan.AuthDatabase = types.StringValue(resolveAuthDatabase(authMechanism, plan.AuthDatabase.ValueString()))
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

func (r *dbUserResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan dbUserResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to database", err.Error())
		return
	}

	database := plan.AuthDatabase.ValueString()
	userName := plan.Name.ValueString()
	authMechanism := plan.AuthMechanism.ValueString()
	roleList, diags := rolesFromSet(ctx, plan.Roles)
	resp.Diagnostics.Append(diags...)
	authRestrictions, arDiags := authRestrictionsFromSet(ctx, plan.AuthRestrictions)
	resp.Diagnostics.Append(arDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	if authMechanism == "MONGODB-AWS" {
		if err := createIAMUser(client, userName, roleList, authRestrictions); err != nil {
			resp.Diagnostics.AddError("Could not create the user", fmt.Sprintf("creating user %q in database %q: %s", userName, database, err))
			return
		}
	} else {
		pw, pwDiags := effectivePassword(ctx, req.Config, plan)
		resp.Diagnostics.Append(pwDiags...)
		if resp.Diagnostics.HasError() {
			return
		}
		user := DbUser{Name: userName, Password: pw}
		if err := createUser(client, user, roleList, database, authRestrictions); err != nil {
			resp.Diagnostics.AddError("Could not create the user", fmt.Sprintf("creating user %q in database %q: %s", userName, database, err))
			return
		}
	}

	id := base64.StdEncoding.EncodeToString([]byte(database + "." + userName))
	var state dbUserResourceModel
	state.Password = knownOrEmpty(plan.Password)
	state.PasswordWOVersion = plan.PasswordWOVersion
	state.AuthRestrictions = plan.AuthRestrictions
	if err := r.readUserInto(client, id, &state); err != nil {
		resp.Diagnostics.AddError("Error reading user after create", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.Identity.Set(ctx, dbUserIdentityModel{ID: state.ID})...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *dbUserResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state dbUserResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to database", err.Error())
		return
	}

	prevPassword := knownOrEmpty(state.Password)
	if err := r.readUserInto(client, state.ID.ValueString(), &state); err != nil {
		if errors.Is(err, errNotFound) {
			removeMissing(ctx, resp, err)
			return
		}
		resp.Diagnostics.AddError("Error reading user", err.Error())
		return
	}
	state.Password = prevPassword
	resp.Diagnostics.Append(resp.Identity.Set(ctx, dbUserIdentityModel{ID: state.ID})...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *dbUserResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior dbUserResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to database", err.Error())
		return
	}

	database := plan.AuthDatabase.ValueString()
	userName := plan.Name.ValueString()
	authMechanism := plan.AuthMechanism.ValueString()
	roleList, diags := rolesFromSet(ctx, plan.Roles)
	resp.Diagnostics.Append(diags...)
	authRestrictions, arDiags := authRestrictionsFromSet(ctx, plan.AuthRestrictions)
	resp.Diagnostics.Append(arDiags...)
	priorRestrictions, priorDiags := authRestrictionsFromSet(ctx, prior.AuthRestrictions)
	resp.Diagnostics.Append(priorDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	rolesValue := roleList
	if rolesValue == nil {
		rolesValue = []Role{}
	}

	adminDB := client.Database(database)
	var cmd bson.D
	if authMechanism == "MONGODB-AWS" {
		// IAM users: update roles only; password is ignored.
		cmd = bson.D{{Key: "updateUser", Value: userName}, {Key: "roles", Value: rolesValue}}
	} else {
		pw, pwDiags := effectivePassword(ctx, req.Config, plan)
		resp.Diagnostics.Append(pwDiags...)
		if resp.Diagnostics.HasError() {
			return
		}
		cmd = bson.D{{Key: "updateUser", Value: userName}, {Key: "pwd", Value: pw}, {Key: "roles", Value: rolesValue}}
	}
	cmd = appendAuthRestrictionsOnUpdate(cmd, authRestrictions, priorRestrictions)
	if result := adminDB.RunCommand(ctx, cmd); result.Err() != nil {
		resp.Diagnostics.AddError("Could not update the user", fmt.Sprintf("updating user %q in database %q: %s", userName, database, result.Err()))
		return
	}

	id := base64.StdEncoding.EncodeToString([]byte(database + "." + userName))
	var state dbUserResourceModel
	state.Password = knownOrEmpty(plan.Password)
	state.PasswordWOVersion = plan.PasswordWOVersion
	state.AuthRestrictions = plan.AuthRestrictions
	if err := r.readUserInto(client, id, &state); err != nil {
		resp.Diagnostics.AddError("Error reading user after update", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.Identity.Set(ctx, dbUserIdentityModel{ID: state.ID})...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *dbUserResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state dbUserResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to database", err.Error())
		return
	}

	userName, database, err := resourceDatabaseUserParseId(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("ID mismatch", err.Error())
		return
	}
	if result := client.Database(database).RunCommand(ctx, bson.D{{Key: "dropUser", Value: userName}}); result.Err() != nil {
		resp.Diagnostics.AddError("Could not delete the user", fmt.Sprintf("dropping user %q from database %q: %s", userName, database, result.Err()))
		return
	}
}

func (r *dbUserResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughWithIdentity(ctx, path.Root("id"), path.Root("id"), req, resp)
}

// readUserInto populates roles, auth_database, name, auth_mechanism and id from
// the database. Password is left to the caller (mirrors the SDKv2 read, which
// echoes the configured password rather than reading it back).
func (r *dbUserResource) readUserInto(client *mongo.Client, id string, m *dbUserResourceModel) error {
	userName, database, err := resourceDatabaseUserParseId(id)
	if err != nil {
		return err
	}
	result, err := getUser(client, userName, database)
	if err != nil {
		return fmt.Errorf("reading user %q in database %q: %w", userName, database, err)
	}
	if len(result.Users) == 0 {
		return fmt.Errorf("user %q in database %q: %w", userName, database, errNotFound)
	}

	roleValues := make([]attr.Value, 0, len(result.Users[0].Roles))
	for _, role := range result.Users[0].Roles {
		obj, diags := types.ObjectValue(dbUserRoleObjectType.AttrTypes, map[string]attr.Value{
			"db":   types.StringValue(role.Db),
			"role": types.StringValue(role.Role),
		})
		if diags.HasError() {
			return fmt.Errorf("building role value")
		}
		roleValues = append(roleValues, obj)
	}
	roleSet, diags := types.SetValue(dbUserRoleObjectType, roleValues)
	if diags.HasError() {
		return fmt.Errorf("building role set")
	}

	m.ID = types.StringValue(id)
	m.Name = types.StringValue(userName)
	m.AuthDatabase = types.StringValue(database)
	m.Roles = roleSet

	// IAM users live in $external; mechanisms isn't returned for external users.
	isIAM := database == "$external"
	for _, mech := range result.Users[0].Mechanisms {
		if mech == "MONGODB-AWS" {
			isIAM = true
			break
		}
	}
	if isIAM {
		m.AuthMechanism = types.StringValue("MONGODB-AWS")
	} else {
		m.AuthMechanism = types.StringNull()
	}
	return nil
}

// appendAuthRestrictionsOnUpdate adds authenticationRestrictions to updateUser
// only when IaC requires a change. DocumentDB rejects the argument, so it is
// omitted when neither plan nor prior state has restriction blocks. Removing
// the HCL block still sends [] so Community MongoDB converges to empty.
func appendAuthRestrictionsOnUpdate(cmd bson.D, planRestrictions, priorRestrictions bson.A) bson.D {
	switch {
	case len(planRestrictions) > 0:
		return append(cmd, bson.E{Key: "authenticationRestrictions", Value: planRestrictions})
	case len(priorRestrictions) > 0:
		return append(cmd, bson.E{Key: "authenticationRestrictions", Value: bson.A{}})
	default:
		return cmd
	}
}

func rolesFromSet(ctx context.Context, set types.Set) ([]Role, diag.Diagnostics) {
	var diags diag.Diagnostics
	if set.IsNull() || set.IsUnknown() {
		return nil, diags
	}
	var models []dbUserRoleModel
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

// authRestrictionsFromSet builds the MongoDB authenticationRestrictions array
// (each entry a {clientSource, serverAddress} document) from the configured set.
func authRestrictionsFromSet(ctx context.Context, set types.Set) (bson.A, diag.Diagnostics) {
	var diags diag.Diagnostics
	if set.IsNull() || set.IsUnknown() {
		return nil, diags
	}
	var models []authRestrictionModel
	diags.Append(set.ElementsAs(ctx, &models, false)...)
	if diags.HasError() {
		return nil, diags
	}
	arr := bson.A{}
	for _, m := range models {
		doc := bson.D{}
		if !m.ClientSource.IsNull() && !m.ClientSource.IsUnknown() {
			var cs []string
			diags.Append(m.ClientSource.ElementsAs(ctx, &cs, false)...)
			if len(cs) > 0 {
				doc = append(doc, bson.E{Key: "clientSource", Value: cs})
			}
		}
		if !m.ServerAddress.IsNull() && !m.ServerAddress.IsUnknown() {
			var sa []string
			diags.Append(m.ServerAddress.ElementsAs(ctx, &sa, false)...)
			if len(sa) > 0 {
				doc = append(doc, bson.E{Key: "serverAddress", Value: sa})
			}
		}
		arr = append(arr, doc)
	}
	return arr, diags
}

func knownOrEmpty(v types.String) types.String {
	if v.IsNull() || v.IsUnknown() {
		return types.StringValue("")
	}
	return v
}

// resolveAuthDatabase returns the effective auth_database for a user.
// For IAM users (MONGODB-AWS), it always returns "$external" regardless of the input.
// For password users, it returns the provided value unchanged.
func resolveAuthDatabase(authMechanism, currentAuthDB string) string {
	if authMechanism == "MONGODB-AWS" {
		return "$external"
	}
	return currentAuthDB
}

// validateDBUserDiff contains the pure cross-field validation logic, extracted for unit testing.
func validateDBUserDiff(authMechanism, password string) error {
	if authMechanism == "MONGODB-AWS" {
		if password != "" {
			return fmt.Errorf(`password must not be set when auth_mechanism is "MONGODB-AWS"`)
		}
		return nil
	}
	if password == "" {
		return fmt.Errorf("password is required when auth_mechanism is not set")
	}
	return nil
}

func resourceDatabaseUserParseId(id string) (string, string, error) {
	result, errEncoding := base64.StdEncoding.DecodeString(id)

	if errEncoding != nil {
		return "", "", fmt.Errorf("unexpected format of ID Error : %s", errEncoding)
	}
	parts := strings.SplitN(string(result), ".", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("unexpected format of ID (%s), expected attribute1.attribute2", id)
	}

	database := parts[0]
	userName := parts[1]

	return userName, database, nil
}

// validDBUserAuthMechanism reports whether auth_mechanism is supported on a
// db_user: empty (password auth) or "MONGODB-AWS" (IAM).
func validDBUserAuthMechanism(v string) bool {
	return v == "" || v == "MONGODB-AWS"
}
