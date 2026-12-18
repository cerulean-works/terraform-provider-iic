terraform {
  required_providers {
    iic = {
      source  = "cerulean-works/iic"
      version = "~> 0.1"
    }
  }
}

variable "project_id" {
  description = "IIC project ID. Alternatively leave project_id unset and export IIC_PROJECT_ID."
  type        = string
}

# The API key is read from the AIC_API_KEY environment variable.
provider "iic" {
  project_id = var.project_id

  # Optional: only let this configuration create, change, delete or import
  # objects whose names start with one of these prefixes. Useful when the
  # project is shared with other people or with production.
  managed_name_prefixes = ["example-"]
}

# AI-Trust region instead of the default AI-Cloud region:
#
# provider "iic" {
#   endpoint = "https://api.ai-trust.iic.nchc.org.tw/vps/api/v1"
# }
