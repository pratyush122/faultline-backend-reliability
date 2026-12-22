FROM golang:1.27-alpine AS build
WORKDIR /src
COPY cmd/netrelay/main.go ./main.go
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /netrelay ./main.go

FROM scratch
USER 10001:10001
COPY --from=build /netrelay /netrelay
ENTRYPOINT ["/netrelay"]
