output "version" {
  description = "Release of the application that the step install installed and checked on the host."
  value       = terraform_data.host_step["install"].output
}

output "url" {
  description = "URL that serves the application. Empty: the route of a host pack is not built yet."
  value       = ""
}
