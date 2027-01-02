# Terraform Provider for MongoDB

[![Terraform Registry](https://img.shields.io/badge/terraform-registry-blueviolet)](https://registry.terraform.io/providers/FelGel/mongodb/latest)
[![Release](https://img.shields.io/github/v/release/FelGel/terraform-provider-mongodb)](https://github.com/FelGel/terraform-provider-mongodb/releases)
[![Tests](https://github.com/FelGel/terraform-provider-mongodb/actions/workflows/test.yml/badge.svg)](https://github.com/FelGel/terraform-provider-mongodb/actions/workflows/test.yml)

Manage [MongoDB](https://www.mongodb.com/) users, roles, collections and indexes with Terraform. Connects directly to the database, so it works with self-hosted MongoDB and Amazon DocumentDB. Supports TLS, X.509 and OIDC authentication.

[Documentation](https://registry.terraform.io/providers/FelGel/mongodb/latest/docs) | [Releases](https://github.com/FelGel/terraform-provider-mongodb/releases) | [Issues](https://github.com/FelGel/terraform-provider-mongodb/issues)

## Usage

```terraform
terraform {
  required_providers {
    mongodb = {
      source  = "FelGel/mongodb"
      version = "~> 3.0"
    }
  }
}

provider "mongodb" {
  host          = "127.0.0.1"
  port          = "27017"
  username      = "root"
  password      = var.mongodb_password
  auth_database = "admin"
}

variable "mongodb_password" {
  type      = string
  sensitive = true
}

variable "app_password" {
  type      = string
  sensitive = true
}

resource "mongodb_db_collection" "orders" {
  db   = "shop"
  name = "orders"
}

resource "mongodb_db_user" "app" {
  auth_database = "shop"
  name          = "app"
  password      = var.app_password

  role {
    role = "readWrite"
    db   = "shop"
  }
}
```

## Authentication

| Method | Documentation |
|---|---|
| Username and password | Arguments above, or `MONGO_HOST`, `MONGO_PORT`, `MONGO_USR` and `MONGO_PWD` |
| TLS with a CA certificate | [Example](docs/index.md#tls-with-a-ca-certificate) |
| X.509 client certificate | [Example](docs/index.md#x509-client-certificate-authentication) |
| OIDC | [Example](docs/index.md#connecting-with-mongodb-oidc) |

There is also a complete [Amazon DocumentDB example](examples/documentDB/).

## Resources and data sources

**Resources:** [`mongodb_db_collection`](docs/resources/db_collection.md), [`mongodb_db_index`](docs/resources/db_index.md), [`mongodb_db_role`](docs/resources/db_role.md), [`mongodb_db_user`](docs/resources/db_user.md)

## Requirements

- [Terraform](https://developer.hashicorp.com/terraform/install) 1.0 or later
- MongoDB. Acceptance tests run against 7.0 and 8.0

## Development

You need [Go](https://go.dev/doc/install), at the version in `go.mod`.

```sh
make build     # build the provider
make generate  # regenerate docs/
```

See [TESTING.md](TESTING.md) for how to run the acceptance tests against MongoDB in Docker.

## Credits

Originally created by [Kaginari](https://github.com/Kaginari) as [Kaginari/terraform-provider-mongodb](https://github.com/Kaginari/terraform-provider-mongodb). Thank you to everyone who has contributed.

## License

[MIT](LICENSE)
