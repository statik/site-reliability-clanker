output "release" {
  value       = terraform_data.release.input
  description = "What the destroy-time step releases: the namespace and the claim, and the EKS cluster or null."
}
