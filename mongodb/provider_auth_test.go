package mongodb

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestAccProvider_authMechanismSCRAM exercises the provider-level auth_mechanism
// end to end: it forces the provider's own connection to authenticate with an
// explicit SCRAM-SHA-256 mechanism (rather than letting the driver negotiate)
// and confirms it can still create a user. This is the mechanism plumbing that
// unlocks MONGODB-X509/AWS/OIDC, which CI cannot run against community mongo.
func TestAccProvider_authMechanismSCRAM(t *testing.T) {
	dbName := acctest.RandomWithPrefix("tf-acc-db")
	userName := acctest.RandomWithPrefix("tf-acc-user")
	resourceName := "mongodb_db_user.test"

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckMongoDBUserDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccProviderAuthMechanismSCRAM(dbName, userName, "acc-pass-1"),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckMongoDBUserExists(resourceName),
					resource.TestCheckResourceAttr(resourceName, "name", userName),
				),
			},
		},
	})
}

// testAccProviderAuthMechanismSCRAM sets auth_mechanism on the provider block;
// host/port/username/password resolve from the environment defaults the other
// acceptance tests rely on.
func testAccProviderAuthMechanismSCRAM(dbName, userName, password string) string {
	return fmt.Sprintf(`
provider "mongodb" {
  auth_mechanism = "SCRAM-SHA-256"
}

resource "mongodb_db_user" "test" {
  auth_database = %[1]q
  name          = %[2]q
  password      = %[3]q

  role {
    db   = %[1]q
    role = "readWrite"
  }
}
`, dbName, userName, password)
}

// TestAccProvider_appNameServerAPI runs user, role, collection and index
// management with app_name and a (non-strict) Stable API version declared.
func TestAccProvider_appNameServerAPI(t *testing.T) {
	dbName := acctest.RandomWithPrefix("tf-acc-db")
	userName := acctest.RandomWithPrefix("tf-acc-user")

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckMongoDBUserDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccProviderAppNameServerAPI(dbName, userName),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckMongoDBUserExists("mongodb_db_user.test"),
					resource.TestCheckResourceAttr("mongodb_db_role.test", "privilege.#", "1"),
					resource.TestCheckResourceAttrSet("mongodb_db_index.test", "id"),
				),
			},
		},
	})
}

func testAccProviderAppNameServerAPI(dbName, userName string) string {
	return fmt.Sprintf(`
provider "mongodb" {
  app_name           = "terraform-acc"
  server_api_version = "1"
}

resource "mongodb_db_role" "test" {
  database = %[1]q
  name     = "tf-acc-role"

  privilege {
    db         = %[1]q
    collection = "c"
    actions    = ["find"]
  }
}

resource "mongodb_db_user" "test" {
  auth_database = %[1]q
  name          = %[2]q
  password      = "acc-pass-1"

  role {
    db   = %[1]q
    role = mongodb_db_role.test.name
  }
}

resource "mongodb_db_collection" "test" {
  db                  = %[1]q
  name                = "c"
  deletion_protection = false
}

resource "mongodb_db_index" "test" {
  db         = %[1]q
  collection = mongodb_db_collection.test.name

  keys {
    field = "a"
    value = "1"
  }
}
`, dbName, userName)
}
