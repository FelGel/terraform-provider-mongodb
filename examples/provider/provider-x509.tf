provider "mongodb" {
  host               = "mongodb.example.com"
  port               = "27017"
  certificate        = file(pathexpand("~/.mongodb/ca.pem"))
  client_certificate = file(pathexpand("~/.mongodb/client.pem"))
  client_key         = file(pathexpand("~/.mongodb/client-key.pem"))
  auth_mechanism     = "MONGODB-X509"
  auth_database      = "$external"
}
