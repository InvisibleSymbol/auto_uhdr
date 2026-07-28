# arw2uhdr build
BIN     := bin/arw2uhdr
GO      ?= go
export CGO_ENABLED=1

.PHONY: all build tools test vet fmt lint check clean deps nocgo

all: build

build:
	@mkdir -p bin
	$(GO) build -o $(BIN) ./cmd/arw2uhdr
	@echo built $(BIN)

# Debug/dev commands under tools/.
tools:
	@mkdir -p bin
	$(GO) build -o bin/ ./tools/...
	@echo built tools into bin/

test:
	$(GO) test ./...

fmt:
	gofmt -w .

vet:
	$(GO) vet ./...
	@gofmt -l . | (! grep .) || (echo "gofmt needed on the files above" && false)

# The linter set configured in .golangci.yml (needs golangci-lint v2).
lint:
	@command -v golangci-lint >/dev/null 2>&1 || \
		(echo "golangci-lint not found: https://github.com/golangci/golangci-lint/releases" && false)
	golangci-lint run ./...

# LibRaw is genuinely required to decode a raw, but only internal/raw needs it: it hides
# behind //go:build cgo with a stub that reports raw.ErrNoCGO, so the ten pure-Go packages
# (imaging, color, icc, gainmap, hdrbuild, sonylens, ultrahdr, register, basefix, xmath)
# stay usable from a pure-Go program and cross-compile without a C toolchain. Ten, not the
# eleven this comment used to claim: internal/opts imports internal/raw to mirror its
# option set, so it reaches the stub rather than avoiding it, as do cli and specmeasure.
#
# Nothing else stops one stray import from quietly poisoning them all again, which is how
# this got broken the first time -- hence the cross-compile, which is what actually fails
# when a cgo dependency creeps back in.
#
# The test run is here and not in `test` because internal/raw/decode_nocgo_test.go carries
# //go:build !cgo, so the ordinary `go test ./...` never compiles it: the file that pins the
# ErrNoCGO sentinel, its message and the pure-Go surface had no execution path at all. It is
# cheap to add -- 16s for the whole tree, because without a decoder every real-data
# measurement skips -- and it is the only thing that runs the stub's own tests.
nocgo:
	CGO_ENABLED=0 $(GO) build ./...
	CGO_ENABLED=0 $(GO) vet ./...
	CGO_ENABLED=0 $(GO) test ./... -count=1
	CGO_ENABLED=0 GOOS=windows GOARCH=arm64 $(GO) build ./...
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO) build ./...
	@echo "pure-Go build, tests and cross-compiles ok"

# Everything CI enforces.
check: vet lint nocgo test

deps:
	@echo "Debian/Ubuntu: sudo apt install libraw-dev pkg-config"
	@echo "macOS:         brew install libraw pkg-config"

clean:
	rm -rf bin
