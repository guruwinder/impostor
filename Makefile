.PHONY: build lint lint-fix test

build:
	go build -o impostor .

lint:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	go vet ./...

lint-fix:
	gofmt -w .

test:
	go test -race ./...
