data "iic_network" "default" {
  name = "default"
}

output "subnet" {
  value = data.iic_network.default.cidr
}
