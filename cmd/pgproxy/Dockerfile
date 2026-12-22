FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/pgproxy ./cmd/pgproxy
COPY internal/domain ./internal/domain
COPY internal/telemetry ./internal/telemetry
COPY internal/proxy/postgres ./internal/proxy/postgres
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /pgproxy ./cmd/pgproxy

FROM scratch
USER 10001:10001
COPY --from=build /pgproxy /pgproxy
ENTRYPOINT ["/pgproxy"]
