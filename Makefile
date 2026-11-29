VERSION ?= dev

.PHONY: build test fmt lint update-golden release clean

build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o cloud-init ./cmd/cloud-init

test:
	go vet ./...
	go test -race ./...

fmt:
	gofmt -w .

# regenerate golden files and docs/supported-keys.md after intended changes
update-golden:
	go test ./internal/stages ./internal/modules -update

release:
	scripts/release.sh $(VERSION)

clean:
	rm -rf cloud-init dist-out
