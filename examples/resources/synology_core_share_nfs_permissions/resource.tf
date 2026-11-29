# Omitted rule fields take the defaults of DSM's "new rule" dialog
# (read/write, no root squash, asynchronous, AUTH_SYS).
resource "synology_core_share_nfs_permissions" "media" {
  share = "media"

  rules = [
    {
      client      = "192.0.2.10"
      root_squash = "admin"
    },
    {
      client      = "192.0.2.0/24"
      privilege   = "ro"
      root_squash = "all_guest"
      async       = false
    },
  ]
}
