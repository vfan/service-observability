FROM golang:1.22-alpine AS builder
WORKDIR /app
COPY go.mod ./
COPY *.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -o /order-service .

FROM alpine:3.20
WORKDIR /app
COPY --from=builder /order-service /app/order-service
EXPOSE 8081
ENTRYPOINT ["/app/order-service"]
