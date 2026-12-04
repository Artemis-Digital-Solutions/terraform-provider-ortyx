# Build, test and install the Ortyx Terraform provider locally.
VERSION ?= 0.1.0
OS_ARCH := $(shell go env GOOS)_$(shell go env GOARCH)
PLUGIN_DIR := $(HOME)/.terraform.d/plugins/registry.ortyx.cloud/artemis-digital-solutions/ortyx/$(VERSION)/$(OS_ARCH)

.PHONY: build test testacc install-local fmt vet

build:
	go build -ldflags "-X main.version=$(VERSION)" -o terraform-provider-ortyx

fmt:
	gofmt -w .

vet:
	go vet ./...

# Unit tests (client, JSON comparison, the flow spec builder).
test:
	go test ./internal/client/ ./internal/jsonnorm/ ./internal/datasources/

# Plans and applies against an in-memory fake Ortyx; never a real one. Needs terraform on PATH, or
# TF_ACC_TERRAFORM_PATH=/path/to/terraform. Credential tests need Terraform 1.11+ (write-only attributes).
testacc:
	TF_ACC=1 go test -count=1 ./...

# Makes `terraform init` find this build as registry.ortyx.cloud/artemis-digital-solutions/ortyx $(VERSION).
install-local: build
	mkdir -p $(PLUGIN_DIR)
	cp terraform-provider-ortyx $(PLUGIN_DIR)/terraform-provider-ortyx_v$(VERSION)
