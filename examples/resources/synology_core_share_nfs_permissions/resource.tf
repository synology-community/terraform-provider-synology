# DSM applies the first rule a client matches, so list specific clients
# before the networks that contain them.
resource "synology_core_share_nfs_permissions" "media" {
  share = "media"

  rules = [
    {
      client      = "192.0.2.10"
      privilege   = "ro"
      root_squash = "guest"
      async       = false
    },
    {
      client      = "192.0.2.0/24"
      root_squash = "all_admin"
    },
  ]
}
