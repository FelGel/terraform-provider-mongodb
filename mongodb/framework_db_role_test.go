package mongodb

import (
	"context"
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestAccMongoDBRole_Basic(t *testing.T) {
	var roleName = acctest.RandomWithPrefix("tf-acc-role")
	var databaseName = acctest.RandomWithPrefix("tf-acc-db")
	resourceName := "mongodb_db_role.test"

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckMongoDBRoleDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccMongoDBRoleBasic(databaseName, roleName),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckMongoDBRoleExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, "database", databaseName),
					resource.TestCheckResourceAttr(resourceName, "name", roleName),
					resource.TestCheckResourceAttr(resourceName, "privilege.#", "1"),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccMongoDBRole_WithInheritedRoles(t *testing.T) {
	var roleName = acctest.RandomWithPrefix("tf-acc-role")
	var databaseName = acctest.RandomWithPrefix("tf-acc-db")
	resourceName := "mongodb_db_role.test"

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckMongoDBRoleDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccMongoDBRoleWithInheritedRoles(databaseName, roleName),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckMongoDBRoleExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, "database", databaseName),
					resource.TestCheckResourceAttr(resourceName, "name", roleName),
					resource.TestCheckResourceAttr(resourceName, "privilege.#", "1"),
					resource.TestCheckResourceAttr(resourceName, "inherited_role.#", "1"),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccMongoDBRole_MultiplePrivileges(t *testing.T) {
	var roleName = acctest.RandomWithPrefix("tf-acc-role")
	var databaseName = acctest.RandomWithPrefix("tf-acc-db")
	resourceName := "mongodb_db_role.test"

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckMongoDBRoleDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccMongoDBRoleMultiplePrivileges(databaseName, roleName),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckMongoDBRoleExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, "database", databaseName),
					resource.TestCheckResourceAttr(resourceName, "name", roleName),
					resource.TestCheckResourceAttr(resourceName, "privilege.#", "2"),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

// TestAccMongoDBRole_Update exercises the role update path (which drops and
// recreates the role): it changes the privilege set and verifies the new set.
func TestAccMongoDBRole_Update(t *testing.T) {
	roleName := acctest.RandomWithPrefix("tf-acc-role")
	dbName := acctest.RandomWithPrefix("tf-acc-db")
	resourceName := "mongodb_db_role.test"

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckMongoDBRoleDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccMongoDBRoleBasic(dbName, roleName),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckMongoDBRoleExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, "name", roleName),
					resource.TestCheckResourceAttr(resourceName, "privilege.#", "1"),
				),
			},
			{
				Config: testAccMongoDBRoleMultiplePrivileges(dbName, roleName),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckMongoDBRoleExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, "name", roleName),
					resource.TestCheckResourceAttr(resourceName, "privilege.#", "2"),
				),
			},
		},
	})
}

// TestAccMongoDBRole_authenticationRestrictions creates a role with a
// client_source authentication restriction and verifies it applies with a
// stable (no-diff) plan.
func TestAccMongoDBRole_authenticationRestrictions(t *testing.T) {
	roleName := acctest.RandomWithPrefix("tf-acc-role")
	dbName := acctest.RandomWithPrefix("tf-acc-db")
	resourceName := "mongodb_db_role.test"

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckMongoDBRoleDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccMongoDBRoleAuthRestrictions(dbName, roleName),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckMongoDBRoleExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, "authentication_restriction.#", "1"),
					resource.TestCheckResourceAttr(resourceName, "authentication_restriction.0.client_source.0", "127.0.0.1/32"),
				),
			},
		},
	})
}

func testAccCheckMongoDBRoleExists(resourceName string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[resourceName]
		if !ok {
			return fmt.Errorf("resource not found: %s", resourceName)
		}

		if rs.Primary.ID == "" {
			return fmt.Errorf("no ID is set")
		}

		config := testAccMongoConfig()
		client, err := MongoClientInit(context.Background(), config)
		if err != nil {
			return fmt.Errorf("error connecting to database: %s", err)
		}

		roleName, database, err := resourceDatabaseRoleParseId(rs.Primary.ID)
		if err != nil {
			return fmt.Errorf("error parsing ID: %s", err)
		}

		result, err := getRole(client, roleName, database)
		if err != nil {
			return fmt.Errorf("error getting role: %s", err)
		}

		if len(result.Roles) == 0 {
			return fmt.Errorf("role not found: %s", roleName)
		}

		return nil
	}
}

