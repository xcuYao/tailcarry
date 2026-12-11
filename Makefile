VERSION ?= 0.9.0
LDFLAGS = -s -w -X main.version=$(VERSION)

.PHONY: build desktop test vet dist dist-desktop clean

build:
	go build -ldflags "$(LDFLAGS)" -o tailcarry ./cmd/tailcarry

desktop:
	go build -ldflags "$(LDFLAGS)" -o tailcarry-desktop ./cmd/tailcarry-desktop

vet:
	go vet ./...

test:
	go test ./... -race

dist:
	mkdir -p dist
	GOOS=darwin  GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o dist/tailcarry-darwin-arm64 ./cmd/tailcarry
	GOOS=darwin  GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/tailcarry-darwin-amd64 ./cmd/tailcarry
	GOOS=linux   GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/tailcarry-linux-amd64 ./cmd/tailcarry
	GOOS=linux   GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o dist/tailcarry-linux-arm64 ./cmd/tailcarry
	GOOS=windows GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/tailcarry-windows-amd64.exe ./cmd/tailcarry

dist-desktop:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o dist/tailcarry-desktop-darwin-arm64 ./cmd/tailcarry-desktop
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/tailcarry-desktop-darwin-amd64 ./cmd/tailcarry-desktop
	bash scripts/package-macos-app.sh dist/tailcarry-desktop-darwin-arm64 dist/tailcarry-desktop-darwin-arm64.zip $(VERSION)
	bash scripts/package-macos-app.sh dist/tailcarry-desktop-darwin-amd64 dist/tailcarry-desktop-darwin-amd64.zip $(VERSION)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "$(LDFLAGS) -H=windowsgui" -o dist/tailcarry-desktop-windows-amd64.exe ./cmd/tailcarry-desktop

clean:
	rm -rf tailcarry tailcarry-desktop tsdrop tsdrop-desktop dist
