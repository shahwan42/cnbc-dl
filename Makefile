VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
LDFLAGS := -s -w -X 'main.version=$(VERSION)' -X 'main.commit=$(COMMIT)'

.PHONY: build install test vet snapshot release clean

build:
	go build -ldflags="$(LDFLAGS)" -o cnbc-dl .

install:
	go install -ldflags="$(LDFLAGS)" .

test:
	go test ./...

vet:
	go vet ./...

snapshot:
	goreleaser build --snapshot --clean

release:
	goreleaser release --clean

clean:
	rm -rf cnbc-dl dist/