func testAccCheckMongoDBRoleDestroy(s *terraform.State) error {
	config := testAccMongoConfig()
	client, err := MongoClientInit(context.Background(), config)
	if err != nil {
		return fmt.Errorf("error connecting to database: %s", err)
	}

	for _, rs := range s.RootModule().Resources {
		if rs.Type != "mongodb_db_role" {
			continue
		}

		roleName, database, err := resourceDatabaseRoleParseId(rs.Primary.ID)
		if err != nil {
			return err
		}

		db := client.Database(database)
		result := db.RunCommand(context.Background(), bson.D{
			{Key: "rolesInfo", Value: roleName},
			{Key: "showPrivileges", Value: true},
		})

		if result.Err() != nil {
			// If there's an error getting the role, it might be deleted
			continue
		}

		var roleResult SingleResultGetRole
		if err := result.Decode(&roleResult); err != nil {
			return err
		}

		if len(roleResult.Roles) > 0 {
			return fmt.Errorf("role still exists: %s", roleName)
		}
	}

	return nil
}

func testAccMongoDBRoleBasic(dbName, roleName string) string {
	return fmt.Sprintf(`
resource "mongodb_db_role" "test" {
  database = "%s"
  name     = "%s"
  
  privilege {
    db         = "%s"
    collection = "test_collection"
    actions    = ["find", "insert", "update"]
  }
}
`, dbName, roleName, dbName)
}

func testAccMongoDBRoleAuthRestrictions(dbName, roleName string) string {
	return fmt.Sprintf(`
resource "mongodb_db_role" "test" {
  database = "%s"
  name     = "%s"

  privilege {
    db         = "%s"
    collection = "test_collection"
    actions    = ["find"]
  }

  authentication_restriction {
    client_source = ["127.0.0.1/32"]
  }
}
`, dbName, roleName, dbName)
}

func testAccMongoDBRoleWithInheritedRoles(dbName, roleName string) string {
	return fmt.Sprintf(`
resource "mongodb_db_role" "test" {
  database = "%s"
  name     = "%s"
  
  privilege {
    db         = "%s"
    collection = "test_collection"
    actions    = ["find", "insert"]
  }
  
  inherited_role {
    db   = "%s"
    role = "read"
  }
}
`, dbName, roleName, dbName, dbName)
}

func testAccMongoDBRoleMultiplePrivileges(dbName, roleName string) string {
	return fmt.Sprintf(`
resource "mongodb_db_role" "test" {
  database = "%s"
  name     = "%s"
  
  privilege {
    db         = "%s"
    collection = "collection1"
    actions    = ["find", "insert"]
  }
  
  privilege {
    db         = "%s"
    collection = "collection2"
    actions    = ["find", "remove", "update"]
  }
}
`, dbName, roleName, dbName, dbName)
}

// TestAccMongoDBRole_clusterPrivilege grants cluster-wide actions alongside a
// collection privilege, and checks that they read back and import cleanly.
func TestAccMongoDBRole_clusterPrivilege(t *testing.T) {
	roleName := acctest.RandomWithPrefix("tf-acc-role")
	databaseName := acctest.RandomWithPrefix("tf-acc-db")
	resourceName := "mongodb_db_role.test"

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckMongoDBRoleDestroy,
		Steps: []resource.TestStep{
			{
				Config:      testAccMongoDBRoleClusterPrivilege(databaseName, roleName, `cluster = false`),
				ExpectError: regexp.MustCompile(`cluster must be true or omitted`),
			},
			{
				Config:      testAccMongoDBRoleClusterPrivilege(databaseName, roleName, "cluster = true\n    db = \"admin\""),
				ExpectError: regexp.MustCompile(`cannot be specified when`),
			},
			{
				Config: testAccMongoDBRoleClusterPrivilege(databaseName, roleName, `cluster = true`),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckMongoDBRoleExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, "privilege.#", "2"),
					resource.TestCheckTypeSetElemNestedAttrs(resourceName, "privilege.*", map[string]string{
						"cluster":   "true",
						"actions.#": "2",
						"actions.0": "listDatabases",
						"actions.1": "serverStatus",
					}),
					resource.TestCheckTypeSetElemNestedAttrs(resourceName, "privilege.*", map[string]string{
						"db":         databaseName,
						"collection": "c",
					}),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func testAccMongoDBRoleClusterPrivilege(dbName, roleName, clusterArgs string) string {
	return fmt.Sprintf(`
resource "mongodb_db_role" "test" {
  database = "admin"
  name     = %[2]q

  privilege {
    %[3]s
    actions = ["listDatabases", "serverStatus"]
  }

  privilege {
    db         = %[1]q
    collection = "c"
    actions    = ["find"]
  }
}
`, dbName, roleName, clusterArgs)
}
