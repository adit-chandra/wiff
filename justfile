set shell := ["bash", "-euo", "pipefail", "-c"]

bin_dir := env("WIFF_BIN_DIR", home_directory() / ".local/bin")

# List recipes
default:
    @just --list --unsorted

# Bundle Pierre and the syntax grammars for an offline review
renderer:
    go generate ./...

# Build ./wiff in the repo
build: renderer
    go build -trimpath -o wiff .

# Install wiff into $WIFF_BIN_DIR (default ~/.local/bin) and check the providers
install: renderer
    mkdir -p "{{ bin_dir }}"
    go build -trimpath -o "{{ bin_dir }}/wiff" .
    "{{ bin_dir }}/wiff" --doctor

# Remove the installed binary
uninstall:
    rm -f "{{ bin_dir }}/wiff"

# Check provider clients and sign-in modes
doctor: build
    ./wiff --doctor

# Build and run wiff with arguments, e.g. `just run -i main...HEAD`
run *args: build
    ./wiff {{ args }}

# Run unit tests with the race detector
test *args: renderer
    go test -race ./... {{ args }}

# Run go vet
vet:
    go vet ./...

# Format Go sources
fmt:
    gofmt -w .

# Fail if any Go source needs formatting
fmt-check:
    @files="$(gofmt -l .)"; if [ -n "$files" ]; then echo "needs gofmt:"; echo "$files"; exit 1; fi

# Formatting, vet and tests
check: fmt-check vet test

# Run the Docker sandbox tests with a local image
test-docker image="alpine:3.21":
    WIFF_TEST_IMAGE={{ image }} go test -count=1 -run 'TestSandbox|TestBehavior'

# Run the live evaluation (consumes provider usage)
eval provider="claude":
    WIFF_EVAL_PROVIDER={{ provider }} go test -count=1 -v -run TestLiveReview

# Remove build output
clean:
    rm -f wiff renderer/bundle.mjs
