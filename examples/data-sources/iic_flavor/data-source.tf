data "iic_flavor" "medium" {
  name = "Basic.medium"
}

output "medium_vcpus" {
  value = data.iic_flavor.medium.vcpus
}
