BINARY := agy-acp-proxy
PKG := ./cmd/agy-acp-proxy
DIST_DIR := dist

.PHONY: build test test-race vet cross-build clean

build:
	go build -trimpath -o $(BINARY) $(PKG)

test:
	go test -count=1 ./...

test-race:
	go test -count=1 -race ./...

vet:
	go vet ./...

cross-build:
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -o $(DIST_DIR)/$(BINARY)-linux-amd64 $(PKG)
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -o $(DIST_DIR)/$(BINARY)-linux-arm64 $(PKG)
	CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build -trimpath -o $(DIST_DIR)/$(BINARY)-android-arm64 $(PKG)
	CGO_ENABLED=0 GOOS=android GOARCH=amd64 go build -trimpath -o $(DIST_DIR)/$(BINARY)-android-amd64 $(PKG)
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -trimpath -o $(DIST_DIR)/$(BINARY)-darwin-amd64 $(PKG)
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -o $(DIST_DIR)/$(BINARY)-darwin-arm64 $(PKG)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o $(DIST_DIR)/$(BINARY)-windows-amd64.exe $(PKG)

clean:
	rm -rf $(BINARY) $(BINARY).exe $(DIST_DIR)
