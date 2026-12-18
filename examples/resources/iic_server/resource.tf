data "iic_flavor" "small" {
  name = "Basic.small"
}

data "iic_image" "ubuntu" {
  repository = "Ubuntu"
  tag        = "24.04"
}

data "iic_network" "default" {
  name = "default"
}

data "iic_keypair" "admin" {
  name = "admin"
}

resource "iic_security_group" "web" {
  name = "example-web"
}

resource "iic_server" "web" {
  name               = "example-web-1"
  description        = "Web server"
  flavor_id          = data.iic_flavor.small.id
  image_id           = data.iic_image.ubuntu.id
  keypair_id         = data.iic_keypair.admin.id
  network_id         = data.iic_network.default.id
  security_group_ids = [iic_security_group.web.id]

  boot_script = <<-EOT
    #cloud-config
    package_update: true
    packages: [nginx]
  EOT

  timeouts {
    create = "30m"
  }
}

output "private_ip" {
  value = iic_server.web.private_ip
}
