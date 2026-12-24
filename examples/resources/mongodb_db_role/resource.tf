resource "mongodb_db_role" "example_role" {
  name     = "role_name"
  database = "my_database"
  privilege {
    db         = "admin"
    collection = "*"
    actions    = ["collStats"]
  }
  privilege {
    db         = "my_database"
    collection = ""
    actions    = ["listCollections", "createCollection", "createIndex", "dropIndex", "insert", "remove", "renameCollectionSameDB", "update"]
  }
}

# Cluster-wide actions use the cluster resource; such roles live in "admin".
resource "mongodb_db_role" "monitoring" {
  database = "admin"
  name     = "monitoring"

  privilege {
    cluster = true
    actions = ["serverStatus", "listDatabases"]
  }
}
