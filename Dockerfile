# Build stage
FROM golang:1.21-alpine AS builder

WORKDIR /app

RUN apk add --no-cache git

# Copy module files first for better layer caching
COPY go.mod go.sum* ./
RUN go mod download

# Copy source and build
COPY . .
RUN go mod tidy
RUN CGO_ENABLED=0 GOOS=linux go build -a -installsuffix cgo -o tx-scanner .

# Runtime stage
FROM alpine:latest

RUN apk --no-cache add ca-certificates tzdata

WORKDIR /root/
COPY --from=builder /app/tx-scanner .

EXPOSE 8080

CMD ["./tx-scanner"]
