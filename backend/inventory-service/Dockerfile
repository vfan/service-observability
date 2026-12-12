FROM golang:1.22-alpine AS builder
WORKDIR /app
COPY go.mod ./
COPY *.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -o /inventory-service .

FROM alpine:3.20
WORKDIR /app
COPY --from=builder /inventory-service /app/inventory-service
EXPOSE 8082
ENTRYPOINT ["/app/inventory-service"]
