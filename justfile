dev:
    air

css:
    bunx --bun -p @unocss/cli -p unocss unocss "internal/views/templates/**/*.html" -o internal/views/static/app.css --minify

build:
    CGO_ENABLED=0 go build -ldflags='-s -w' -trimpath -o blkhole .

test:
    CGO_ENABLED=0 go test -count=1 ./...

agent-sync:
    go generate ./agent/...
