VERSION ?= 0.3.1
LDFLAGS = -s -w -X main.version=$(VERSION)

.PHONY: build desktop test vet dist dist-desktop clean

build:
	go build -ldflags "$(LDFLAGS)" -o tsdrop ./cmd/tsdrop

desktop:
	go build -ldflags "$(LDFLAGS)" -o tsdrop-desktop ./cmd/tsdrop-desktop

vet:
	go vet ./...

test:
	go test ./... -race

dist:
	mkdir -p dist
	GOOS=darwin  GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o dist/tsdrop-darwin-arm64 ./cmd/tsdrop
	GOOS=darwin  GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/tsdrop-darwin-amd64 ./cmd/tsdrop
	GOOS=linux   GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/tsdrop-linux-amd64 ./cmd/tsdrop
	GOOS=linux   GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o dist/tsdrop-linux-arm64 ./cmd/tsdrop
	GOOS=windows GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/tsdrop-windows-amd64.exe ./cmd/tsdrop

dist-desktop:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o dist/tsdrop-desktop-darwin-arm64 ./cmd/tsdrop-desktop
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/tsdrop-desktop-darwin-amd64 ./cmd/tsdrop-desktop
	bash scripts/package-macos-app.sh dist/tsdrop-desktop-darwin-arm64 dist/tsdrop-desktop-darwin-arm64.zip $(VERSION)
	bash scripts/package-macos-app.sh dist/tsdrop-desktop-darwin-amd64 dist/tsdrop-desktop-darwin-amd64.zip $(VERSION)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "$(LDFLAGS) -H=windowsgui" -o dist/tsdrop-desktop-windows-amd64.exe ./cmd/tsdrop-desktop

clean:
	rm -rf tsdrop tsdrop-desktop dist
