resource "iic_volume" "data" {
  name        = "example-data"
  description = "Database files"
  size        = 100 # GB; growing it later extends the volume in place

  # Deleting or replacing a volume destroys its data.
  lifecycle {
    prevent_destroy = true
  }
}
