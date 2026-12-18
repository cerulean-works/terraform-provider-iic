# Keypairs are uploaded in the IIC portal; look one up by name.
data "iic_keypair" "admin" {
  name = "admin"
}
