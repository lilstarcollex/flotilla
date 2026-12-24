#!/bin/sh
set -eu
[ -f /.dockerenv ] && [ "$(ls /sys/class/net)" = lo ]
echo 'Offline checks'
go version
test -z "$(gofmt -l cmd lab/report)"
go vet ./...
CGO_ENABLED=1 go test -count=3 -race -v -timeout=60s ./cmd/...
go test -count=1 -cover -bench=. -benchmem ./cmd/...
go build -trimpath -ldflags="-s -w" -o /bin/flotilla ./cmd/flotilla
sha256sum /bin/flotilla
echo 'CHECKS PASS'
