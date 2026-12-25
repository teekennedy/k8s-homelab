# Network and firewall rules for the 3D printers firewall zone. Traffic from
# other zones into a custom zone is blocked by default, so these allows are the
# only way in; the printers' own outbound traffic (Bambu cloud, firmware) keeps
# the custom-zone default of allowed to External.
resource "unifi_firewall_zone" "printers_3d" {
  name = "3D Printers"
  network_ids = [
    unifi_network.vlans["3d_printers"].id,
  ]
}

# Bambuddy and Home Assistant connect to the printer by IP (MQTT 8883, FTPS 990,
# camera 322), so it needs an address that doesn't move. The gateway is .225.
resource "unifi_client" "replicator" {
  mac        = "ae:b9:58:85:7d:59"
  name       = "Replicator"
  note       = "Bambu Lab X1C (ethernet)"
  network_id = unifi_network.vlans["3d_printers"].id
  fixed_ip   = "10.69.100.226"

  allow_existing         = true
  skip_forget_on_destroy = true
}

# Home Assistant still lives on the Default network, so it is matched by
# address instead of opening the printers to that whole network.
# TODO remove after Home Assistant is migrated to its VLAN
resource "unifi_firewall_group" "home_assistant_default" {
  name    = "Home Assistant (Default)"
  type    = "address-group"
  members = ["10.69.0.175"]
}

resource "unifi_firewall_policy" "allow_3d_printers_internal" {
  name        = "Allow 3D Printers (Internal)"
  description = "Allow trusted and Home Assistant networks to reach the 3D printers"
  action      = "ALLOW"
  protocol    = "all"
  ip_version  = "BOTH"

  create_allow_respond = true

  source = {
    zone_id         = data.unifi_firewall_zone.internal.id
    matching_target = "NETWORK"
    network_ids = [
      unifi_network.vlans["trusted"].id,
      unifi_network.vlans["home_assistant"].id,
    ]
  }

  destination = {
    zone_id         = unifi_firewall_zone.printers_3d.id
    matching_target = "ANY"
  }
}

resource "unifi_firewall_policy" "allow_3d_printers_home_assistant_default" {
  name        = "Allow 3D Printers (Home Assistant on Default)"
  description = "Allow the Home Assistant host on the Default network to reach the 3D printers"
  action      = "ALLOW"
  protocol    = "all"
  ip_version  = "IPV4"

  create_allow_respond = true

  source = {
    zone_id         = data.unifi_firewall_zone.internal.id
    matching_target = "IP"
    ip_group_id     = unifi_firewall_group.home_assistant_default.id
  }

  destination = {
    zone_id         = unifi_firewall_zone.printers_3d.id
    matching_target = "ANY"
  }
}

# Pod egress is SNATed to the node address, so the k8s network covers Bambuddy.
resource "unifi_firewall_policy" "allow_3d_printers_k8s" {
  name        = "Allow 3D Printers (k8s)"
  description = "Allow k8s nodes to reach the 3D printers"
  action      = "ALLOW"
  protocol    = "all"
  ip_version  = "IPV4"

  create_allow_respond = true

  source = {
    zone_id         = data.unifi_firewall_zone.dmz.id
    matching_target = "NETWORK"
    network_ids     = [unifi_network.vlans["k8s"].id]
  }

  destination = {
    zone_id         = unifi_firewall_zone.printers_3d.id
    matching_target = "ANY"
  }
}
