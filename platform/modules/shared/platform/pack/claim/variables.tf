variable "namespace" {
  type        = string
  description = "Namespace of the claim: the namespace of the application."
}

variable "claim" {
  type        = string
  description = "Name of the shared claim of the pack. Give it from the claim resource, so that this step is destroyed before the claim."
}

variable "eks" {
  type = object({
    cluster = string
    region  = string
    server  = string
    ca_data = string
  })
  description = "The EKS cluster: its name, its region, its API server and its certificate authority as PEM in base64. Null: the step reads the kubeconfig in KUBE_CONFIG_PATH, as on the local target."
  default     = null
}
