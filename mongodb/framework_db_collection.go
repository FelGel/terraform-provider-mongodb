package mongodb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type dbCollectionResourceModel struct {
	ID                           types.String `tfsdk:"id"`
	Db                           types.String `tfsdk:"db"`
	Name                         types.String `tfsdk:"name"`
	DeletionProtection           types.Bool   `tfsdk:"deletion_protection"`
	ChangeStreamPreAndPostImages types.Bool   `tfsdk:"change_stream_pre_and_post_images"`
}

type dbCollectionResource struct {
	config *MongoDatabaseConfiguration
}

func newDBCollectionResource() resource.Resource { return &dbCollectionResource{} }

var (
	_ resource.Resource                = &dbCollectionResource{}
	_ resource.ResourceWithConfigure   = &dbCollectionResource{}
	_ resource.ResourceWithImportState = &dbCollectionResource{}
	_ resource.ResourceWithIdentity    = &dbCollectionResource{}
)

func (r *dbCollectionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_db_collection"
}

func (r *dbCollectionResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = identityschema.Schema{
		Attributes: map[string]identityschema.Attribute{
			"id": identityschema.StringAttribute{
				RequiredForImport: true,
				Description:       "Base64-encoded ID of the collection, in the format `db.collection`.",
			},
		},
	}
}

func (r *dbCollectionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Provides a MongoDB collection.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Base64-encoded ID of the collection, in the format `db.collection`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"db": schema.StringAttribute{
				MarkdownDescription: "Database in which the collection is created. Changing it forces a new collection.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Collection name. Changing it forces a new collection.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Prevents Terraform from dropping the collection: destroying the resource fails while this is `true`. This is a provider-side setting, not stored in MongoDB. Defaults to `true`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"change_stream_pre_and_post_images": schema.BoolAttribute{
				MarkdownDescription: "Whether to record the full document before and after each change for [change streams](https://www.mongodb.com/docs/manual/changeStreams/#change-streams-with-document-pre--and-post-images) (`changeStreamPreAndPostImages`). Defaults to `false`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
		},
	}
}

