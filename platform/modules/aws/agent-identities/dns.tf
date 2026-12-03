# The record of the applications of the packs (docs/PACKS.md C.3): 40-platform makes one alias
# record *.<app_domain> in the public zone of the installation, for the load balancer of
# Envoy. applier-40-platform may change that record and no other; the planner reads the zone.
#
# The account is shared, and the zone holds the names of the dashboard and of the IdP, so the
# name is in the boundary too: the boundary is also on the roles of the hosts, whose inline
# policies 40-platform writes. Route 53 has no tag condition, so the rights name the zone and
# the record. AWS tests the name of a record in its normalized form: in lowercase, with no
# trailing dot, and with each character other than a-z, 0-9, -, _ and . as a three-digit
# octal escape, so * is \052 (Route 53 Developer Guide, "Using IAM policy conditions for
# fine-grained access control").
#
# Without dns_zone_id no role gets a right in Route 53.

locals {
  dns_zone_arn = "arn:${local.partition}:route53:::hostedzone/${var.dns_zone_id}"
  dns_changes  = "arn:${local.partition}:route53:::change/*"
  apps_record  = "\\052.${var.app_domain}"

  # One item when the installation has a zone for the packs: the dynamic statements of the
  # record iterate over it.
  apps_record_rights = var.dns_zone_id == "" ? [] : ["record"]

  # The two conditions of each change of the record: every name in the request is the
  # record, and the request has names.
  apps_record_conditions = [
    {
      test     = "ForAllValues:StringEquals"
      variable = "route53:ChangeResourceRecordSetsNormalizedRecordNames"
      values   = [local.apps_record]
    },
    {
      test     = "Null"
      variable = "route53:ChangeResourceRecordSetsNormalizedRecordNames"
      values   = ["false"]
    },
  ]
}
