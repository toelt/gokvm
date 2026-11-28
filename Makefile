BINARY := bin/gokvm

.PHONY: build test vet clean

build:
	go build -o $(BINARY) ./cmd/gokvm

test:
	go test -v ./...

vet:
	go vet ./...

clean:
	rm -rf bin/
