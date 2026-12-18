resource "iic_security_group_rule" "ssh" {
  security_group_id = iic_security_group.web.id
  direction         = "ingress"
  protocol          = "tcp"
  port_min          = 22
  port_max          = 22
  remote_cidr       = "203.0.113.0/24"
}

resource "iic_security_group_rule" "ping" {
  security_group_id = iic_security_group.web.id
  direction         = "ingress"
  protocol          = "icmp"
  remote_cidr       = "10.0.0.0/8"
}
