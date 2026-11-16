# Common tasks. Everything here is plain `go`; the Makefile only saves typing.
.PHONY: build test race vet lint demo check clean

build:
	go build -o recoverylab ./cmd/recoverylab

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

lint:
	go run honnef.co/go/tools/cmd/staticcheck@latest ./...

demo:
	go run ./cmd/recoverylab demo

# What CI runs on Linux, minus the action and install jobs.
check: vet test race demo

clean:
	rm -rf recoverylab recoverylab.exe dist .recoverylab
