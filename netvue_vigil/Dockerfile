FROM golang:1.26.12-bookworm@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0 AS build
ENV CGO_ENABLED=0
WORKDIR /src
# Build as a command in the pinned upstream module to use its LAN and RTSP
# implementation without shipping the cloud client, admin API or web server.
RUN go mod download -json github.com/mtx26/netvue-bridge@v1.19.1 > /tmp/bridge.json && \
    grep -F '"Sum": "h1:PFmOJtmfo15RcBpwd3gND1KHgjYdYo+BFSI30v4L6qo="' /tmp/bridge.json && \
    cp -R /go/pkg/mod/github.com/mtx26/netvue-bridge@v1.19.1/. .
COPY netvue/vigil.go internal/netvue/
COPY *.go cmd/vigil/
RUN go build -mod=readonly -trimpath -ldflags='-s -w' -o /vigil ./cmd/vigil && \
    mkdir /licenses && cp LICENSE /licenses/netvue-bridge && cp /usr/local/go/LICENSE /licenses/go && \
    go list -deps -f '{{with .Module}}{{if not .Main}}{{.Dir}}{{end}}{{end}}' ./cmd/vigil > /tmp/modules && \
    cd /go/pkg/mod && sort -u /tmp/modules | while read -r dir; do \
        if [ -n "$dir" ]; then cp -R --parents "${dir#/go/pkg/mod/}"/LICENSE* /licenses/ || exit 1; fi; \
    done

FROM build AS test
RUN NETVUE_REQUIRE_INTEGRATION=1 go test -mod=readonly -v ./cmd/vigil

FROM scratch
COPY --from=build /vigil /vigil
COPY --from=build /licenses /licenses
ENTRYPOINT ["/vigil"]
