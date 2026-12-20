.PHONY: build install check test test-live vet clean

PREFIX ?= $(HOME)/.local

build:
	go build -o bin/rex-daytona ./cmd/rex-daytona

# The ssh entries that `rbox` writes name the installed binary, so keep this path stable.
# `rbox` is a symlink to it, never written over a file that is not ours.
install: build
	install -d $(PREFIX)/bin
	install -m 0755 bin/rex-daytona $(PREFIX)/bin/rex-daytona
	@link=$(PREFIX)/bin/rbox; \
	if [ -L "$$link" ] && [ "$$(readlink "$$link")" = rex-daytona ]; then :; \
	elif [ -e "$$link" ] || [ -L "$$link" ]; then echo "Left $$link alone because another program owns it" >&2; \
	else ln -s rex-daytona "$$link" && echo "Linked $$link -> rex-daytona"; fi
	$(PREFIX)/bin/rex-daytona version

vet:
	go vet ./...

test:
	go test -race -count=1 ./...

check:
	@test -z "$$(gofmt -l .)" || (echo "unformatted files:" && gofmt -l . && exit 1)
	go mod tidy -diff
	go vet ./...
	go test -race -count=1 ./...
	go test -tags=live -c -o /dev/null ./internal/app
	luac -p lua/rex_daytona.lua

# The test runs rex with a temporary HOME, so the key must come from the environment.
test-live:
	@test -n "$$DAYTONA_API_KEY" || { echo "test-live: export DAYTONA_API_KEY first" >&2; exit 1; }
	go test -v -count=1 -tags=live -timeout 15m ./internal/app -run TestLiveEndToEnd

clean:
	rm -rf bin/
