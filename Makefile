.PHONY: bench test lint clean

bench: ## seed, verify against planted truth, sweep skew + stampede, write results/summary.md
	./scripts/run.sh

test:
	go test ./...

lint:
	golangci-lint run

clean:
	docker compose down -v
