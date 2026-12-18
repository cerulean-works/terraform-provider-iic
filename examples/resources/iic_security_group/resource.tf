resource "iic_security_group" "web" {
  name        = "example-web"
  description = "HTTPS from anywhere, SSH from the office"
}

# A new group only allows DHCP and metadata egress, so add the rules you need.
resource "iic_security_group_rule" "https" {
  security_group_id = iic_security_group.web.id
  direction         = "ingress"
  protocol          = "tcp"
  port_min          = 443
  port_max          = 443
  remote_cidr       = "0.0.0.0/0"
}

resource "iic_security_group_rule" "egress" {
  security_group_id = iic_security_group.web.id
  direction         = "egress"
  protocol          = "any"
  remote_cidr       = "0.0.0.0/0"
}
