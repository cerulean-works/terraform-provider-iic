# A platform-provided image.
data "iic_image" "ubuntu" {
  repository = "Ubuntu"
  tag        = "24.04"
}

# An image from one of the project's own repositories.
data "iic_image" "custom" {
  repository = "example-images"
  tag        = "v1"
}
