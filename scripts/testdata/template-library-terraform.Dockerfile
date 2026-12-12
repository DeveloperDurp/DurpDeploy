# Reuse the Terraform version and Python runtime used by existing E2E fixtures.
ARG TERRAFORM_IMAGE=harbor.durp.info/dockerhub/hashicorp/terraform:1.13.5
ARG PYTHON_IMAGE=harbor.durp.info/dockerhub/library/python:3.12-slim
FROM ${TERRAFORM_IMAGE} AS terraform
FROM ${PYTHON_IMAGE}
COPY --from=terraform /bin/terraform /usr/local/bin/terraform
COPY approve/main.tf approve/.terraform.lock.hcl /opt/library-terraform/approve/
COPY reject/main.tf reject/.terraform.lock.hcl /opt/library-terraform/reject/
COPY stale/main.tf stale/.terraform.lock.hcl /opt/library-terraform/stale/
COPY existing-context/main.tf existing-context/.terraform.lock.hcl /opt/library-terraform/existing-context/
USER 65534:65534
