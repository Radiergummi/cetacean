FROM golang:1.27-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
COPY main.go /src/main.go
RUN CGO_ENABLED=0 go build -o /observer /src/main.go
FROM scratch
COPY --from=build /observer /observer
ENTRYPOINT ["/observer"]
