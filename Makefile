.PHONY: build test test-race vet validate-examples doctor clean

build:
	go build -o bin/faultline ./cmd/faultline

vet:
	go vet ./...

test:
	go test -count=1 ./...

test-race:
	go test -race -count=1 ./...

validate-examples:
	go run ./cmd/faultline validate configs/examples/basic-checkout.yaml
	go run ./cmd/faultline validate configs/examples/payment-response-dropped.yaml
	go run ./cmd/faultline validate configs/examples/crash-after-payment.yaml
	go run ./cmd/faultline validate configs/examples/duplicate-checkout.yaml
	go run ./cmd/faultline validate configs/examples/concurrent-last-item.yaml
	go run ./cmd/faultline validate configs/examples/commit-ack-dropped.yaml
	go run ./cmd/faultline validate configs/examples/before-commit-dropped.yaml
	go run ./cmd/faultline validate configs/examples/deploy-sigterm-graceful.yaml
	go run ./cmd/faultline validate configs/examples/deploy-sigterm-buggy.yaml
	go run ./cmd/faultline validate configs/examples/deploy-sigkill.yaml

doctor:
	go run ./cmd/faultline doctor

clean:
	rm -rf bin/ coverage.txt coverage.html
