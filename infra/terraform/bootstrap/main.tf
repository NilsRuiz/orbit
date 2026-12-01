# One-time bootstrap: remote state bucket, APIs, the budget alert and the CI identity. Uses
# local state on purpose (chicken-and-egg). Keep the generated terraform.tfstate out of Git.

terraform {
  required_version = ">= 1.6"
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 8.12"
    }
  }
}

variable "project_id" {
  type        = string
  description = "GCP project ID."
}

variable "region" {
  description = "Region of the state bucket."
  type        = string
  default     = "europe-west1"
}

variable "billing_account" {
  description = "Billing account ID of the project (XXXXXX-XXXXXX-XXXXXX), for the budget alert. Needs the Billing Account Costs Manager role on it."
  type        = string
}

variable "budget_amount" {
  description = "Monthly budget, in budget_currency. Alerts at 50, 90 and 100%, and at 100% forecast (ADR-0005)."
  type        = number
  default     = 10
}

variable "budget_currency" {
  description = "Currency of the budget: must be the billing account's currency."
  type        = string
  default     = "EUR"
}

variable "github_repository" {
  description = "owner/repo whose GitHub Actions may plan with the CI identity, e.g. jdoe/orbit."
  type        = string
}

provider "google" {
  project = var.project_id
  region  = var.region
  # The Budgets API refuses end-user credentials without a quota project: bill API calls to
  # this project.
  user_project_override = true
  billing_project       = var.project_id
}

locals {
  apis = [
    "compute.googleapis.com",
    "container.googleapis.com",
    "iam.googleapis.com",
    "iamcredentials.googleapis.com",
    "sts.googleapis.com",
    "cloudresourcemanager.googleapis.com",
    "logging.googleapis.com",
    "monitoring.googleapis.com",
    "secretmanager.googleapis.com",  # edge nodes' NATS credentials (ADR-0010)
    "billingbudgets.googleapis.com", # the budget alert below
  ]
}

resource "google_project_service" "apis" {
  for_each           = toset(local.apis)
  service            = each.value
  disable_on_destroy = false
}

resource "google_storage_bucket" "tfstate" {
  name                        = "${var.project_id}-orbit-tfstate"
  location                    = var.region
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"
  force_destroy               = false

  versioning {
    enabled = true
  }

  lifecycle_rule {
    condition {
      num_newer_versions = 10
    }
    action {
      type = "Delete"
    }
  }
}

# Read at apply, once the APIs are enabled: on a new project, Cloud Resource Manager is
# disabled until this configuration enables it, and reading it at plan fails.
data "google_project" "this" {
  project_id = var.project_id

  depends_on = [google_project_service.apis]
}

# Spend is the risk of a personal cloud project (ADR-0005): alert before and after the
# budget is reached. Email goes to the billing account's admins and users.
resource "google_billing_budget" "orbit" {
  billing_account = var.billing_account
  display_name    = "orbit ${var.project_id}"

  budget_filter {
    projects = ["projects/${data.google_project.this.number}"]
    # Alert on the gross cost: net of credits (free trial, GKE free tier), spend stays
    # near zero and no alert would fire until the credits run out.
    credit_types_treatment = "EXCLUDE_ALL_CREDITS"
  }

  amount {
    specified_amount {
      currency_code = var.budget_currency
      units         = tostring(var.budget_amount)
    }
  }

  threshold_rules {
    threshold_percent = 0.5
  }
  threshold_rules {
    threshold_percent = 0.9
  }
  threshold_rules {
    threshold_percent = 1.0
  }
  # Warn before the money is spent, from the month's trend.
  threshold_rules {
    threshold_percent = 1.0
    spend_basis       = "FORECASTED_SPEND"
  }

  depends_on = [google_project_service.apis]
}

# The CI identity (Workload Identity Federation, no JSON key) lives here, not in envs/dev:
# envs/dev is torn down after each session, and GCP keeps a deleted pool's ID reserved for
# 30 days, so recreating it failed with 409. Here it lasts, like the repository variables
# that point to it.
module "github_oidc" {
  source = "../modules/github-oidc"

  project_id        = var.project_id
  github_repository = var.github_repository
  state_bucket      = google_storage_bucket.tfstate.name
  # Not "github-actions": that ID, used by envs/dev before, may still be reserved.
  pool_id = "github-ci"

  depends_on = [google_project_service.apis]
}

output "github_wif_provider" {
  description = "Workload Identity provider: the GCP_WIF_PROVIDER repository variable."
  value       = module.github_oidc.workload_identity_provider
}

output "github_ci_service_account" {
  description = "CI service account: the GCP_CI_SA repository variable."
  value       = module.github_oidc.service_account_email
}

output "state_bucket" {
  description = "Terraform state bucket: the -backend-config of envs/dev and the GCP_STATE_BUCKET repository variable."
  value       = google_storage_bucket.tfstate.name
}
