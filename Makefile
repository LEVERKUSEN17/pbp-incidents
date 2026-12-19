.PHONY: test python-test go-test go-vet build build-go clean

python-test:
	python3 -m unittest discover -s tests -v

go-test:
	go test ./...

go-vet:
	go vet ./...

test: python-test go-test go-vet

build: build-go

build-go:
	mkdir -p bin
	go build -o bin/pbpctl ./cmd/pbpctl

clean:
	rm -rf bin
