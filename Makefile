MODULES ?= movement world combat interact agent

.PHONY: tools sync test

# Protobuf plugins pinned to the versions agent-wow and the template use.
tools:
	GOBIN=$(CURDIR)/bin go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.10
	GOBIN=$(CURDIR)/bin go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1

# Copy shared code into each module and regenerate bindings and module.pb.
sync:
	scripts/sync.sh $(MODULES)

test:
	cd shared && go test ./...
	for m in $(MODULES); do (cd $$m && go vet ./... && go test ./...) || exit 1; done
