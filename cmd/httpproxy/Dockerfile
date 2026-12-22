FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/httpproxy ./cmd/httpproxy
COPY internal/domain ./internal/domain
COPY internal/telemetry ./internal/telemetry
COPY internal/proxy/http ./internal/proxy/http
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /httpproxy ./cmd/httpproxy

FROM scratch
USER 10001:10001
COPY --from=build /httpproxy /httpproxy
ENTRYPOINT ["/httpproxy"]
