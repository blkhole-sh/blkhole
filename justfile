dev:
    cd web && bun dev &
    air

build:
    cd web && bun run build
    CGO_ENABLED=0 go build -ldflags='-s -w' -trimpath -o blkhole .

test:
    CGO_ENABLED=0 go test -count=1 ./...
    cd web && bun test ./src
