resource "iic_floating_ip_association" "web" {
  floating_ip_id = iic_floating_ip.web.id
  server_id      = iic_server.web.id
}

output "public_ip" {
  value = iic_floating_ip_association.web.address
}
