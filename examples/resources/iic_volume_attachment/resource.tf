resource "iic_volume_attachment" "data" {
  server_id = iic_server.web.id
  volume_id = iic_volume.data.id
}

# Inside the guest, refer to the disk by its stable ID rather than the
# reported device path:
#   /dev/disk/by-id/virtio-<first 20 characters of the volume ID>
output "data_disk" {
  value = "/dev/disk/by-id/virtio-${substr(iic_volume.data.id, 0, 20)}"
}