func (r *dbCollectionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *dbCollectionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan dbCollectionResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to db", err.Error())
		return
	}

	db := plan.Db.ValueString()
	collectionName := plan.Name.ValueString()
	dbClient := client.Database(db)

	if err := dbClient.CreateCollection(context.Background(), collectionName); err != nil {
		resp.Diagnostics.AddError("Could not create the collection", fmt.Sprintf("creating collection %q in database %q: %s", collectionName, db, err))
		return
	}

	if plan.ChangeStreamPreAndPostImages.ValueBool() {
		if err := setChangeStreamPreAndPostImages(dbClient, collectionName, true); err != nil {
			resp.Diagnostics.AddError("Could not set change stream pre and post images", fmt.Sprintf("collection %q in database %q: %s", collectionName, db, err))
			return
		}
	}

	id := base64.StdEncoding.EncodeToString([]byte(db + "." + collectionName))
	state := plan
	if err := r.readCollectionInto(client, id, &state); err != nil {
		resp.Diagnostics.AddError("Error reading collection after create", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.Identity.Set(ctx, dbUserIdentityModel{ID: state.ID})...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *dbCollectionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state dbCollectionResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to db", err.Error())
		return
	}

	// deletion_protection is a client-side flag, not stored in mongo; preserve it.
	prevDeletionProtection := state.DeletionProtection
	if err := r.readCollectionInto(client, state.ID.ValueString(), &state); err != nil {
		if errors.Is(err, errNotFound) {
			removeMissing(ctx, resp, err)
			return
		}
		resp.Diagnostics.AddError("Error reading collection", err.Error())
		return
	}
	if prevDeletionProtection.IsNull() || prevDeletionProtection.IsUnknown() {
		state.DeletionProtection = types.BoolValue(true)
	} else {
		state.DeletionProtection = prevDeletionProtection
	}
	resp.Diagnostics.Append(resp.Identity.Set(ctx, dbUserIdentityModel{ID: state.ID})...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *dbCollectionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan dbCollectionResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to db", err.Error())
		return
	}

	db, collectionName, err := resourceDatabaseCollectionParseId(plan.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("ID mismatch", err.Error())
		return
	}
	dbClient := client.Database(db)

	if err := setChangeStreamPreAndPostImages(dbClient, collectionName, plan.ChangeStreamPreAndPostImages.ValueBool()); err != nil {
		resp.Diagnostics.AddError("Could not set change stream pre and post images", fmt.Sprintf("collection %q in database %q: %s", collectionName, db, err))
		return
	}

	state := plan
	if err := r.readCollectionInto(client, plan.ID.ValueString(), &state); err != nil {
		resp.Diagnostics.AddError("Error reading collection after update", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.Identity.Set(ctx, dbUserIdentityModel{ID: state.ID})...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *dbCollectionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state dbCollectionResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if state.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError("Deletion protection enabled", "Can't delete collection because deletion protection is enabled")
		return
	}

	client, err := MongoClientInit(ctx, r.config)
	if err != nil {
		resp.Diagnostics.AddError("Error connecting to db", err.Error())
		return
	}

	db, collectionName, err := resourceDatabaseCollectionParseId(state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("ID mismatch", err.Error())
		return
	}
	if err := client.Database(db).Collection(collectionName).Drop(context.Background()); err != nil {
		resp.Diagnostics.AddError("Could not delete the collection", fmt.Sprintf("dropping collection %q from database %q: %s", collectionName, db, err))
		return
	}
}

func (r *dbCollectionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughWithIdentity(ctx, path.Root("id"), path.Root("id"), req, resp)
}

// readCollectionInto populates id, db, name and change_stream_pre_and_post_images
// from the database. deletion_protection is a client-side flag preserved by the
// caller (mirrors the SDKv2 read).
func (r *dbCollectionResource) readCollectionInto(client *mongo.Client, id string, m *dbCollectionResourceModel) error {
	db, collectionName, err := resourceDatabaseCollectionParseId(id)
	if err != nil {
		return err
	}

	dbClient := client.Database(db)
	cursor, err := dbClient.ListCollections(context.Background(), bson.M{"name": collectionName})
	if err != nil {
		return fmt.Errorf("listing collections in database %q: %w", db, err)
	}
	defer func() { _ = cursor.Close(context.Background()) }()
	if !cursor.Next(context.Background()) {
		if err := cursor.Err(); err != nil {
			return fmt.Errorf("listing collections in database %q: %w", db, err)
		}
		return fmt.Errorf("collection %q in database %q: %w", collectionName, db, errNotFound)
	}

	var collectionSpec *mongo.CollectionSpecification
	if err := cursor.Decode(&collectionSpec); err != nil {
		return fmt.Errorf("decoding specification of collection %q in database %q: %w", collectionName, db, err)
	}

	changeStreamEnabled := false
	if doc, ok := collectionSpec.Options.Lookup("changeStreamPreAndPostImages").DocumentOK(); ok {
		if enabled, ok := doc.Lookup("enabled").BooleanOK(); ok {
			changeStreamEnabled = enabled
		}
	}

	m.ID = types.StringValue(id)
	m.Db = types.StringValue(db)
	m.Name = types.StringValue(collectionName)
	m.ChangeStreamPreAndPostImages = types.BoolValue(changeStreamEnabled)
	return nil
}

func resourceDatabaseCollectionParseId(id string) (string, string, error) {
	parts, err := ParseId(id, 2)
	if err != nil {
		return "", "", err
	}

	db := parts[0]
	collectionName := parts[1]
	return db, collectionName, nil
}

func setChangeStreamPreAndPostImages(dbClient *mongo.Database, collectionName string, enabled bool) error {
	result := dbClient.RunCommand(context.Background(), bson.D{
		{Key: "collMod", Value: collectionName},
		{Key: "changeStreamPreAndPostImages", Value: bson.D{
			{Key: "enabled", Value: enabled},
		}},
	})
	if result.Err() != nil {
		return fmt.Errorf("failed to set change stream pre and post images: %w", result.Err())
	}
	return nil
}
