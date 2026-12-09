terraform {
  required_version = ">= 1.11"
}

# The step that ends the pods that still mount the shared claim of a pack before OpenTofu
# destroys the claim (#191). An application can start pods of its own that mount the claim,
# such as the servers of the JupyterHub users or the content jobs of Posit Connect. They are
# in no Helm release, so the destroy of 50-app leaves them, and while one runs, the claim
# stays Terminating and its destroy waits until the provider gives up.
#
# The input names the claim, so OpenTofu destroys this resource before the claim. Its
# destroy runs `clanker claim release`, which deletes each pod that mounts the claim, with
# its Job, Deployment or other controller, and waits until none does. The runner and the
# installer give their own path in CLANKER_PROGRAM, and the AWS keys of the job in the
# environment. A destroy-time step reads only what the apply stored, so the path of the
# program comes from the environment of the destroy.
resource "terraform_data" "release" {
  input = {
    namespace = var.namespace
    claim     = var.claim
    eks       = var.eks
  }

  provisioner "local-exec" {
    when    = destroy
    command = <<-EOT
      set -eu
      program="$${CLANKER_PROGRAM:-clanker}"
      if [ -n "$EKS_CLUSTER" ]; then
        exec "$program" claim release --namespace "$NAMESPACE" --claim "$CLAIM" \
          --eks-cluster "$EKS_CLUSTER" --region "$EKS_REGION" --server "$EKS_SERVER" \
          --ca-data "$EKS_CA_DATA"
      fi
      exec "$program" claim release --namespace "$NAMESPACE" --claim "$CLAIM"
    EOT

    environment = {
      NAMESPACE   = self.input.namespace
      CLAIM       = self.input.claim
      EKS_CLUSTER = try(self.input.eks.cluster, "")
      EKS_REGION  = try(self.input.eks.region, "")
      EKS_SERVER  = try(self.input.eks.server, "")
      EKS_CA_DATA = try(self.input.eks.ca_data, "")
    }
  }
}
