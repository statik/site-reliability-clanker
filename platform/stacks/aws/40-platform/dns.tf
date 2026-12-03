# The host names of the packs (docs/PACKS.md C.3): one alias record *.<app_domain> in the
# public zone of the installation, for the internal load balancer of Envoy. Every name below
# app_domain, at any depth, then reaches the gateway, and the route of each pack chooses by
# its host name. The names are public and the addresses are private: they answer only inside
# the network, over plain HTTP. The record of the dashboard, app_domain itself, is the
# installer's and stays as it is.
#
# applier-40-platform may change this record and no other (00-bootstrap, agent-identities).
# Without dns_zone_id there is no record, and the environment holds one pack. A destroy of
# the layer, or an apply without dns_zone_id, deletes the record.

# The provider knows the hosted zone of the load balancers of each region; it calls no AWS
# API for it.
data "aws_lb_hosted_zone_id" "envoy" {
  load_balancer_type = "network"
}

resource "aws_route53_record" "apps" {
  count = var.dns_zone_id == "" ? 0 : 1

  zone_id = var.dns_zone_id
  name    = "*.${var.app_domain}"
  type    = "A"

  alias {
    name                   = module.load_balancer.address
    zone_id                = data.aws_lb_hosted_zone_id.envoy.id
    evaluate_target_health = false
  }
}
