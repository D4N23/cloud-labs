FROM golang:latest AS builder

WORKDIR /app

COPY go.mod ./

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -o default-service ./cmd/api

FROM alpine:3.22

WORKDIR /app

COPY --from=builder /app/default-service .

EXPOSE 8080

ENTRYPOINT ["./default-service"]
